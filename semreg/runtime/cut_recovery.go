package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"sync"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// Recovery adapts the session publisher to the lifecycle control store. The
// payload is opaque to the lifecycle service. Publication and Secure both
// refuse while an ambiguous readback is unsettled.
type Recovery struct {
	svc   *Service
	store life.Store

	// seqMu covers one intent, its apply and its outcome, and Secure.
	// Field locks do not: two commits can otherwise snapshot the same
	// envelope and the later write drops the other's accepted record.
	seqMu         sync.Mutex
	mu            sync.Mutex
	arm           func()
	memory        []byte
	amb           *ambiguousWrite
	pending       []byte
	seq           uint64
	applies       int
	beforeApply   func()
	specs         map[life.InstanceID]SessionSpec
	assets        map[life.InstanceID]v1.AssetID // each planned instance's asset
	continuity    uint64
	continuityErr error
	obligations   map[life.InstanceID]*obligation
	// applied is the highest stored commit position of each source that this
	// service has applied, live or by replay.
	applied map[publisherSource]uint64
	// homes holds the last home of each resource an accepted entry published.
	homes resourceHomes
	// incomplete reports that the latest restore left accepted entries out
	// because they failed. Any of them can have moved a resource.
	incomplete bool
	// homesAhead reports that the latest restore found more in homes than the
	// store has in its index. A commit then stores homes.
	homesAhead bool
	// unavailable are the publishers the latest restore took out, and leftOut the
	// entries of host-owned ones it did not replay.
	unavailable map[life.InstanceID]bool
	leftOut     map[entryKey]bool
	// replayOrder records the tail order when a restore brought publishers
	// back. The next compaction preserves it for entries that stay in the tail.
	replayOrder map[entryKey]int
	// replicas holds the runtimes the stored state is built in. seqMu covers
	// it.
	replicas map[v1.AssetID]cachedReplica
}

type publisherSource struct {
	asset  v1.AssetID
	source v1.SourceID
}

func sourceOfRecord(record journalRecord) publisherSource {
	return publisherSource{asset: record.Batch.AssetID, source: record.Batch.SourceID}
}

// noteApplied keeps the highest applied position of the record's source. The
// caller holds r.mu.
func (r *Recovery) noteApplied(record journalRecord) {
	if r.applied == nil {
		r.applied = map[publisherSource]uint64{}
	}
	scope := sourceOfRecord(record)
	r.applied[scope] = max(r.applied[scope], record.Position)
}

type ambiguousWrite struct {
	payload []byte
	prev    []byte
	intent  bool
	owned   *ownedAcceptance
}

type obligation struct {
	Instance               life.InstanceID
	NativeClosePending     bool
	SemanticCleanupPending bool
	AttemptsUsed           int
	NativeClosed           bool
	SemanticCleaned        bool
}

// diskEnv is the recovery file: the accepted state and, under their instances,
// the entries after it.
type diskEnv struct {
	State *recoveryState `json:"state,omitempty"`
	// Position is the highest commit position the file has had an accepted entry
	// at. It is told also when that entry cannot be read.
	Position    uint64       `json:"position,omitempty"`
	Owners      []ownerBlob  `json:"owners"`
	Obligations []obligation `json:"obligations,omitempty"`
	Anchor      []byte       `json:"anchor,omitempty"`
	Sample      uint64       `json:"sample,omitempty"`
}

type ownerBlob struct {
	Instance life.InstanceID `json:"instance"`
	Records  json.RawMessage `json:"records"`
}

type journalRecord struct {
	Seq         uint64                           `json:"seq"`
	Batch       v1.PublicationBatch              `json:"batch"`
	Sources     []driver.Source                  `json:"sources,omitempty"`
	Routes      []driver.SettingRoute            `json:"routes,omitempty"`
	Serials     []driver.ManufacturerSerialClaim `json:"serials,omitempty"`
	Samples     []driver.Sample                  `json:"samples,omitempty"`
	Links       []driver.LinkClaim               `json:"links,omitempty"`
	Drop        []driver.SourceRef               `json:"drop,omitempty"`
	Ops         []identity.OperatorLink          `json:"ops,omitempty"`
	Receipt     v1.MonotonicPoint                `json:"receipt"`
	Instance    life.InstanceID                  `json:"instance"`
	Generation  v1.Uint64                        `json:"generation"`
	Asset       v1.AssetID                       `json:"asset"`
	Outcome     string                           `json:"outcome"`
	Position    uint64                           `json:"position"`
	Publication v1.MonotonicPoint                `json:"publication,omitempty"`
	Applied     bool                             `json:"applied"`
	Graph       bool                             `json:"graph,omitempty"`
	Delegated   bool                             `json:"delegated,omitempty"`
	Driver      driver.DriverKind                `json:"driver"`
	Owner       driver.InstanceKey               `json:"owner"`
	Source      v1.SourceID                      `json:"source"`
	Epoch       v1.SourceEpochID                 `json:"epoch"`
	Retirement  *journalRetirement               `json:"retirement,omitempty"`
	Related     bool                             `json:"related,omitempty"`
	// Repeated marks a retry of a batch the home had already accepted.
	Repeated bool `json:"repeated,omitempty"`
	// ReplayOrder puts entries reordered by a repair before later publications.
	// Position still names the original acceptance.
	ReplayOrder int `json:"replay_order,omitempty"`
}

// journalRetirement identifies an accepted declared retirement: the issuing
// owner, the digest of the batch as prepared and the exact requests. The
// journaled batch is the sealed one, which does not hold them.
type journalRetirement struct {
	Owner    life.InstanceID            `json:"owner"`
	Prepared v1.Digest                  `json:"prepared"`
	Requests []journalRetirementRequest `json:"requests"`
}

type journalRetirementRequest struct {
	Key       v1.FactKey     `json:"key"`
	Candidate v1.CandidateID `json:"candidate"`
}

func journalRetirementOf(replay declaredRetirementReplay) *journalRetirement {
	if len(replay.requests) == 0 {
		return nil
	}
	out := &journalRetirement{Owner: replay.owner, Prepared: replay.prepared}
	for _, request := range replay.requests {
		out.Requests = append(out.Requests, journalRetirementRequest{Key: request.key, Candidate: request.id})
	}
	return out
}

func (j *journalRetirement) replay() declaredRetirementReplay {
	if j == nil {
		return declaredRetirementReplay{}
	}
	out := declaredRetirementReplay{owner: j.Owner, prepared: j.Prepared}
	for _, request := range j.Requests {
		out.requests = append(out.requests, declaredRetirement{key: request.Key, id: request.Candidate})
	}
	return out
}

// BindRecovery attaches the control store. Later commits of every session go
// through this adapter. The host does not open a second publisher or store.
func (s *Service) BindRecovery(store life.Store) *Recovery {
	recovery := &Recovery{
		svc: s, store: store,
		specs:       map[life.InstanceID]SessionSpec{},
		obligations: map[life.InstanceID]*obligation{},
	}
	s.mu.Lock()
	s.recovery = recovery
	for _, session := range s.sessions {
		recovery.specs[session.id] = session.spec
	}
	s.mu.Unlock()
	return recovery
}

func (r *Recovery) note(spec SessionSpec) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.specs == nil {
		r.specs = map[life.InstanceID]SessionSpec{}
	}
	r.specs[life.Ref{Driver: spec.Driver, Instance: spec.Instance}.ID()] = spec
}

func (r *Recovery) blocked() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.amb != nil
}

func (r *Recovery) refusal() error {
	return &life.Refusal{Code: life.RefusalUnavailable, Row: 3, Reason: "readback after ambiguous persistence still pending"}
}

// BindReadback saves the service's resolver. Start calls it before Restore.
func (r *Recovery) BindReadback(arm func()) {
	r.mu.Lock()
	r.arm = arm
	r.mu.Unlock()
}

// RestoreEmpty opens nothing of its own. The publisher is already the session's.
func (r *Recovery) RestoreEmpty(context.Context) error { return nil }

// Restore loads the stored state and replays the accepted entries after it. An
// owner whose bytes do not decode is failed closed, and so are the publishers
// of an asset whose state cannot be restored; another owner still restores.
func (r *Recovery) Restore(ctx context.Context, material *life.RecoveryMaterial) error {
	if material == nil {
		return nil
	}
	r.mu.Lock()
	r.incomplete = true
	r.mu.Unlock()
	var env diskEnv
	if err := json.Unmarshal(material.Payload, &env); err != nil {
		return err
	}
	var failed []life.InstanceID
	var cause error
	skip := map[life.InstanceID]bool{}
	fail := func(owner life.InstanceID, err error) {
		if !skip[owner] {
			skip[owner] = true
			failed = append(failed, owner)
		}
		if cause == nil {
			cause = err
		}
		r.svc.markFailed(owner)
	}
	corrupt := map[life.InstanceID]bool{}
	for _, owner := range env.Owners {
		if _, err := decodeJournal(owner.Records); err != nil {
			corrupt[owner.Instance] = true
			fail(owner.Instance, err)
		}
	}
	unreadable := maps.Clone(corrupt)
	// What was kept aside comes back after the entries of the other publishers,
	// which the host accepted without it.
	late, out := r.waitingOwners(ctx, &env, unreadable)
	for _, owner := range sortedKeys(out) {
		corrupt[owner] = true
		fail(owner, errStaysOut)
	}
	r.returnKept(env.State, corrupt)
	if _, err := env.returnLeftOut(func(record journalRecord) bool { return corrupt[record.Instance] }); err != nil {
		return err
	}
	var refused resourceHomes
	leftOut := map[entryKey]bool{}
	leave := func(item replayItem) {
		refused.noteLeft(item.record)
		if ownedPublisher(item.owner) {
			leftOut[entryOf(item.record)] = true
		}
	}
	items := env.State.history()
	for _, owner := range env.Owners {
		records, err := decodeJournal(owner.Records)
		if unreadable[owner.Instance] || err != nil {
			continue
		}
		for _, record := range records {
			if record.Outcome != "accepted" || !record.Applied {
				continue
			}
			if corrupt[owner.Instance] {
				refused.noteLeft(record)
				continue
			}
			items = append(items, replayItem{owner: owner.Instance, record: record})
		}
	}
	// Before restoreState, which takes publishers out of the decoded state.
	homes := env.State.reservedHomes()
	env.State.markRepeated(items)
	for _, owner := range env.Owners {
		if unreadable[owner.Instance] {
			homes.noteUnreadable(env.State, owner)
		}
	}
	movedOff, gapped := r.assetHistory(items)
	if env.State != nil {
		for _, asset := range env.State.Assets {
			if asset.Withdrawn {
				movedOff[asset.Asset], gapped[asset.Asset] = true, true
			}
		}
	}
	superseded := r.supersededAssets(items)
	for _, item := range items {
		if r.departed(item, superseded) {
			homes.noteVerified(item.record)
		}
	}
	items, passed := r.dropSuperseded(items)
	items = slices.DeleteFunc(items, func(item replayItem) bool { return item.stored })
	orderReplay(items, late)
	var replayOrder map[entryKey]int
	if len(late) != 0 {
		replayOrder = make(map[entryKey]int, len(items))
		for i, item := range items {
			replayOrder[entryOf(item.record)] = i + 1
		}
	}
	// A cursor that left the snapshot with its epoch recognizes no replay, so
	// what an earlier restore or a live commit applied is told by its position.
	r.mu.Lock()
	applied := maps.Clone(r.applied)
	r.mu.Unlock()
	unrestored := r.restoreState(env.State, superseded, corrupt, fail)
	if env.State != nil {
		r.svc.passPosition(env.State.Position)
	}
	for len(items) != 0 {
		item := items[0]
		if item.record.Related {
			n := 1
			for n < len(items) && items[n].record.Related && items[n].record.Position == item.record.Position {
				n++
			}
			group := items[:n]
			items = items[n:]
			left := slices.ContainsFunc(group, func(member replayItem) bool { return skip[member.owner] })
			err := errRelatedIncomplete
			if !left {
				err = r.replayOwned(ctx, group, applied, unrestored, gapped)
				left = err != nil
			}
			for _, member := range group {
				if left {
					// Of a set with several owners, none is restored.
					fail(member.owner, err)
					leave(member)
				} else {
					homes.noteVerified(member.record)
				}
			}
			continue
		}
		items = items[1:]
		if skip[item.owner] || unrestored[item.record.Asset] {
			leave(item)
			continue
		}
		if position := item.record.Position; position != 0 && position <= applied[sourceOfRecord(item.record)] {
			homes.noteVerified(item.record)
			continue
		}
		if err := r.replay(ctx, item.record, gapped[item.record.Asset]); err != nil {
			leave(item)
			// An observation of what an instance took with it to another
			// asset has nothing left to observe here.
			if item.record.Delegated && movedOff[item.record.Asset] {
				continue
			}
			fail(item.owner, err)
			continue
		}
		homes.noteVerified(item.record)
		r.mu.Lock()
		r.noteApplied(item.record)
		r.mu.Unlock()
	}
	// The next commit does not take the position of an entry that was left out.
	r.svc.passPosition(max(passed, env.highWater()))
	r.noteContinuity(env)
	homes.reserve(refused)
	r.mu.Lock()
	r.homes = homes
	r.unavailable, r.leftOut, r.replayOrder = corrupt, leftOut, replayOrder
	r.homesAhead = !reflect.DeepEqual(homes, env.State.storedHomes())
	r.memory = append([]byte(nil), material.Payload...)
	r.incomplete = len(failed) != 0
	r.obligations = map[life.InstanceID]*obligation{}
	for i := range env.Obligations {
		ob := env.Obligations[i]
		r.obligations[ob.Instance] = &ob
	}
	r.mu.Unlock()
	if len(failed) > 0 {
		if cause == nil {
			cause = errors.New("runtime: recovery failed closed")
		}
		return &life.RestoreError{Drivers: failed, Err: cause}
	}
	return nil
}

func (r *Recovery) noteContinuity(env diskEnv) {
	if len(env.Anchor) == 0 {
		return
	}
	sample, err := r.svc.clock.Sample()
	if err != nil {
		r.mu.Lock()
		r.continuity, r.continuityErr = 0, err
		r.mu.Unlock()
		return
	}
	elapsed, err := r.svc.clock.Elapsed(env.Anchor, sample)
	r.mu.Lock()
	if err != nil {
		r.continuity, r.continuityErr = 0, err
	} else {
		r.continuity, r.continuityErr = elapsed, nil
	}
	r.mu.Unlock()
}

// assetHistory names the assets a planned instance has moved off, and those
// whose stored revisions may not follow on in the replay: the ones moved off
// and the ones more than one instance published under.
func (r *Recovery) assetHistory(items []replayItem) (left, gapped map[v1.AssetID]bool) {
	left, gapped = map[v1.AssetID]bool{}, map[v1.AssetID]bool{}
	first := map[v1.AssetID]life.InstanceID{}
	for _, item := range items {
		if item.record.Delegated {
			continue
		}
		asset := item.record.Asset
		if current, planned := r.assets[item.owner]; planned && current != asset {
			left[asset], gapped[asset] = true, true
		}
		if owner, ok := first[asset]; !ok {
			first[asset] = item.owner
		} else if owner != item.owner {
			gapped[asset] = true
		}
	}
	return left, gapped
}

// dropSuperseded leaves out what a planned instance stored under an asset it no
// longer publishes under, so the same resources are not held by two assets. An
// asset that no planned instance publishes under now is superseded, and nothing
// stored under it is restored. The stored records are kept as they are and are
// not translated. The second result is the highest stored commit position, of
// the records kept and left out: with some left out, the replay alone counts
// fewer commits than the kept records name.
func (r *Recovery) dropSuperseded(items []replayItem) ([]replayItem, uint64) {
	superseded := r.supersededAssets(items)
	var passed uint64
	kept := items[:0]
	for _, item := range items {
		passed = max(passed, item.record.Position)
		if r.departed(item, superseded) {
			continue
		}
		kept = append(kept, item)
	}
	return kept, passed
}

// departed reports that the plan no longer has the entry's asset, or has its
// instance on another one.
func (r *Recovery) departed(item replayItem, superseded map[v1.AssetID]bool) bool {
	return !item.record.Delegated && r.plannedElsewhere(item.owner, item.record.Asset) || superseded[item.record.Asset]
}

// supersededAssets are those a planned instance published under and none
// publishes under now.
func (r *Recovery) supersededAssets(items []replayItem) map[v1.AssetID]bool {
	used := map[v1.AssetID]bool{}
	for _, asset := range r.assets {
		used[asset] = true
	}
	for _, item := range items {
		if ownedPublisher(item.owner) {
			used[item.record.Asset] = true
		}
	}
	superseded := map[v1.AssetID]bool{}
	for _, item := range items {
		_, planned := r.assets[item.owner]
		if planned && !item.record.Delegated && !used[item.record.Asset] {
			superseded[item.record.Asset] = true
		}
	}
	return superseded
}

// passPosition keeps later commits ordered after every stored record.
func (s *Service) passPosition(position uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.position = max(s.position, position)
}

// Continuity is the elapsed time from the stored anchor. An unverifiable
// anchor yields the clock's error and a zero elapsed time.
func (r *Recovery) Continuity() (uint64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.continuity, r.continuityErr
}

type replayItem struct {
	owner  life.InstanceID
	record journalRecord
	// stored marks an entry the state already holds. It is not replayed.
	stored bool
}

// replay applies one stored record.
func (r *Recovery) replay(ctx context.Context, record journalRecord, gapped bool) error {
	return r.svc.replayRecord(ctx, r.specFor(record), record, gapped)
}

// replayRecord applies one record as spec's instance. On a gapped asset the
// records left out, or restored after being left out, moved the revision the
// batch was stamped against, so the batch is stamped again from the current one.
func (s *Service) replayRecord(ctx context.Context, spec SessionSpec, record journalRecord, gapped bool) error {
	// The kernel rejects an older sequence. A prefix the cursor has already
	// passed was accepted; applying it again would fail a second restore.
	if s.appliedAhead(record.Batch, gapped) {
		return nil
	}
	session := &Session{svc: s, spec: spec, id: record.Instance, scope: driver.Filter{}, delegated: record.Delegated}
	s.mu.Lock()
	if _, err := s.kernel(spec); err != nil {
		s.mu.Unlock()
		return err
	}
	s.mu.Unlock()
	s.receipt.force(record.Receipt)
	if record.Publication.Nanoseconds != "" {
		s.receipt.pinPublication(record.Publication)
	}
	defer s.receipt.clear()
	if gapped {
		batch, err := s.atCurrentRevision(record.Batch)
		if err != nil {
			return err
		}
		record.Batch = batch
	}
	staged := stagedCommit{
		batch: record.Batch, sources: record.Sources, routes: record.Routes, serials: record.Serials,
		samples: record.Samples, links: record.Links, drop: record.Drop, ops: record.Ops,
		declaredReplay: record.Retirement.replay(),
	}
	return s.apply(ctx, session, staged, trustedJournal)
}

// atCurrentRevision stamps the batch against the asset's current revision. A
// batch whose stored digest does not verify is returned as it is, for the
// kernel to refuse.
func (s *Service) atCurrentRevision(batch v1.PublicationBatch) (v1.PublicationBatch, error) {
	current, _ := s.committed(batch.AssetID)
	return restampReplay(batch, current)
}

func restampReplay(batch v1.PublicationBatch, current v1.Snapshot) (v1.PublicationBatch, error) {
	if digest, err := batch.ComputedDigest(); err != nil || digest != batch.BatchDigest {
		return batch, nil
	}
	revision := v1.Uint64("0")
	if current.SnapshotID != "" {
		revision = current.Revisions.Semantic
	}
	batch.ExpectedSemanticRevision = revision
	digest, err := batch.ComputedDigest()
	batch.BatchDigest = digest
	return batch, err
}

// appliedAhead reports that this batch's cursor already passed its sequence.
// An equal sequence is left to the kernel, which replays the same digest
// without a second publication; a batch of a gapped asset may have been applied
// under another digest, so there the equal sequence counts as applied.
func (s *Service) appliedAhead(batch v1.PublicationBatch, gapped bool) bool {
	want, err := strconv.ParseUint(string(batch.Sequence), 10, 64)
	if err != nil {
		return false
	}
	current, ok := s.committed(batch.AssetID)
	if !ok {
		return false
	}
	for _, cursor := range current.Cursors {
		if cursor.SourceID != batch.SourceID || cursor.SourceEpochID != batch.SourceEpochID || cursor.DriverGeneration != batch.DriverGeneration {
			continue
		}
		have, err := strconv.ParseUint(string(cursor.LastSequence), 10, 64)
		if err != nil {
			return false
		}
		return have > want || gapped && have == want
	}
	return false
}

func (r *Recovery) specFor(record journalRecord) SessionSpec {
	if ownedPublisher(record.Instance) {
		return SessionSpec{Asset: record.Asset, Source: record.Source, Epoch: record.Epoch,
			Generation: record.Generation, Graph: true, Validators: hostValidators()}
	}
	r.mu.Lock()
	spec, ok := r.specs[record.Instance]
	r.mu.Unlock()
	if ok && spec.Asset == record.Asset {
		return spec
	}
	return SessionSpec{
		Driver: record.Driver, Instance: record.Owner, Asset: record.Asset, Source: record.Source,
		Epoch: record.Epoch, Generation: record.Generation, Graph: record.Graph,
		Validators: spec.Validators,
	}
}

// Secure settles a pending outcome before a terminal slot can be pruned.
// One close obligation does not clear the other. A readback still pending
// refuses without a store write.
func (r *Recovery) Secure(ctx context.Context, id life.InstanceID, terminal life.Transition) (*life.RecoveryMaterial, error) {
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	if err := r.settlePending(ctx); err != nil {
		return nil, err
	}
	if !transitionMatters(terminal) {
		return nil, nil
	}
	r.mu.Lock()
	next, ob, err := r.withObligation(id, terminal)
	prev := append([]byte(nil), r.memory...)
	r.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if err := r.store.CommitRecovery(ctx, r.material(next)); err != nil {
		if !r.store.AdmissionOpen() {
			return nil, r.hold(&ambiguousWrite{payload: next, prev: prev}, err)
		}
		return nil, err
	}
	r.mu.Lock()
	r.memory = next
	if r.obligations == nil {
		r.obligations = map[life.InstanceID]*obligation{}
	}
	recorded := ob
	r.obligations[id] = &recorded
	r.mu.Unlock()
	return nil, nil
}

func transitionMatters(t life.Transition) bool {
	return t.Phase != "" || t.NativeClosePending || t.SemanticCleanupPending || t.AttemptsUsed != 0
}

func (r *Recovery) withObligation(id life.InstanceID, terminal life.Transition) ([]byte, obligation, error) {
	env := decodeEnv(r.memory)
	ob := obligationOf(env, id)
	ob.NativeClosePending = terminal.NativeClosePending
	ob.SemanticCleanupPending = terminal.SemanticCleanupPending
	if terminal.AttemptsUsed > ob.AttemptsUsed {
		ob.AttemptsUsed = terminal.AttemptsUsed
	}
	if terminal.Phase == life.PhaseCleanup && !terminal.NativeClosePending {
		ob.NativeClosed = true
	}
	if terminal.Phase == life.PhaseCleanup && !terminal.SemanticCleanupPending {
		ob.SemanticCleaned = true
	}
	putObligation(&env, ob)
	raw, err := json.Marshal(env)
	return raw, ob, err
}

// Obligation returns the recorded close obligations of one instance.
func (r *Recovery) Obligation(id life.InstanceID) obligation {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ob := r.obligations[id]; ob != nil {
		return *ob
	}
	return obligation{Instance: id}
}

// Applies is the number of publisher calls that reached the kernel.
func (r *Recovery) Applies() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.applies
}

// ReadbackResolved adopts a committed intent or an ordinary outcome without
// applying it again. A related outcome still awaits its visibility point.
// A contradictory readback changes nothing that was already in memory.
func (r *Recovery) ReadbackResolved() {
	committed := r.store.Recovery()
	r.mu.Lock()
	if r.amb == nil {
		r.mu.Unlock()
		return
	}
	var payload []byte
	if committed != nil {
		payload = committed.Payload
	}
	if r.amb.owned != nil {
		write := r.amb
		r.mu.Unlock()
		r.resolveOwnedReadback(write, payload)
		return
	}
	defer r.mu.Unlock()
	switch {
	case bytes.Equal(payload, r.amb.payload) && r.amb.intent:
		// The intent reached the store and the publisher was not called.
		r.memory = append([]byte(nil), r.amb.prev...)
		r.amb = nil
	case bytes.Equal(payload, r.amb.payload) && !r.amb.intent:
		r.memory = append([]byte(nil), payload...)
		r.pending = nil
		r.amb = nil
	case bytes.Equal(payload, r.amb.prev):
		if !r.amb.intent {
			r.pending = append([]byte(nil), r.amb.payload...)
		}
		r.amb = nil
	}
}

// settlePending writes an accepted outcome the publisher already applied when
// that outcome is not yet the committed envelope. The next commit has to
// build on it. Leaving the unapplied intent in memory and then clearing the
// pending outcome drops the accepted publication from recovery.
func (r *Recovery) settlePending(ctx context.Context) error {
	r.mu.Lock()
	if r.amb != nil {
		r.mu.Unlock()
		return r.refusal()
	}
	pending := append([]byte(nil), r.pending...)
	r.mu.Unlock()
	if pending == nil {
		return nil
	}
	if err := r.store.CommitRecovery(ctx, r.material(pending)); err != nil {
		if !r.store.AdmissionOpen() {
			r.mu.Lock()
			prev := append([]byte(nil), r.memory...)
			r.mu.Unlock()
			return r.hold(&ambiguousWrite{payload: pending, prev: prev}, err)
		}
		return err
	}
	r.mu.Lock()
	r.memory, r.pending = pending, nil
	r.mu.Unlock()
	return nil
}

func (r *Recovery) commit(ctx context.Context, session *Session, staged stagedCommit) error {
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	if err := r.settlePending(ctx); err != nil {
		return err
	}
	if ownedPublisher(session.id) {
		if err := r.svc.restampOwnedBatch(&staged.batch); err != nil {
			return err
		}
		if taken, err := r.commitSuccession(ctx, session, staged.batch); taken {
			return err
		}
	}
	// Outside r.mu: a succession takes it under the service lock.
	repeated := r.svc.repeats(staged.batch)
	r.mu.Lock()
	if r.amb != nil {
		r.mu.Unlock()
		return r.refusal()
	}
	mono, err := r.svc.publicationMono()
	if err != nil {
		r.mu.Unlock()
		return err
	}
	r.seq++
	seq := r.seq
	prev := append([]byte(nil), r.memory...)
	// An intent no publication followed is not kept beside the next one. prev
	// stays what the store holds, which a write in doubt is settled against.
	base, err := r.acceptedBase(prev)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	receipt := r.svc.receipt.now()
	record := journalRecord{
		Seq: seq, Batch: staged.batch, Sources: staged.sources, Routes: staged.routes, Serials: staged.serials,
		Samples: staged.samples, Links: staged.links, Drop: staged.drop, Ops: staged.ops, Receipt: receipt,
		Instance: session.id, Generation: session.spec.Generation, Asset: session.spec.Asset, Outcome: "",
		Graph: session.spec.Graph, Driver: session.spec.Driver, Owner: session.spec.Instance, Delegated: session.delegated,
		Source: session.spec.Source, Epoch: session.spec.Epoch, Publication: mono,
		Retirement: journalRetirementOf(staged.declaredReplay), Repeated: repeated,
	}
	intent, err := r.finish(appendRecord(base, record))
	if err != nil {
		r.mu.Unlock()
		return err
	}
	r.mu.Unlock()
	if err := r.store.CommitRecovery(ctx, r.material(intent)); err != nil {
		if !r.store.AdmissionOpen() {
			return r.hold(&ambiguousWrite{payload: intent, prev: prev, intent: true}, err)
		}
		return err
	}
	r.mu.Lock()
	r.memory = intent
	before := r.beforeApply
	r.mu.Unlock()
	if before != nil {
		before()
	}
	r.svc.receipt.force(receipt)
	r.svc.receipt.pinPublication(mono)
	err = r.svc.apply(ctx, session, staged, livePublication)
	r.svc.receipt.clear()
	if err != nil {
		return err
	}
	position := r.svc.positionUnsafe()
	r.mu.Lock()
	r.applies++
	record.Outcome, record.Applied, record.Position = "accepted", true, position
	r.noteApplied(record)
	r.homes.note(record)
	r.mu.Unlock()
	next, err := appendRecord(base, record)
	if err != nil {
		return err
	}
	// Entries that cannot be folded stay as entries.
	if shortened, err := r.shorten(ctx, next); err == nil {
		next = shortened
	}
	outcome, err := r.finish(next, nil)
	if err != nil {
		return err
	}
	if err := r.store.CommitRecovery(ctx, r.material(outcome)); err != nil {
		if !r.store.AdmissionOpen() {
			return r.hold(&ambiguousWrite{payload: outcome, prev: intent}, err)
		}
		r.mu.Lock()
		r.pending = outcome
		r.mu.Unlock()
		return err
	}
	r.mu.Lock()
	r.memory, r.pending = outcome, nil
	r.mu.Unlock()
	return nil
}

// repeats reports that the batch has the sequence its source's cursor is at.
// The kernel takes only an exact retry there, and the cut stays as it is.
func (s *Service) repeats(batch v1.PublicationBatch) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.heldLocked(batch.AssetID)
	return held != nil && publicationCursor(held.rest, batch).LastSequence == batch.Sequence
}

func (s *Service) positionUnsafe() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.position
}

func (r *Recovery) hold(w *ambiguousWrite, err error) error {
	r.mu.Lock()
	r.amb = w
	if !w.intent && w.owned == nil {
		r.pending = append([]byte(nil), w.payload...)
	}
	arm := r.arm
	r.mu.Unlock()
	if arm != nil {
		arm()
	}
	return err
}

func (r *Recovery) material(payload []byte) *life.RecoveryMaterial {
	return &life.RecoveryMaterial{DriverIDs: r.driverIDs(payload), MaxDesiredRevision: 0, Payload: payload}
}

func (r *Recovery) driverIDs(payload []byte) []life.InstanceID {
	env := decodeEnv(payload)
	var ids []life.InstanceID
	for _, owner := range env.Owners {
		ids = append(ids, owner.Instance)
	}
	for _, item := range env.State.history() {
		ids = append(ids, item.owner)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return slices.DeleteFunc(ids, func(id life.InstanceID) bool { return id == "" })
}

func (s *Service) markFailed(id life.InstanceID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed[id] = true
	for asset, owner := range s.ownerOf {
		if owner == id {
			s.hidden[asset] = true
		}
	}
}

var errNullJournal = errors.New("runtime: the stored entries of a publisher have a null")

// journalEntries are the stored entries of one publisher. Every writer stores
// them as an array of objects, so a null in place of the array or of an entry is
// damage and no empty journal. An empty array is one.
func journalEntries(stored json.RawMessage) ([]json.RawMessage, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(stored, &raws); err != nil {
		return nil, err
	}
	if raws == nil || slices.ContainsFunc(raws, func(raw json.RawMessage) bool { return string(raw) == "null" }) {
		return nil, errNullJournal
	}
	return raws, nil
}

// decodeJournal decodes the stored entries of one publisher, all or none.
func decodeJournal(stored json.RawMessage) ([]journalRecord, error) {
	if _, err := journalEntries(stored); err != nil {
		return nil, err
	}
	var records []journalRecord
	err := json.Unmarshal(stored, &records)
	return records, err
}

func appendRecord(prev []byte, record journalRecord) ([]byte, error) {
	env := decodeEnv(prev)
	if record.Outcome == "accepted" && record.Applied {
		env.Position = max(env.Position, record.Position)
		env.noteHomes(record)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return nil, err
	}
	var records []json.RawMessage
	for i := range env.Owners {
		if env.Owners[i].Instance != record.Instance {
			continue
		}
		if len(env.Owners[i].Records) > 0 {
			if records, err = journalEntries(env.Owners[i].Records); err != nil {
				return nil, err
			}
		}
		records = append(records, raw)
		encoded, err := json.Marshal(records)
		if err != nil {
			return nil, err
		}
		env.Owners[i].Records = encoded
		return stamp(env)
	}
	encoded, err := json.Marshal([]json.RawMessage{raw})
	if err != nil {
		return nil, err
	}
	env.Owners = append(env.Owners, ownerBlob{Instance: record.Instance, Records: encoded})
	sort.Slice(env.Owners, func(i, j int) bool { return env.Owners[i].Instance < env.Owners[j].Instance })
	return stamp(env)
}

// acceptedBase is what the next entry is stored after: the accepted entries of
// prev, with the last homes the latest restore completed. The caller holds r.mu.
func (r *Recovery) acceptedBase(prev []byte) ([]byte, error) {
	base, err := withoutUnaccepted(prev)
	if err != nil || !r.homesAhead {
		return base, err
	}
	env := decodeEnv(base)
	if env.State == nil {
		env.State = &recoveryState{}
	}
	env.State.Homes = r.homes
	return stamp(env)
}

// noteHomes keeps the last homes of an accepted entry beside the entries.
func (env *diskEnv) noteHomes(record journalRecord) {
	var homes resourceHomes
	if env.State != nil {
		homes = env.State.Homes
	}
	homes.note(record)
	if len(homes) == 0 {
		return
	}
	if env.State == nil {
		env.State = &recoveryState{}
	}
	env.State.Homes = homes
}

func stamp(env diskEnv) ([]byte, error) {
	return json.Marshal(env)
}

func (r *Recovery) finish(raw []byte, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	env := decodeEnv(raw)
	sample, sampleErr := r.svc.clock.Sample()
	if sampleErr != nil {
		return raw, nil
	}
	anchor, anchorErr := r.svc.clock.Anchor(sample)
	if anchorErr != nil {
		return raw, nil
	}
	env.Anchor, env.Sample = anchor, sample
	return json.Marshal(env)
}

func decodeEnv(raw []byte) diskEnv {
	var env diskEnv
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &env)
	}
	return env
}

func obligationOf(env diskEnv, id life.InstanceID) obligation {
	for _, ob := range env.Obligations {
		if ob.Instance == id {
			return ob
		}
	}
	return obligation{Instance: id}
}

func putObligation(env *diskEnv, ob obligation) {
	for i := range env.Obligations {
		if env.Obligations[i].Instance == ob.Instance {
			env.Obligations[i] = ob
			return
		}
	}
	env.Obligations = append(env.Obligations, ob)
	sort.Slice(env.Obligations, func(i, j int) bool { return env.Obligations[i].Instance < env.Obligations[j].Instance })
}

// anchorNow records the clock anchor on the committed envelope when a sample
// is available. A sample error leaves the previous anchor in place.
func (r *Recovery) anchorNow(ctx context.Context) error {
	sample, err := r.svc.clock.Sample()
	if err != nil {
		return err
	}
	anchor, err := r.svc.clock.Anchor(sample)
	if err != nil {
		return err
	}
	r.mu.Lock()
	env := decodeEnv(r.memory)
	env.Anchor, env.Sample = anchor, sample
	raw, err := json.Marshal(env)
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if err := r.store.CommitRecovery(ctx, r.material(raw)); err != nil {
		return err
	}
	r.mu.Lock()
	r.memory = raw
	r.mu.Unlock()
	return nil
}
