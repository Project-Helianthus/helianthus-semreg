package semreg

import "reflect"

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
	return k.applyEntry(entry.Batch, entry.PublicationMonotonic, false, nil)
}

// ReplayAcceptedIf is ReplayAccepted that commits as ApplyIf does.
func (k *PublicationKernel) ReplayAcceptedIf(entry AcceptedPublication, accept func(Snapshot) error) (Snapshot, []byte, error) {
	return k.applyEntry(entry.Batch, entry.PublicationMonotonic, false, accept)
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

// SourceWithdrawal names what leaves an asset with one of its sources. The
// source's epochs, their bindings, services, capabilities, observations and
// cursors leave without being named.
type SourceWithdrawal struct {
	Source SourceID
	// Facts are the source's current candidates. A candidate without a binding
	// leaves only when it is named here.
	Facts []CandidateID
	// Resources are those only this source published. One that a record of
	// another source names stays.
	Resources []ResourceID
	Relations []RelationKey
	Absences  []RelationAbsenceKey
}

// WithdrawSource takes a source out of the committed state and out of every
// stored replay result, for a persistence owner that no longer holds that
// source under this asset. It is not a publication: no other cursor moves. The
// revisions advance over what they were, and a source that publishes again
// afterwards is a new one to the kernel. selects is called for each snapshot and
// names what leaves it. On an error the kernel is unchanged.
func (k *PublicationKernel) WithdrawSource(selects func(Snapshot) SourceWithdrawal) error {
	if k == nil {
		return errID(InvalidValue, "publication kernel")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.current == nil {
		return nil
	}
	withdrawal := selects(cloneSnapshot(*k.current))
	current, err := k.without(*k.current, withdrawal)
	if err != nil {
		return err
	}
	canonical, err := CanonicalJSON(current)
	if err != nil {
		return err
	}
	replays := make(map[cursorKey]publicationResult, len(k.replays))
	for key := range cursorMap(&current) {
		result, ok := k.replays[key]
		if !ok {
			continue
		}
		// A retired epoch that a remaining record still names keeps its cursor.
		// Its result is the state without the source.
		next := current
		if key.source != withdrawal.Source {
			if next, err = k.without(result.snapshot, selects(cloneSnapshot(result.snapshot))); err != nil {
				return err
			}
		}
		raw, err := CanonicalJSON(next)
		if err != nil {
			return err
		}
		replays[key] = publicationResult{snapshot: cloneSnapshot(next), canonical: raw}
	}
	k.current, k.canonical, k.replays = &current, canonical, replays
	return nil
}

// SnapshotWithout returns a snapshot of this kernel's asset without the source,
// as WithdrawSource leaves the committed one.
func (k *PublicationKernel) SnapshotWithout(snapshot Snapshot, withdrawal SourceWithdrawal) (Snapshot, error) {
	if k == nil {
		return Snapshot{}, errID(InvalidValue, "publication kernel")
	}
	return k.without(snapshot, withdrawal)
}

// without retires the source's current epochs and removes what has then ended,
// with the phases a publication runs.
func (k *PublicationKernel) without(snapshot Snapshot, withdrawal SourceWithdrawal) (Snapshot, error) {
	source := withdrawal.Source
	working := cloneSnapshot(snapshot)
	batch := PublicationBatch{SourceID: source, ObservedAt: working.EvaluatedAt, FactWithdrawals: withdrawal.Facts}
	published := false
	retirements := map[SourceEpochID]struct{}{}
	for _, descriptor := range working.Sources {
		if descriptor.SourceID != source {
			continue
		}
		published = true
		if descriptor.State == SourceCurrent {
			retirements[descriptor.SourceEpochID] = struct{}{}
		}
	}
	if !published {
		return working, nil
	}
	state := newApplyState(k.registry, &working, batch, working.EvaluateMonotonic)
	state.retirements = retirements
	state.applySourceRetirements()
	state.removeEndedRelations()
	for _, id := range withdrawal.Facts {
		delete(state.candidates, id)
	}
	state.upsertedCandidates = map[CandidateID]struct{}{}
	state.assembleFacts()
	for id, record := range state.retained {
		if state.bindings[*record.Candidate.BindingID].SourceID == source {
			delete(state.retained, id)
		}
	}
	for _, key := range withdrawal.Relations {
		if text, ok := relationGraphKey(key); ok {
			delete(state.relations, text)
		}
	}
	for _, key := range withdrawal.Absences {
		if text, ok := absenceGraphKey(key); ok {
			delete(state.absences, text)
		}
	}
	state.removeUnnamedResources(withdrawal.Resources, source)
	// The source's retired epochs count as ended before this state, so they
	// leave now and not with the next publication.
	for key, descriptor := range state.sources {
		if key.source == source {
			state.originalSources[key] = descriptor
		}
	}
	state.originalBindings, state.originalLinks = cloneMap(state.bindings), cloneMap(state.links)
	state.endedOf = source
	state.removeEndedRecords()
	state.checkResourceGraph()
	state.checkRelationGraph()
	state.normalizeRevisions()
	state.writeSnapshot()
	if state.failure != nil {
		return Snapshot{}, state.failure
	}
	if reflect.DeepEqual(state.before, working) {
		return working, nil
	}
	if len(working.Relations)+len(working.RelationAbsences) == 0 {
		working.legacyRelationRefs = false
	}
	working.Revisions = nextRevisionVector(state.before.Revisions, false, state.changes())
	working.SnapshotID = "snapshot:pending"
	id, err := working.computedID()
	if err != nil {
		return Snapshot{}, err
	}
	working.SnapshotID = id
	if err := working.Validate(); err != nil {
		return Snapshot{}, err
	}
	return working, nil
}

// removeUnnamedResources drops the given resources that no record of another
// source than leaving names.
func (s *applyState) removeUnnamedResources(ids []ResourceID, leaving SourceID) {
	going := make(map[ResourceID]bool, len(ids))
	for _, id := range ids {
		going[id] = true
	}
	keep := func(id ResourceID) { delete(going, id) }
	candidate := func(value FactCandidate) {
		for _, dimension := range value.Key.Dimensions {
			if dimension.Value.Text != nil {
				keep(ResourceID(*dimension.Value.Text))
			}
		}
	}
	for _, value := range s.candidates {
		candidate(value)
	}
	for _, record := range s.retained {
		candidate(record.Candidate)
	}
	for _, service := range s.services {
		if service.Resource != nil && s.bindings[service.BindingID].SourceID != leaving {
			keep(*service.Resource)
		}
	}
	for id, link := range s.links {
		if link.Resource != nil && s.bindings[id].SourceID != leaving {
			keep(*link.Resource)
		}
	}
	for _, relation := range s.relations {
		keep(relation.From)
		keep(relation.To)
	}
	for _, absence := range s.absences {
		keep(absence.Resource)
	}
	// A resource that stays keeps the parent its anchor names.
	for kept := true; kept; {
		kept = false
		for id, resource := range s.resources {
			if parent := resource.Anchor.Parent; parent != nil && !going[id] && going[*parent] {
				keep(*parent)
				kept = true
			}
		}
	}
	for id := range going {
		delete(s.resources, id)
	}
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
		if _, _, err := working.applyLocked(entry.Batch, entry.PublicationMonotonic, false, nil); err != nil {
			return err
		}
	}
	k.current = working.current
	k.canonical = working.canonical
	k.replays = working.replays
	return nil
}
