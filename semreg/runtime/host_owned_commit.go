package runtime

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// ErrOwnedCommitUncertain means the store is resolving whether it accepted
// the whole commit. Consult Commit on the same handle for the resolved result.
var ErrOwnedCommitUncertain = errors.New("runtime: host-owned commit outcome uncertain")

// OwnedCommit holds a validated, private publication for one or more homes.
// It must be used by pointer. Dropping it discards a preview that was never
// submitted to Commit.
type OwnedCommit struct {
	publisher *OwnedPublication
	members   []ownedCommitMember

	// These fields are guarded by Recovery.seqMu.
	finished bool
	outcome  error
}

type ownedCommitMember struct {
	session *Session
	batch   v1.PublicationBatch
	before  *heldSnapshot
	after   *heldSnapshot
	kernel  *v1.PublicationKernel
}

// Stage validates one ordinary batch per home against the final placement of
// the set. It reserves no publication state. The caller can inspect the
// prospective snapshots, accept by calling Commit, or discard the preview.
func (p *OwnedPublication) Stage(ctx context.Context, batches ...v1.PublicationBatch) (*OwnedCommit, error) {
	p.rt.ownedMu.Lock()
	defer p.rt.ownedMu.Unlock()
	if err := p.activeForCommit(ctx); err != nil {
		return nil, err
	}
	if len(batches) == 0 {
		return nil, &v1.Error{ID: v1.InvalidValue, Detail: "host-owned commit requires a batch"}
	}
	batches = slices.Clone(batches)
	slices.SortFunc(batches, func(a, b v1.PublicationBatch) int { return cmp.Compare(a.AssetID, b.AssetID) })
	s := p.rt.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	mono, err := s.liveMono()
	if err != nil {
		return nil, err
	}
	staged := &OwnedCommit{publisher: p, members: make([]ownedCommitMember, 0, len(batches))}
	for i, batch := range batches {
		if batch.SourceID != p.source || !slices.Contains(p.rt.ownedGrants[p.source], batch.AssetID) {
			return nil, &v1.Error{ID: v1.InvalidValue, Detail: "host publication source or asset is outside the grant"}
		}
		if i > 0 && batch.AssetID == batches[i-1].AssetID {
			return nil, &v1.Error{ID: v1.DuplicateKey, Detail: "host-owned commit repeats a home"}
		}
		session, current := p.sessionLocked(batch.AssetID)
		sealed, err := p.seal(batch, session.spec, current)
		if err != nil {
			return nil, err
		}
		member, err := s.prepareOwnedMember(session, sealed, mono, livePublication)
		if err != nil {
			return nil, err
		}
		member.kernel = nil // Commit validates again at its publication time.
		staged.members = append(staged.members, member)
	}
	if err := s.checkOwnedPlacement(staged.members); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return staged, nil
}

func (p *OwnedPublication) activeForCommit(ctx context.Context) error {
	if err := p.active(ctx); err != nil {
		return err
	}
	if p.withdrawing {
		return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "host publication is being withdrawn"}
	}
	return nil
}

// Snapshots returns detached, prospective snapshots in asset order. They are
// private to the caller until Commit succeeds.
func (c *OwnedCommit) Snapshots() []v1.Snapshot {
	out := make([]v1.Snapshot, 0, len(c.members))
	for _, member := range c.members {
		out = append(out, member.after.snapshot())
	}
	return cloneSnaps(out)
}

// Commit makes the staged set durable and visible once. An intervening change
// to a touched home, an identity collision, or a stale handle refuses it.
// Subsequent calls return this submission's outcome. When errors.Is reports
// ErrOwnedCommitUncertain, readback can settle it before a subsequent call.
func (c *OwnedCommit) Commit(ctx context.Context) error {
	p := c.publisher
	p.rt.ownedMu.Lock()
	defer p.rt.ownedMu.Unlock()
	r := p.rt.recovery
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	if c.finished {
		return c.outcome
	}
	c.finished = true
	if err := p.activeForCommit(ctx); err != nil {
		c.outcome = err
		return c.outcome
	}
	if err := r.settlePending(ctx); err != nil {
		c.outcome = err
		return c.outcome
	}
	c.outcome = r.commitOwned(ctx, c)
	return c.outcome
}

// prepareOwnedMember works on a detached kernel under the service lock.
func (s *Service) prepareOwnedMember(session *Session, batch v1.PublicationBatch, mono v1.MonotonicPoint, path publicationPath) (ownedCommitMember, error) {
	spec := session.spec
	before := s.heldLocked(spec.Asset)
	if s.fencedGen[fenceKey(spec.Source, spec.Epoch, spec.Generation)] || s.failed[session.id] || s.hidden[spec.Asset] {
		return ownedCommitMember{}, &v1.Error{ID: v1.StaleDriverGeneration, Detail: "fenced generation"}
	}
	if path == livePublication {
		current := before.snapshot()
		identities := heldPublicationRecords(current)
		for key := range publicationRecords(batch) {
			if _, held := identities[key]; held && s.ownedRecords[spec.Asset][key] != spec.Source {
				return ownedCommitMember{}, ownedCollision()
			}
		}
		if err := identity.CheckOperatorLinks(batch.IdentityLinkUpserts, current, before != nil, nil); err != nil {
			return ownedCommitMember{}, err
		}
	}
	var kernel *v1.PublicationKernel
	var err error
	if current := s.kernels[spec.Asset]; current != nil {
		kernel, err = current.Fork()
	} else {
		options := s.publication
		options.Catalog = s.catalog
		kernel, err = v1.NewPublicationKernelWithOptions(spec.Asset, options, spec.Validators...)
	}
	if err != nil {
		return ownedCommitMember{}, err
	}
	var after v1.Snapshot
	if path == trustedJournal {
		after, _, err = kernel.ReplayAccepted(v1.AcceptedPublication{Batch: batch, PublicationMonotonic: mono})
	} else {
		after, _, err = kernel.Apply(batch, mono)
	}
	if err != nil {
		return ownedCommitMember{}, err
	}
	return ownedCommitMember{session: session, batch: batch, before: before, after: holdSnapshot(after, before), kernel: kernel}, nil
}

func ownedCollision() error {
	return &v1.Error{ID: v1.DuplicateIdentity, Detail: "publication identity already has an owner or home"}
}

func currentOwnedRecords(snapshot v1.Snapshot) map[string]bool {
	keys := heldPublicationRecords(snapshot)
	for _, binding := range snapshot.Bindings {
		keys["binding:"+string(binding.BindingID)] = binding.State == v1.BindingCurrent
	}
	for _, service := range snapshot.Services {
		keys["service:"+string(service.InstanceID)] = service.Availability != v1.AvailabilityWithdrawn
	}
	for _, capability := range snapshot.Capabilities {
		keys["capability:"+string(capability.InstanceID)] = capability.Availability != v1.AvailabilityWithdrawn
	}
	for _, retained := range snapshot.Retained {
		keys["candidate:"+string(retained.Candidate.CandidateID)] = false
	}
	for _, envelope := range snapshot.Facts {
		for _, candidate := range envelope.Candidates {
			keys["candidate:"+string(candidate.CandidateID)] = true
		}
	}
	return keys
}

// checkOwnedPlacement checks arrivals against every home's final state. A
// former home can yield a current identity only to its own source. Its
// non-current records remain in that kernel under their ordinary lifecycle.
func (s *Service) checkOwnedPlacement(members []ownedCommitMember) error {
	final := make(map[v1.AssetID]map[string]bool, len(s.kernels)+len(members))
	proposed := make(map[v1.AssetID]v1.SourceID, len(members))
	for asset := range s.kernels {
		final[asset] = currentOwnedRecords(s.heldLocked(asset).snapshot())
	}
	for _, member := range members {
		final[member.batch.AssetID] = currentOwnedRecords(member.after.snapshot())
		proposed[member.batch.AssetID] = member.batch.SourceID
	}
	for _, member := range members {
		batch := member.batch
		for key, arrives := range publicationRecords(batch) {
			if !arrives || !final[batch.AssetID][key] {
				continue
			}
			for asset, current := range final {
				if asset == batch.AssetID {
					continue
				}
				if key == sourceRecord(batch.SourceID) &&
					(s.ownedRecords[asset][key] == batch.SourceID || proposed[asset] == batch.SourceID) {
					continue
				}
				active, held := current[key]
				if active || (held && s.ownedRecords[asset][key] != batch.SourceID &&
					!isWithdrawnResource(key, s.heldLocked(asset).snapshot())) {
					return ownedCollision()
				}
			}
		}
	}
	return checkMovedResources(members)
}

func isWithdrawnResource(key string, snapshot v1.Snapshot) bool {
	return slices.ContainsFunc(snapshot.Resources, func(r v1.Resource) bool {
		return r.State == v1.ResourceWithdrawn && key == "resource:"+string(r.ResourceID)
	})
}

func checkMovedResources(members []ownedCommitMember) error {
	departures := map[v1.ResourceID]v1.Resource{}
	for _, member := range members {
		for _, resource := range member.batch.ResourceUpserts {
			if resource.State == v1.ResourceWithdrawn {
				departures[resource.ResourceID] = resource
			}
		}
	}
	for _, member := range members {
		for _, resource := range member.batch.ResourceUpserts {
			previous, moved := departures[resource.ResourceID]
			if !moved || resource.State != v1.ResourceCurrent {
				continue
			}
			from, to := previous.Anchor, resource.Anchor
			from.Evidence, to.Evidence = nil, nil
			if previous.Kind != resource.Kind || !reflect.DeepEqual(from, to) {
				return &v1.Error{ID: v1.IdentityDrift, Detail: "host publication move changed resource identity"}
			}
		}
	}
	return nil
}

func (r *Recovery) commitOwned(ctx context.Context, commit *OwnedCommit) error {
	s := r.svc
	s.mu.Lock()
	mono, err := s.liveMono()
	var members []ownedCommitMember
	if err == nil {
		members, err = s.recheckOwnedCommit(commit, mono)
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	position := s.positionUnsafe() + 1
	r.mu.Lock()
	prev := append([]byte(nil), r.memory...)
	base, err := withoutUnaccepted(prev)
	records := make([]journalRecord, 0, len(members))
	for _, member := range members {
		if err != nil {
			break
		}
		r.seq++
		spec := member.session.spec
		record := journalRecord{
			Seq: r.seq, Batch: member.batch, Receipt: mono, Publication: mono,
			Instance: member.session.id, Asset: spec.Asset, Source: spec.Source, Epoch: spec.Epoch,
			Generation: spec.Generation, Graph: spec.Graph, Outcome: "accepted", Position: position, Applied: true, Related: true,
		}
		base, err = appendRecord(base, record)
		records = append(records, record)
	}
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if shortened, err := r.shorten(ctx, base); err == nil {
		base = shortened
	}
	outcome, err := r.finish(base, nil)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	acceptance := &ownedAcceptance{commit: commit, records: records, members: members, mono: mono}
	var durablePrev []byte
	if committed := r.store.Recovery(); committed != nil {
		durablePrev = committed.Payload
	}
	if err := r.store.CommitRecovery(ctx, r.material(outcome)); err != nil {
		if !r.store.AdmissionOpen() {
			acceptance.refusal = err
			return r.hold(&ambiguousWrite{payload: outcome, prev: durablePrev, owned: acceptance}, errors.Join(ErrOwnedCommitUncertain, err))
		}
		return err
	}
	r.acceptOwned(acceptance, outcome)
	return nil
}

func (s *Service) recheckOwnedCommit(commit *OwnedCommit, mono v1.MonotonicPoint) ([]ownedCommitMember, error) {
	members := make([]ownedCommitMember, 0, len(commit.members))
	for _, member := range commit.members {
		batch := member.batch
		if s.heldLocked(batch.AssetID) != member.before {
			return nil, &v1.Error{ID: v1.RevisionConflict, Detail: "host publication home changed since staging"}
		}
		prepared, err := s.prepareOwnedMember(member.session, batch, mono, livePublication)
		if err != nil {
			return nil, err
		}
		if prepared.after.rest.SnapshotID != member.after.rest.SnapshotID {
			return nil, &v1.Error{ID: v1.RevisionConflict, Detail: "host publication preview changed since staging"}
		}
		members = append(members, prepared)
	}
	return members, s.checkOwnedPlacement(members)
}

type ownedAcceptance struct {
	commit  *OwnedCommit
	records []journalRecord
	members []ownedCommitMember
	mono    v1.MonotonicPoint
	refusal error
}

func (r *Recovery) acceptOwned(accepted *ownedAcceptance, payload []byte) {
	r.svc.mu.Lock()
	r.svc.installOwnedMembers(accepted.members, accepted.mono)
	r.svc.mu.Unlock()
	r.mu.Lock()
	r.memory, r.amb = payload, nil
	for _, record := range accepted.records {
		r.noteApplied(record)
	}
	r.applies += len(accepted.members)
	r.mu.Unlock()
	accepted.commit.outcome = nil
}

// resolveOwnedReadback settles one durable decision for all members, ordered
// with submissions and with any other call reporting the same readback.
func (r *Recovery) resolveOwnedReadback(write *ambiguousWrite, payload []byte) {
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	r.mu.Lock()
	current := r.amb == write
	r.mu.Unlock()
	if !current {
		return
	}
	switch {
	case bytes.Equal(payload, write.payload):
		r.acceptOwned(write.owned, payload)
	case bytes.Equal(payload, write.prev):
		write.owned.commit.outcome = write.owned.refusal
		r.mu.Lock()
		r.amb = nil
		r.mu.Unlock()
	}
}

// replayOwned validates every member of an accepted tail entry before making
// any part of it available to a capture.
func (r *Recovery) replayOwned(ctx context.Context, group []replayItem, applied map[publisherSource]uint64, unrestored, gapped map[v1.AssetID]bool) error {
	s := r.svc
	s.mu.Lock()
	defer s.mu.Unlock()
	members := make([]ownedCommitMember, 0, len(group))
	for _, item := range group {
		record := item.record
		if err := ctx.Err(); err != nil {
			return err
		}
		if unrestored[record.Asset] || item.owner != group[0].owner || !ownedPublisher(item.owner) {
			return errors.New("runtime: related publication recovery is incomplete")
		}
		if record.Position <= applied[sourceOfRecord(record)] {
			continue
		}
		batch := record.Batch
		if gapped[record.Asset] {
			var err error
			if batch, err = restampReplay(batch, s.heldLocked(record.Asset).snapshot()); err != nil {
				return err
			}
		}
		session := &Session{svc: s, spec: r.specFor(record), id: item.owner}
		member, err := s.prepareOwnedMember(session, batch, record.Publication, trustedJournal)
		if err != nil {
			return err
		}
		members = append(members, member)
	}
	if len(members) == 0 {
		return nil
	}
	if len(members) != len(group) {
		return errors.New("runtime: related publication recovery is incomplete")
	}
	s.installOwnedMembers(members, group[0].record.Publication)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, item := range group {
		r.noteApplied(item.record)
	}
	return nil
}

// installOwnedMembers swaps the validated kernels and updates their runtime
// metadata under the host read lock. One history entry and notification follow.
func (s *Service) installOwnedMembers(members []ownedCommitMember, mono v1.MonotonicPoint) {
	for _, member := range members {
		batch := member.batch
		before, after := member.before.snapshot(), member.after.snapshot()
		s.kernels[batch.AssetID], s.held[batch.AssetID] = member.kernel, member.after
		s.withdrawMissingFacts(batch, before, after, candidatesOf(after))
		s.rememberDeclaredIssuers(member.session.id, batch, before, after)
		s.rememberOwnedPublication(batch, after, true)
		delete(s.declaredReplays, publicationCursor(before, batch).LastBatchDigest)
		delete(s.known, batch.AssetID)
	}
	var changed v1.AssetID
	if len(members) == 1 {
		changed = members[0].batch.AssetID
	}
	s.advance(changed, mono)
}
