package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"sync"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// SessionSpec is one instance session's ownership stamp. Validators and Graph
// are the publication kernel's construction contract: a fact the kernel's
// registered packs do not cover is rejected by that kernel.
type SessionSpec struct {
	Driver     driver.DriverKind
	Instance   driver.InstanceKey
	Asset      v1.AssetID
	Source     v1.SourceID
	Epoch      v1.SourceEpochID
	Generation v1.Uint64
	Validators []v1.PackValidator
	Graph      bool
	Scope      driver.Filter
}

// Session is one instance generation's transactional publisher and scoped read.
type Session struct {
	svc                 *Service
	spec                SessionSpec
	scope               driver.Filter
	id                  life.InstanceID
	mu                  sync.Mutex
	pin                 *graph.CutRef
	open                *transaction
	fenced              bool
	observation         *observationAuthority
	delegated           bool
	retiringObservation bool
	ops                 []identity.OperatorLink
	seq                 uint64
	lineages            []sources.Lineage
	factLineages        map[factLineageKey]sources.Lineage
	sources             []sessionSource
	sourceAt            map[string]int // the place of a source's key in sources
	// ended records that an accepted batch retired the session's epoch. The
	// service lock guards it.
	ended bool
}

type factLineageKey struct {
	candidate v1.CandidateID
	revision  v1.Uint64
}

// OpenSession gives one started instance its publisher. The asset is known to
// capture from this moment, so a capture that does not include it lists it.
func (s *Service) OpenSession(spec SessionSpec) (*Session, error) {
	return s.openSession(spec, nil)
}

func (s *Service) openSession(spec SessionSpec, observation *observationAuthority) (*Session, error) {
	if err := spec.Driver.Validate(); err != nil {
		return nil, err
	}
	if err := spec.Instance.Validate(); err != nil {
		return nil, err
	}
	if err := spec.Asset.Validate(); err != nil {
		return nil, err
	}
	if err := spec.Source.Validate(); err != nil {
		return nil, err
	}
	if err := spec.Epoch.Validate(); err != nil {
		return nil, err
	}
	if err := spec.Generation.Validate(); err != nil {
		return nil, err
	}
	if spec.Generation == "0" {
		return nil, errors.New("runtime: generation is zero")
	}
	if err := spec.Scope.Validate(); err != nil {
		return nil, err
	}
	session := &Session{
		svc: s, spec: spec, scope: cloneFilter(spec.Scope), observation: observation, delegated: observation != nil,
		id: life.Ref{Driver: spec.Driver, Instance: spec.Instance}.ID(),
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed[session.id] {
		return nil, &v1.Error{ID: v1.StaleDriverGeneration, Detail: "fenced generation"}
	}
	if _, err := s.kernel(spec); err != nil {
		return nil, err
	}
	if _, _, ok := s.kernels[spec.Asset].Current(); !ok {
		s.known[spec.Asset] = graph.NotIncludedSourceUnavailable
	}
	if observation == nil {
		s.ownerOf[spec.Asset] = session.id
	}
	session.ended = s.epochEndedLocked(spec.Asset, spec.Source, spec.Epoch) ||
		s.epochStateLocked(spec.Asset, spec.Source, spec.Epoch) == v1.SourceRetired
	s.sessions = append(s.sessions, session)
	if s.recovery != nil && observation == nil {
		s.recovery.note(spec)
	}
	return session, nil
}

func (s *Service) kernel(spec SessionSpec) (*v1.PublicationKernel, error) {
	if kernel, ok := s.kernels[spec.Asset]; ok {
		return kernel, nil
	}
	options := s.publication
	if spec.Graph {
		options.Catalog = s.catalog
	}
	kernel, err := v1.NewPublicationKernelWithOptions(spec.Asset, options, spec.Validators...)
	if err != nil {
		return nil, err
	}
	s.kernels[spec.Asset] = kernel
	return kernel, nil
}

// epochStateLocked is the state of the epoch in the asset's snapshot, and empty
// when the snapshot holds no descriptor of it.
func (s *Service) epochStateLocked(asset v1.AssetID, source v1.SourceID, epoch v1.SourceEpochID) v1.SourceState {
	held := s.heldLocked(asset)
	if held == nil {
		return ""
	}
	for _, descriptor := range held.rest.Sources {
		if descriptor.SourceID == source && descriptor.SourceEpochID == epoch {
			return descriptor.State
		}
	}
	return ""
}

// endSessionsLocked ends the sessions of each epoch the accepted batch retired.
func (s *Service) endSessionsLocked(batch v1.PublicationBatch) {
	for _, session := range s.sessions {
		if session.spec.Asset == batch.AssetID && session.spec.Source == batch.SourceID &&
			slices.Contains(batch.SourceRetirements, session.spec.Epoch) {
			session.ended = true
		}
	}
}

// epochEndedLocked reports that the service has ended a session of the epoch.
func (s *Service) epochEndedLocked(asset v1.AssetID, source v1.SourceID, epoch v1.SourceEpochID) bool {
	return slices.ContainsFunc(s.sessions, func(session *Session) bool {
		return session.ended && session.spec.Asset == asset && session.spec.Source == source && session.spec.Epoch == epoch
	})
}

// removedEpochLocked refuses a late batch of an epoch that has left the
// snapshot. The kernel keeps no record of that epoch and would take a batch
// that declares it under the current revision for a new one, so the service,
// which ended the session, refuses it.
func (s *Service) removedEpochLocked(session *Session) error {
	if !session.ended || s.epochStateLocked(session.spec.Asset, session.spec.Source, session.spec.Epoch) != "" {
		return nil
	}
	return &v1.Error{ID: v1.StaleSourceEpoch, Detail: "source epoch left the snapshot"}
}

func (s *Service) removedEpoch(session *Session) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.removedEpochLocked(session)
}

// Fence discards later commits of this generation and keeps its declaration.
func (s *Session) Fence() {
	s.svc.mu.Lock()
	s.svc.stopGeneration(s.spec.Source, s.spec.Epoch, s.spec.Generation)
	s.svc.mu.Unlock()
	s.mu.Lock()
	s.fenced = true
	s.mu.Unlock()
}

func fenceKey(source v1.SourceID, epoch v1.SourceEpochID, generation v1.Uint64) string {
	return string(source) + "\x00" + string(epoch) + "\x00" + string(generation)
}

func (s *Session) fencedNow() bool {
	s.mu.Lock()
	local := s.fenced
	spec := s.spec
	s.mu.Unlock()
	if local {
		return true
	}
	s.svc.mu.Lock()
	defer s.svc.mu.Unlock()
	return s.svc.fencedGen[fenceKey(spec.Source, spec.Epoch, spec.Generation)]
}

// DeclareOperator stages an operator identity declaration on this session.
// It stays pending until a batch of this ownership carries it.
func (s *Session) DeclareOperator(link identity.OperatorLink) {
	s.mu.Lock()
	s.ops = append(s.ops, link)
	s.mu.Unlock()
}

// WithdrawOperator drops a declaration. The next eligible batch withdraws the
// published association through the same transaction.
func (s *Session) WithdrawOperator(native v1.EvidenceRef) {
	s.mu.Lock()
	kept := s.ops[:0]
	for _, link := range s.ops {
		if link.Native != native {
			kept = append(kept, link)
		}
	}
	s.ops = kept
	s.mu.Unlock()
}

// Lineages returns the formula lineage of the last applied commit, including a
// missing, stale or withdrawn input.
func (s *Session) Lineages() []sources.Lineage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]sources.Lineage(nil), s.lineages...)
}

// FactLineage returns the declared lineage of an exact stamped candidate from
// the session's last applied commit.
func (s *Session) FactLineage(candidate v1.CandidateID, revision v1.Uint64) (sources.Lineage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	line, found := s.factLineages[factLineageKey{candidate: candidate, revision: revision}]
	line.Origin.Evidence = cloneOf(line.Origin.Evidence)
	return line, found
}

// Prepare fills the ownership stamp, the next sequence, the expected semantic
// revision and the batch digest. The caller mutates the batch first.
func (s *Session) Prepare(mutate func(*v1.PublicationBatch)) (v1.PublicationBatch, error) {
	spec := s.spec
	expected := v1.Uint64("0")
	// A rejected batch does not advance the kernel cursor, so the next batch
	// repeats that sequence. The first sequence of a generation stays 1 until
	// one commit is accepted.
	seq := uint64(1)
	if current, ok := s.svc.committed(spec.Asset); ok {
		expected = current.Revisions.Semantic
		if n := cursorSequence(current, spec); n > 0 {
			seq = n + 1
		}
	}
	s.mu.Lock()
	s.seq = seq
	s.mu.Unlock()
	batch := blankBatch(spec, seq, expected, s.svc.wall())
	if mutate != nil {
		mutate(&batch)
	}
	digest, err := batch.ComputedDigest()
	if err != nil {
		return v1.PublicationBatch{}, err
	}
	batch.BatchDigest = digest
	return batch, nil
}

func blankBatch(spec SessionSpec, seq uint64, expected v1.Uint64, observed v1.TimePoint) v1.PublicationBatch {
	return v1.PublicationBatch{
		Contract: v1.ContractKernelV1, BatchID: v1.BatchID(fmt.Sprintf("batch:%s:%s:%d", spec.Source, spec.Generation, seq)),
		AssetID: spec.Asset, SourceID: spec.Source, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
		Sequence: v1.Uint64(strconv.FormatUint(seq, 10)), ExpectedSemanticRevision: expected, ObservedAt: observed,
		SourceUpserts: []v1.SourceDescriptor{}, SourceRetirements: []v1.SourceEpochID{}, BindingUpserts: []v1.NativeBinding{},
		IdentityLinkUpserts: []v1.IdentityLink{}, FactUpserts: []v1.FactCandidate{}, FactWithdrawals: []v1.CandidateID{},
		ServiceUpserts: []v1.ServiceInstance{}, ServiceWithdrawals: []v1.ServiceInstanceID{},
		CapabilityUpserts: []v1.CapabilityInstance{}, CapabilityWithdrawals: []v1.CapabilityInstanceID{},
		GenerationFences: []v1.GenerationFence{},
	}
}

// Begin opens the session's one transaction.
func (s *Session) Begin(ctx context.Context) (driver.PublicationTransaction, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !s.retiringObservation {
		if err := s.svc.removedEpoch(s); err != nil {
			return nil, err
		}
		if s.fencedNow() || s.svc.failedNow(s.id) {
			return nil, &v1.Error{ID: v1.StaleDriverGeneration, Detail: "fenced generation"}
		}
	}
	if s.svc.recovery != nil && s.svc.recovery.blocked() {
		return nil, s.svc.recovery.refusal()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open != nil {
		return nil, errors.New("runtime: a transaction is already open")
	}
	tx := &transaction{session: s}
	s.open = tx
	return tx, nil
}

func (s *Service) failedNow(id life.InstanceID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed[id]
}

// transaction is one publication commit of a session.
type transaction struct {
	session *Session
	batch   *v1.PublicationBatch
	sources []driver.Source
	routes  []driver.SettingRoute
	serials []driver.ManufacturerSerialClaim
	samples []driver.Sample
	links   []driver.LinkClaim
	drop    []driver.SourceRef
	formula *driver.Formula
	origin  driver.Origin
	self    driver.InputRef
	hasLine bool
	closed  bool

	retirements []declaredRetirement
}

func (t *transaction) OperatorLinks(upserts []v1.NativeBinding) []v1.IdentityLink {
	session := t.session
	session.mu.Lock()
	closed := t.closed
	spec := session.spec
	declared := append([]identity.OperatorLink(nil), session.ops...)
	session.mu.Unlock()
	if closed || session.fencedNow() {
		return nil
	}
	snap, present := session.svc.committed(spec.Asset)
	pending := identity.PendingOperatorLinks(declared, snap, present, spec.Asset, spec.Source, spec.Epoch, spec.Generation, upserts)
	// A withdrawn link is the one of the held snapshot. The driver gets its own.
	links, err := cloneValue(pending)
	if err != nil {
		return nil
	}
	return links
}

func (t *transaction) AdmitManufacturerSerial(claim driver.ManufacturerSerialClaim) error {
	if err := claim.Validate(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.serials = append(t.serials, claim)
	return nil
}

func (t *transaction) Stage(batch v1.PublicationBatch) error {
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	if t.batch != nil {
		return errors.New("runtime: a batch is already staged")
	}
	t.batch = &batch
	return nil
}

type declaredRetirement struct {
	key v1.FactKey
	id  v1.CandidateID
}

type declaredRetirementReplay struct {
	owner    life.InstanceID
	prepared v1.Digest
	requests []declaredRetirement
}

func (r declaredRetirementReplay) matches(other declaredRetirementReplay) bool {
	return r.owner == other.owner && r.prepared == other.prepared &&
		slices.EqualFunc(r.requests, other.requests, func(a, b declaredRetirement) bool {
			return a.id == b.id && sameFactKey(a.key, b.key)
		})
}

// RetireOwnedDeclaredCandidate stages an exact committed declared candidate
// for retirement. Commit checks the issuing owner and fact key.
func (t *transaction) RetireOwnedDeclaredCandidate(key v1.FactKey, id v1.CandidateID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	frozen, err := cloneValue(key)
	if err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.retirements = append(t.retirements, declaredRetirement{key: frozen, id: id})
	return nil
}

func (t *transaction) DeclareSource(source driver.Source) error {
	if err := source.Validate(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.sources = append(t.sources, source)
	return nil
}

func (t *transaction) DeclareSettingRoute(route driver.SettingRoute) error {
	if err := route.Validate(); err != nil {
		return err
	}
	frozen, err := cloneValue(route)
	if err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.routes = append(t.routes, frozen)
	return nil
}

// StageSample stages one sample with the batch. A rejected commit admits none.
func (t *transaction) StageSample(sample driver.Sample) error {
	if err := sample.From.Validate(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.samples = append(t.samples, sample)
	return nil
}

// StageLink stages one link claim. The claim is kept whether or not its
// target is present.
func (t *transaction) StageLink(claim driver.LinkClaim) error {
	if err := claim.Validate(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.links = append(t.links, claim)
	return nil
}

// WithdrawSource stages an explicit withdrawal of a source declaration.
func (t *transaction) WithdrawSource(ref driver.SourceRef) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.drop = append(t.drop, ref)
	return nil
}

// StageFormula resolves every input against the session's pinned cut before
// the commit changes source state.
func (t *transaction) StageFormula(self driver.InputRef, origin driver.Origin, formula *driver.Formula) error {
	if err := origin.Validate(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.closed {
		return errors.New("runtime: the transaction is closed")
	}
	t.self, t.origin, t.formula, t.hasLine = self, origin, formula, true
	return nil
}

func (t *transaction) Abort(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	t.closed = true
	if t.session.open == t {
		t.session.open = nil
	}
	return nil
}

func (t *transaction) Commit(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	session := t.session
	if !session.retiringObservation {
		if err := session.svc.removedEpoch(session); err != nil {
			return err
		}
		if session.fencedNow() || session.svc.failedNow(session.id) {
			return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "fenced generation"}
		}
	}
	session.mu.Lock()
	if t.closed {
		session.mu.Unlock()
		return errors.New("runtime: the transaction is closed")
	}
	t.closed = true
	if session.open == t {
		session.open = nil
	}
	if t.batch == nil {
		session.mu.Unlock()
		return errors.New("runtime: no batch is staged")
	}
	staged := t.snapshot()
	retirements := t.retirements
	session.mu.Unlock()
	if err := staged.owns(session.spec); err != nil {
		return err
	}
	if len(retirements) != 0 {
		if err := session.svc.sealDeclaredRetirements(session, &staged, retirements); err != nil {
			return err
		}
	}
	if session.observation != nil {
		if err := session.observation.admits(staged); err != nil {
			return err
		}
	}
	if err := staged.serialOwners(session); err != nil {
		return err
	}
	if err := staged.operators(session); err != nil {
		return err
	}
	lineage, err := staged.lineage(session)
	if err != nil {
		return err
	}
	staged.formulaLineage = lineage
	if session.svc.recovery != nil {
		return session.svc.recovery.commit(ctx, session, staged)
	}
	return session.svc.apply(ctx, session, staged, livePublication)
}

// sealDeclaredRetirements converts authorized requests into ordinary batch
// withdrawals before journaling. An intervening publication is checked by the
// kernel's expected semantic revision when it applies the sealed batch.
func (s *Service) sealDeclaredRetirements(session *Session, staged *stagedCommit, requests []declaredRetirement) error {
	if session.delegated {
		return &v1.Error{ID: v1.InvalidValue, Detail: "declared retirement requires an owner session"}
	}
	batch := &staged.batch
	if err := batch.Validate(); err != nil {
		return err
	}
	replay := declaredRetirementReplay{owner: session.id, prepared: batch.BatchDigest, requests: requests}
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.heldLocked(batch.AssetID)
	current, present := held.snapshot(), held != nil
	cursor := publicationCursor(current, *batch)
	replaying := cursor.LastSequence == batch.Sequence
	if replaying && !s.declaredReplays[cursor.LastBatchDigest].matches(replay) {
		return &v1.Error{ID: v1.SequenceConflict, Detail: "declared retirement replay"}
	}
	if !replaying && present && batch.ExpectedSemanticRevision != current.Revisions.Semantic {
		return &v1.Error{ID: v1.RevisionConflict, Detail: "declared retirement semantic revision"}
	}
	issuers := s.declaredIssuers[batch.AssetID]
	withdrawals := slices.Clone(batch.FactWithdrawals)
	for _, request := range requests {
		if !replaying && (issuers[request.id] != session.id || !hasDeclaredCandidate(current, request)) {
			return &v1.Error{ID: v1.InvalidValue, Detail: "declared retirement candidate, key or issuing owner"}
		}
		withdrawals = append(withdrawals, request.id)
	}
	slices.Sort(withdrawals)
	batch.FactWithdrawals = slices.Compact(withdrawals)
	digest, err := batch.ComputedDigest()
	if err != nil {
		return err
	}
	batch.BatchDigest = digest
	staged.declaredReplay = replay
	return nil
}

func hasDeclaredCandidate(snapshot v1.Snapshot, request declaredRetirement) bool {
	for _, envelope := range snapshot.Facts {
		for _, candidate := range envelope.Candidates {
			if candidate.CandidateID == request.id && candidate.Origin.Kind == v1.OriginDeclared && sameFactKey(envelope.Key, request.key) {
				return true
			}
		}
	}
	return false
}

// rememberDeclaredIssuers projects accepted upserts into an index of current
// declarations and of the other candidates without a binding. Journal replay
// supplies the same issuing owner as live apply. The index grants retirement
// of a declared candidate only; a withdrawal reads it for the rest.
func (s *Service) rememberDeclaredIssuers(owner life.InstanceID, batch v1.PublicationBatch, before, after v1.Snapshot) {
	issuers := s.declaredIssuers[batch.AssetID]
	if len(issuers) == 0 && len(batch.FactUpserts) == 0 {
		return
	}
	live := make(map[v1.CandidateID]v1.Uint64)
	for _, envelope := range after.Facts {
		for _, candidate := range envelope.Candidates {
			if candidate.Origin.Kind == v1.OriginDeclared || candidate.BindingID == nil {
				live[candidate.CandidateID] = candidate.Revision
			}
		}
	}
	for id := range issuers {
		if _, ok := live[id]; !ok {
			delete(issuers, id)
		}
	}
	for _, candidate := range batch.FactUpserts {
		if candidate.Origin.Kind != v1.OriginDeclared && candidate.BindingID != nil || live[candidate.CandidateID] != candidate.Revision ||
			factCandidate(before, candidate.CandidateID, candidate.Revision) != nil {
			continue
		}
		if issuers == nil {
			issuers = make(map[v1.CandidateID]life.InstanceID)
		}
		issuers[candidate.CandidateID] = owner
	}
	if len(issuers) == 0 {
		delete(s.declaredIssuers, batch.AssetID)
		return
	}
	if s.declaredIssuers == nil {
		s.declaredIssuers = make(map[v1.AssetID]map[v1.CandidateID]life.InstanceID)
	}
	s.declaredIssuers[batch.AssetID] = issuers
}

type stagedCommit struct {
	batch          v1.PublicationBatch
	sources        []driver.Source
	routes         []driver.SettingRoute
	serials        []driver.ManufacturerSerialClaim
	samples        []driver.Sample
	links          []driver.LinkClaim
	drop           []driver.SourceRef
	formula        *driver.Formula
	origin         driver.Origin
	self           driver.InputRef
	hasLine        bool
	declaredReplay declaredRetirementReplay
	ops            []identity.OperatorLink
	formulaLineage []sources.Lineage
}

func (t *transaction) snapshot() stagedCommit {
	return stagedCommit{
		batch: *t.batch, sources: append([]driver.Source(nil), t.sources...),
		routes: append([]driver.SettingRoute(nil), t.routes...), serials: append([]driver.ManufacturerSerialClaim(nil), t.serials...),
		samples: append([]driver.Sample(nil), t.samples...), links: append([]driver.LinkClaim(nil), t.links...),
		drop: append([]driver.SourceRef(nil), t.drop...), formula: t.formula, origin: t.origin, self: t.self, hasLine: t.hasLine,
		ops: append([]identity.OperatorLink(nil), t.session.ops...),
	}
}

func (c stagedCommit) owns(spec SessionSpec) error {
	b := c.batch
	if b.AssetID != spec.Asset || b.SourceID != spec.Source || b.SourceEpochID != spec.Epoch || b.DriverGeneration != spec.Generation {
		return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "publication ownership"}
	}
	return nil
}

func (c stagedCommit) serialOwners(session *Session) error {
	publisher := identity.Publisher{Driver: session.spec.Driver, Instance: session.spec.Instance}
	for _, claim := range c.serials {
		node, ok := session.svc.ledger.Lookup(claim.Member)
		if !ok {
			return identity.ErrUnknownMember
		}
		owned := false
		for _, key := range node.Keys {
			if key.Driver == publisher.Driver && key.Instance == publisher.Instance {
				owned = true
				break
			}
		}
		if !owned {
			return identity.ErrNotOwner
		}
	}
	return nil
}

func (c stagedCommit) operators(session *Session) error {
	spec := session.spec
	snap, present := session.svc.committed(spec.Asset)
	pending := identity.PendingOperatorLinks(c.ops, snap, present, spec.Asset, spec.Source, spec.Epoch, spec.Generation, c.batch.BindingUpserts)
	return identity.CheckOperatorLinks(c.batch.IdentityLinkUpserts, snap, present, pending)
}

func (c stagedCommit) lineage(session *Session) ([]sources.Lineage, error) {
	if !c.hasLine {
		return nil, nil
	}
	for _, candidate := range c.batch.FactUpserts {
		if candidate.CandidateID == c.self.Candidate {
			if err := sources.CheckDeclaredAgreement(c.origin, candidate); err != nil {
				return nil, err
			}
		}
	}
	line, err := sources.CheckLineage(c.self, c.origin, c.formula, session.resolveInput)
	if err != nil {
		return nil, err
	}
	return []sources.Lineage{line}, nil
}

func (c stagedCommit) declaredLineages(member v1.Snapshot) map[factLineageKey]sources.Lineage {
	var lineages map[factLineageKey]sources.Lineage
	for _, upsert := range c.batch.FactUpserts {
		if upsert.Origin.Kind != v1.OriginDeclared {
			continue
		}
		candidate := factCandidate(member, upsert.CandidateID, upsert.Revision)
		if candidate == nil {
			continue
		}
		if lineages == nil {
			lineages = make(map[factLineageKey]sources.Lineage)
		}
		lineages[factLineageKey{candidate: candidate.CandidateID, revision: candidate.Revision}] = sources.Lineage{
			Origin:    driver.Origin{Kind: driver.OriginDeclared, Evidence: cloneOf(candidate.Origin.Evidence)},
			Freshness: v1.FreshnessFresh,
		}
	}
	return lineages
}

func (s *Session) resolveInput(ref driver.InputRef) (sources.Input, bool) {
	if s.fencedNow() || s.svc.failedNow(s.id) {
		return sources.Input{}, false
	}
	s.mu.Lock()
	pin := s.pin
	s.mu.Unlock()
	if pin == nil || viewKey(*pin) != viewKey(ref.At) {
		return sources.Input{}, false
	}
	view, err := s.svc.Lookup(context.Background(), ref.At)
	if err != nil {
		return sources.Input{}, false
	}
	var matched []v1.Snapshot
	for _, snap := range view.Members {
		if !inFilter(s.scope, snap.AssetID) || !inFilter(view.Filter, snap.AssetID) {
			continue
		}
		if homes(view, snap, ref) {
			matched = append(matched, snap)
		}
	}
	if len(matched) != 1 {
		return sources.Input{}, false
	}
	candidate := factCandidate(matched[0], ref.Candidate, ref.Revision)
	if candidate == nil {
		return sources.Input{}, false
	}
	evaluated, err := v1.EvaluateSnapshot(matched[0], view.Evaluation)
	if err != nil {
		return sources.Input{}, false
	}
	var fact v1.EvaluatedFact
	found := false
	for _, item := range evaluated.Facts {
		if item.CandidateID == ref.Candidate && item.CandidateRevision == ref.Revision {
			fact, found = item, true
			break
		}
	}
	if !found {
		return sources.Input{}, false
	}
	return sources.Input{Candidate: *candidate, Evaluation: fact}, true
}

// homes reports that the candidate ref names is a candidate of ref's subject in
// this member. Holding both in one snapshot does not associate them: the
// candidate is the subject's when a source of that subject sampled it, when its
// own key names the subject, or, with neither, when the only subject declared
// for its key in this member is that one.
func homes(view View, snap v1.Snapshot, ref driver.InputRef) bool {
	candidate := factCandidate(snap, ref.Candidate, ref.Revision)
	if candidate == nil {
		return false
	}
	var holders []driver.SourceRef
	if view.frozen != nil {
		holders = view.frozen.Holders(snap.AssetID, ref.Candidate)
	}
	for _, holder := range holders {
		if holder.For.Subject == ref.Subject {
			return true
		}
	}
	// The catalog names the dimension that carries a fact's subject. A key with
	// that dimension names one subject and no other.
	var subjectDimension v1.DefinitionID
	if view.Catalog != nil {
		subject, ok := view.Catalog.FactSubject(v1.PackRef{ID: candidate.Key.PackID, Version: candidate.Key.PackVersion}, candidate.Key.FactID)
		if ok && subject.Resolved {
			subjectDimension = subject.Dimension
		}
	}
	for _, dimension := range candidate.Key.Dimensions {
		if dimension.ID == subjectDimension && dimension.Value.Text != nil {
			return *dimension.Value.Text == string(ref.Subject.ID) && homedOn(view, ref.Subject)
		}
	}
	for _, dimension := range candidate.Key.Dimensions {
		if dimension.Value.Text != nil && *dimension.Value.Text == string(ref.Subject.ID) {
			return homedOn(view, ref.Subject)
		}
	}
	if len(holders) != 0 {
		return false
	}
	key := canonicalFactKey(candidate.Key)
	declared := map[driver.NodeRef]bool{}
	for _, source := range view.Sources {
		if canonicalFactKey(source.For.Key) != key {
			continue
		}
		ev, ok := view.Evals[sources.KeyOf(driver.SourceRef{For: source.For, Producer: source.Producer, PathKey: source.PathKey})]
		if ok && ev.Member.AssetID == snap.AssetID && ev.Member.SnapshotID == snap.SnapshotID {
			declared[source.For.Subject] = true
		}
	}
	return len(declared) == 1 && declared[ref.Subject]
}

// homedOn reports that subject's bridge is one the capture places its resource
// on. A resource no node or declaration names is on the installation's bridge,
// and on any bridge when the capture holds no installation.
func homedOn(view View, subject driver.NodeRef) bool {
	var named []driver.NodeRef
	for _, node := range view.Nodes {
		named = append(named, node.Ref)
	}
	for _, source := range view.Sources {
		named = append(named, source.For.Subject, source.Producer)
	}
	known := false
	for _, ref := range named {
		if ref == subject {
			return true
		}
		known = known || ref.ID == subject.ID
	}
	return !known && (len(view.Nodes) == 0 || view.Nodes[0].Ref.Bridge == subject.Bridge)
}

func factCandidate(snap v1.Snapshot, id v1.CandidateID, revision v1.Uint64) *v1.FactCandidate {
	for _, envelope := range snap.Facts {
		for i := range envelope.Candidates {
			if envelope.Candidates[i].CandidateID == id && envelope.Candidates[i].Revision == revision {
				candidate := envelope.Candidates[i]
				return &candidate
			}
		}
	}
	for _, record := range snap.Retained {
		if record.Candidate.CandidateID == id && record.Candidate.Revision == revision {
			candidate := record.Candidate
			return &candidate
		}
	}
	return nil
}

type publicationPath bool

const (
	livePublication publicationPath = false
	trustedJournal  publicationPath = true
)

func (s *Service) apply(ctx context.Context, session *Session, staged stagedCommit, path publicationPath) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	mono, err := s.publicationMono()
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !session.retiringObservation {
		if path == livePublication {
			if err := s.removedEpochLocked(session); err != nil {
				return err
			}
		}
		if s.fencedGen[fenceKey(session.spec.Source, session.spec.Epoch, session.spec.Generation)] || s.failed[session.id] || s.hidden[staged.batch.AssetID] {
			return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "fenced generation"}
		}
	}
	owned := ownedPublisher(session.id)
	if owned && path == livePublication {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := s.kernel(session.spec); err != nil {
			return err
		}
	}
	kernel := s.kernels[staged.batch.AssetID]
	if kernel == nil {
		return errors.New("runtime: the asset has no publication kernel")
	}
	apply := func(accept func(v1.Snapshot) error) error {
		var err error
		if path == trustedJournal {
			_, _, err = kernel.ReplayAcceptedIf(v1.AcceptedPublication{Batch: staged.batch, PublicationMonotonic: mono}, accept)
		} else {
			_, _, err = kernel.ApplyIf(staged.batch, mono, accept)
		}
		return err
	}
	before := s.heldLocked(staged.batch.AssetID).snapshot()
	if path == livePublication && session.observation != nil {
		if err := s.checkObservationOwner(staged.batch.AssetID, before, session.observation); err != nil {
			return err
		}
		if err := session.observation.admitsWithdrawals(staged.batch, before); err != nil {
			return err
		}
	}
	// An equal sequence is this source's accepted batch. Apply returns the
	// historical snapshot and leaves the kernel's current member unchanged,
	// so admission and the runtime cursor must not follow that snapshot.
	cursor := publicationCursor(before, staged.batch)
	if cursor.LastSequence != "" && cursor.LastSequence == staged.batch.Sequence {
		if len(staged.declaredReplay.requests) != 0 && !s.declaredReplays[cursor.LastBatchDigest].matches(staged.declaredReplay) {
			return &v1.Error{ID: v1.SequenceConflict, Detail: "declared retirement replay"}
		}
		return apply(nil)
	}
	if path == livePublication {
		if err := s.checkOwnedPublication(staged.batch, before, owned); err != nil {
			return err
		}
	}
	var admission *sampleAdmission
	if err := apply(func(after v1.Snapshot) error {
		if before.SnapshotID != "" && before.SnapshotID == after.SnapshotID {
			return nil
		}
		// after is the one copy of the snapshot the host takes. The sources and
		// the replay history hold it together, and the source table names it.
		admission = prepareAdmission(staged, holdSnapshot(after, s.held[staged.batch.AssetID]))
		return s.admissionReady(session, staged, admission)
	}); err != nil {
		return err
	}
	s.endSessionsLocked(staged.batch)
	if admission == nil {
		return nil
	}
	s.held[staged.batch.AssetID] = admission.member
	current := admission.member.snapshot()
	if err := s.admitLocked(session, staged, before, admission); err != nil {
		return err
	}
	s.rememberDeclaredIssuers(session.id, staged.batch, before, current)
	s.rememberOwnedPublication(staged.batch, current, owned)
	delete(s.declaredReplays, cursor.LastBatchDigest)
	if len(staged.declaredReplay.requests) != 0 {
		if s.declaredReplays == nil {
			s.declaredReplays = make(map[v1.Digest]declaredRetirementReplay)
		}
		s.declaredReplays[staged.batch.BatchDigest] = staged.declaredReplay
	}
	session.mu.Lock()
	session.lineages = staged.formulaLineage
	session.factLineages = staged.declaredLineages(current)
	session.mu.Unlock()
	s.advance(staged.batch.AssetID, mono)
	delete(s.known, staged.batch.AssetID)
	if session.delegated {
		if s.observedScopes == nil {
			s.observedScopes = map[observationScope]SessionSpec{}
		}
		s.observedScopes[observationScopeOf(session.spec)] = session.spec
	} else if !owned {
		s.ownerOf[staged.batch.AssetID] = session.id
	}
	return nil
}

func (s *Service) publicationMono() (v1.MonotonicPoint, error) {
	if point, ok := s.receipt.publicationPoint(); ok {
		return point, nil
	}
	return s.liveMono()
}

func publicationCursor(current v1.Snapshot, batch v1.PublicationBatch) v1.PublicationCursor {
	for _, cursor := range current.Cursors {
		if cursor.SourceID == batch.SourceID && cursor.SourceEpochID == batch.SourceEpochID && cursor.DriverGeneration == batch.DriverGeneration {
			return cursor
		}
	}
	return v1.PublicationCursor{}
}

func cursorSequence(snap v1.Snapshot, spec SessionSpec) uint64 {
	var max uint64
	for _, cursor := range snap.Cursors {
		if cursor.SourceID != spec.Source || cursor.SourceEpochID != spec.Epoch || cursor.DriverGeneration != spec.Generation {
			continue
		}
		n, err := strconv.ParseUint(string(cursor.LastSequence), 10, 64)
		if err != nil || n == ^uint64(0) {
			continue
		}
		if n > max {
			max = n
		}
	}
	return max
}

// admissionReady reports the error admitLocked would return, without changing
// the kernel, the source table or the cursor. The kernel calls it before it
// commits, so it must not call the kernel.
func (s *Service) admissionReady(session *Session, staged stagedCommit, admission *sampleAdmission) error {
	declared := maps.Clone(s.declared)
	var stagedSources []sessionSource
	for _, source := range staged.sources {
		if err := source.Validate(); err != nil {
			return err
		}
		ref := driver.SourceRef{For: source.For, Producer: source.Producer, PathKey: source.PathKey}
		if _, err := v1.CanonicalJSON(ref); err != nil {
			return err
		}
		key := sourceKeyOf(source)
		declared[key] = source
		stagedSources = append(stagedSources, sessionSource{Source: source, key: key})
	}
	for _, ref := range staged.drop {
		delete(declared, string(sources.KeyOf(ref)))
	}
	for _, sample := range staged.samples {
		candidate := admission.candidate(sample)
		if sample.Candidate.Origin.Kind == v1.OriginDeclared && (candidate == nil || candidate.Origin.Kind != v1.OriginDeclared) {
			return errors.New("the member does not carry the exact declared candidate and revision")
		}
		if candidate == nil {
			continue
		}
		if err := admitReady(declared, driver.Sample{From: sample.From, Candidate: *candidate}, admission.member); err != nil {
			return err
		}
	}
	ready := func(source driver.Source, candidate v1.FactCandidate) error {
		return admitReady(declared, driver.Sample{From: source, Candidate: candidate}, admission.member)
	}
	if err := admission.each(session.sources, ready); err != nil {
		return err
	}
	if err := admission.each(stagedSources, ready); err != nil {
		return err
	}
	publisher := identity.Publisher{Driver: session.spec.Driver, Instance: session.spec.Instance}
	if len(staged.serials) > 0 {
		if err := publisher.Validate(); err != nil {
			return err
		}
	}
	for _, claim := range staged.serials {
		if err := claim.Validate(); err != nil {
			return err
		}
		node, ok := s.ledger.Lookup(claim.Member)
		if !ok {
			return identity.ErrUnknownMember
		}
		owned := false
		for _, key := range node.Keys {
			if key.Driver == publisher.Driver && key.Instance == publisher.Instance {
				owned = true
				break
			}
		}
		if !owned {
			return identity.ErrNotOwner
		}
	}
	if len(staged.links) > 0 {
		if err := publisher.Validate(); err != nil {
			return fmt.Errorf("publisher: %w", err)
		}
	}
	for _, claim := range staged.links {
		if err := claim.Validate(); err != nil {
			return err
		}
		if _, err := v1.CanonicalJSON(claim.Key); err != nil {
			return err
		}
	}
	return nil
}

func admitReady(declared map[string]driver.Source, sample driver.Sample, member *heldSnapshot) error {
	if err := sample.From.Validate(); err != nil {
		return fmt.Errorf("from: %w", err)
	}
	if err := sample.Candidate.Validate(); err != nil {
		return fmt.Errorf("candidate: %w", err)
	}
	if err := member.rest.AssetID.Validate(); err != nil {
		return fmt.Errorf("member: %w", err)
	}
	source, ok := declared[sourceKeyOf(sample.From)]
	if !ok {
		return sources.ErrUndeclared
	}
	key := canonicalFactKey(sample.Candidate.Key)
	if key != canonicalFactKey(source.For.Key) {
		return errors.New("the candidate is not a fact of the source's element")
	}
	if !member.Carries(key, sample.Candidate.CandidateID, sample.Candidate.Revision) {
		return errors.New("the member does not carry the exact candidate and revision")
	}
	return nil
}

func canonicalFactKey(key v1.FactKey) string {
	raw, err := v1.CanonicalJSON(key)
	if err != nil {
		raw, _ = json.Marshal(key)
	}
	return string(raw)
}

func (s *Service) admitLocked(session *Session, staged stagedCommit, before v1.Snapshot, admission *sampleAdmission) error {
	after := admission.member.snapshot()
	publisher := identity.Publisher{Driver: session.spec.Driver, Instance: session.spec.Instance}
	for _, source := range staged.sources {
		// The caller keeps the declaration it staged.
		source, err := cloneValue(source)
		if err != nil {
			return err
		}
		if err := s.table.Declare(source); err != nil {
			return err
		}
		if err := s.ledger.RecordSource(source); err != nil {
			return err
		}
		key := sourceKeyOf(source)
		s.declared[key] = source
		session.declareSource(key, source)
		s.ownDeclaration(staged.batch, source)
	}
	for _, ref := range staged.drop {
		s.table.Withdraw(ref)
		delete(s.declared, string(sources.KeyOf(ref)))
		delete(s.basis, string(sources.KeyOf(ref)))
	}
	s.withdrawMissingFacts(staged.batch, before, after, admission.candidates)
	for _, sample := range staged.samples {
		candidate := admission.candidate(sample)
		if candidate == nil {
			continue
		}
		// The caller keeps the sample it staged.
		from, err := cloneValue(sample.From)
		if err != nil {
			return err
		}
		if err := s.table.AdmitMember(driver.Sample{From: from, Candidate: *candidate}, admission.member); err != nil {
			return err
		}
		s.rememberOwner(from, admission.member, *candidate)
	}
	if err := admission.each(session.sources, func(source driver.Source, candidate v1.FactCandidate) error {
		if err := s.table.AdmitMember(driver.Sample{From: source, Candidate: candidate}, admission.member); err != nil {
			return err
		}
		s.rememberOwner(source, admission.member, candidate)
		return nil
	}); err != nil {
		return err
	}
	for _, claim := range staged.serials {
		if err := s.ledger.AdmitManufacturerSerial(publisher, claim); err != nil {
			return err
		}
	}
	for _, claim := range staged.links {
		if err := s.ledger.ClaimLink(publisher, claim); err != nil {
			return err
		}
	}
	for _, route := range staged.routes {
		s.routes = append(s.routes, routeRec{
			Route: route, Asset: staged.batch.AssetID, Source: staged.batch.SourceID,
			Epoch: staged.batch.SourceEpochID, Generation: staged.batch.DriverGeneration, Live: true,
		})
	}
	for _, fence := range staged.batch.GenerationFences {
		s.stopGeneration(fence.SourceID, fence.SourceEpochID, fence.DriverGeneration)
	}
	return nil
}

func (s *Service) withdrawMissingFacts(batch v1.PublicationBatch, before, after v1.Snapshot, candidates map[factLineageKey]*v1.FactCandidate) {
	explicit := map[v1.CandidateID]bool{}
	for _, id := range batch.FactWithdrawals {
		explicit[id] = true
	}
	was := candidatesOf(before)
	sameFacts := reflect.DeepEqual(before.Facts, after.Facts) && reflect.DeepEqual(before.Retained, after.Retained)
	for key, owner := range s.owners {
		if owner.Asset != batch.AssetID {
			continue
		}
		named := factLineageKey{candidate: owner.ID, revision: owner.Revision}
		removed := was[named] != nil && candidates[named] == nil
		switch {
		case explicit[owner.ID] && removed:
			if s.table.WithdrawFact(owner.Ref, owner.Asset, owner.ID, owner.Revision, sources.ExplicitWithdrawal) {
				delete(s.basis, key)
				delete(s.owners, key)
			}
		case !explicit[owner.ID] && !sameFacts && owner.Inferred && removed:
			if s.table.WithdrawFact(owner.Ref, owner.Asset, owner.ID, owner.Revision, sources.DependencyClosure) {
				delete(s.basis, key)
				delete(s.owners, key)
			}
		}
	}
}

func (s *Service) rememberOwner(source driver.Source, member *heldSnapshot, candidate v1.FactCandidate) {
	key := sourceKeyOf(source)
	ref := driver.SourceRef{For: source.For, Producer: source.Producer, PathKey: source.PathKey}
	s.basis[key] = member
	s.assetOf[key] = member.rest.AssetID
	s.stopped[key] = false
	s.declared[key] = source
	s.owners[key] = factOwner{
		Ref: ref, Asset: member.rest.AssetID, ID: candidate.CandidateID, Revision: candidate.Revision,
		Inferred: candidate.Quality.Assertion == v1.AssertionInferred,
	}
}

func sameFactKey(a, b v1.FactKey) bool {
	left, lerr := v1.CanonicalJSON(a)
	right, rerr := v1.CanonicalJSON(b)
	return lerr == nil && rerr == nil && string(left) == string(right)
}

// Pin records the cut a later formula publication of this session reads.
func (s *Session) Pin(ref graph.CutRef) {
	s.mu.Lock()
	s.pin = &ref
	s.mu.Unlock()
}
