package semreg

// AcceptedPublication is one previously accepted log entry, including the exact
// explicit evaluation point used for that publication. The persistence owner
// must establish that the log is trusted and complete before calling restore.
type AcceptedPublication struct {
	Batch                PublicationBatch
	PublicationMonotonic MonotonicPoint
}

// ReplayAccepted reconstructs one entry of a trusted accepted publication
// journal. It validates ownership, sequence, digest, structure and pack rules
// while preserving historically accepted debt under the current reservation.
// The persistence owner must establish acceptance and journal continuity
// before invoking it. Normal live publication uses Apply.
func (k *PublicationKernel) ReplayAccepted(entry AcceptedPublication) (Snapshot, []byte, error) {
	return k.applyEntry(entry.Batch, entry.PublicationMonotonic, false)
}

// AcceptedResult is the stored replay result of one publication cursor: the
// snapshot that the cursor's last accepted batch produced.
type AcceptedResult struct {
	SourceID         SourceID
	SourceEpochID    SourceEpochID
	DriverGeneration Uint64
	Snapshot         Snapshot
}

// AcceptedState is what the accepted publications of one kernel have built: the
// current snapshot and one replay result for each of its cursors.
type AcceptedState struct {
	Current Snapshot
	Results []AcceptedResult
}

// CurrentID is the identifier of the committed snapshot, read without a copy of
// it. It is empty for a kernel that has accepted nothing.
func (k *PublicationKernel) CurrentID() SnapshotID {
	if k == nil {
		return ""
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.current == nil {
		return ""
	}
	return k.current.SnapshotID
}

// AcceptedState returns a detached copy of the committed state, in cursor order.
// It reports false for a kernel that has accepted nothing.
func (k *PublicationKernel) AcceptedState() (AcceptedState, bool) {
	if k == nil {
		return AcceptedState{}, false
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.current == nil {
		return AcceptedState{}, false
	}
	state := AcceptedState{Current: cloneSnapshot(*k.current)}
	for _, cursor := range state.Current.Cursors {
		result, ok := k.replays[cursorKey{cursor.SourceID, cursor.SourceEpochID, cursor.DriverGeneration}]
		if !ok {
			continue
		}
		state.Results = append(state.Results, AcceptedResult{
			SourceID: cursor.SourceID, SourceEpochID: cursor.SourceEpochID, DriverGeneration: cursor.DriverGeneration,
			Snapshot: cloneSnapshot(result.snapshot),
		})
	}
	return state, true
}

// RestoreState atomically restores an empty kernel from the state of a trusted
// accepted publication journal, without the journal. The persistence owner must
// establish that the state is the committed one. It checks every snapshot and its
// identifier, the asset, the pack rules of the records that are current, and that
// each cursor has its own replay result. As RestoreAccepted, it does not apply
// the reservation admission rule.
func (k *PublicationKernel) RestoreState(state AcceptedState) error {
	if k == nil {
		return errID(InvalidValue, "publication kernel")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.current != nil {
		return errID(InvalidValue, "restore requires empty publication kernel")
	}
	current := cloneSnapshot(state.Current)
	if err := k.restorable(current); err != nil {
		return err
	}
	cursors := cursorMap(&current)
	if len(state.Results) != len(cursors) {
		return errID(MissingMember, "publication replay results")
	}
	replays := make(map[cursorKey]publicationResult, len(state.Results))
	for _, result := range state.Results {
		key := cursorKey{result.SourceID, result.SourceEpochID, result.DriverGeneration}
		cursor, ok := cursors[key]
		if _, duplicate := replays[key]; !ok || duplicate {
			return errID(DanglingReference, "publication replay cursor")
		}
		snapshot := cloneSnapshot(result.Snapshot)
		if err := k.restorable(snapshot); err != nil {
			return err
		}
		if held := cursorMap(&snapshot)[key]; held.LastSequence != cursor.LastSequence || held.LastBatchDigest != cursor.LastBatchDigest {
			return errID(SequenceConflict, "publication replay result")
		}
		canonical, err := CanonicalJSON(snapshot)
		if err != nil {
			return err
		}
		replays[key] = publicationResult{snapshot: snapshot, canonical: canonical}
	}
	canonical, err := CanonicalJSON(current)
	if err != nil {
		return err
	}
	k.current = &current
	k.canonical = canonical
	k.replays = replays
	return nil
}

// restorable checks one stored snapshot against this kernel.
func (k *PublicationKernel) restorable(snapshot Snapshot) error {
	if err := snapshot.Validate(); err != nil {
		return err
	}
	if snapshot.AssetID != k.asset {
		return errID(InvalidValue, "publication asset")
	}
	if k.registry.graphResources() == nil && len(snapshot.Resources)+len(snapshot.Relations)+len(snapshot.RelationAbsences) != 0 {
		return errID(InvalidValue, "graph records without a catalog")
	}
	for _, envelope := range snapshot.Facts {
		for _, candidate := range envelope.Candidates {
			if err := k.registry.ValidateFactCandidate(candidate); err != nil {
				return err
			}
		}
	}
	for _, service := range snapshot.Services {
		if service.Availability != AvailabilityWithdrawn {
			if err := k.registry.ValidateService(service); err != nil {
				return err
			}
		}
	}
	for _, capability := range snapshot.Capabilities {
		if capability.Availability != AvailabilityWithdrawn {
			if err := k.registry.ValidateCapability(capability); err != nil {
				return err
			}
		}
	}
	return nil
}

// RestoreAccepted atomically replaces an empty kernel from its complete accepted
// batch log. It performs ordinary structural, ownership, digest, lifecycle,
// sequence and pack validation at every intermediate state, but does not apply
// the newer reservation admission rule to historical acceptances. This preserves
// legacy debt and reconstructs current-tuple replay results and cursors exactly.
// New publication must use Apply, which cannot bypass admission. Existing kernels
// cannot be reset through restore; restore into a detached empty kernel instead.
func (k *PublicationKernel) RestoreAccepted(log []AcceptedPublication) error {
	if k == nil {
		return errID(InvalidValue, "publication kernel")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.current != nil {
		return errID(InvalidValue, "restore requires empty publication kernel")
	}
	if len(log) == 0 {
		return errID(MissingMember, "accepted publication log")
	}
	working := newPublicationKernel(k.asset, k.registry, k.retainedLimit)
	for _, entry := range log {
		if _, _, err := working.applyLocked(entry.Batch, entry.PublicationMonotonic, false); err != nil {
			return err
		}
	}
	k.current = working.current
	k.canonical = working.canonical
	k.replays = working.replays
	return nil
}
