package runtime

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/infrastructure"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func hostSurface() v1.EvidenceRef {
	sum := sha256.Sum256([]byte("surface:host-program"))
	return v1.EvidenceRef{
		Owner: "semreg.host", Kind: "semantic.caller.host", Digest: v1.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: operation.ContractOperationV1, Access: v1.EvidenceAccessPublic, Redaction: v1.RedactionNone,
	}
}

func hostValidators() []v1.PackValidator {
	return []v1.PackValidator{thermal.New(), pv.New(), storage.New(), evse.New(), infrastructure.New(), energymanagement.New(), equipment.New()}
}

func instanceDigest(id life.InstanceID) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:8])
}

// generationKey names one lifecycle generation of one instance.
type generationKey struct {
	id         life.InstanceID
	epoch      life.SourceEpoch
	generation life.DriverGeneration
}

// hostAttempt is one native start attempt inside a lifecycle generation.
type hostAttempt struct {
	number  uint64
	ref     tree.InstanceRef
	scoped  *call.Scoped
	session *Session
}

// hostPublication is the life.Publication of the ordinary host: it opens each
// generation's session and withdraws what a generation registered.
type hostPublication struct {
	rt       *Runtime
	mu       sync.Mutex
	attempts uint64
	open     map[generationKey][]*hostAttempt
}

var _ life.Publication = (*hostPublication)(nil)

// assetFor is the asset the instance publishes under: the configured one, or
// the one derived from the instance key.
func (rt *Runtime) assetFor(ref life.Ref) v1.AssetID {
	if asset := rt.byID[ref.ID()].Asset; asset != "" {
		return asset
	}
	return v1.AssetID("asset:instance:" + instanceDigest(ref.ID()))
}

// sharedAsset reports that more than one planned instance publishes under the
// asset.
func (rt *Runtime) sharedAsset(asset v1.AssetID) bool {
	publishers := 0
	for _, planned := range rt.plan.Instances {
		if rt.assetFor(planned.Ref) == asset {
			publishers++
		}
	}
	return publishers > 1
}

// hasCompetingPublisher reports whether another driver or a granted host
// source can advance the asset revision during a driver publication.
func (rt *Runtime) hasCompetingPublisher(asset v1.AssetID) bool {
	if rt.sharedAsset(asset) {
		return true
	}
	for _, homes := range rt.ownedGrants {
		if slices.Contains(homes, asset) {
			return true
		}
	}
	return false
}

// commitOvertaken commits tx. A batch names the asset revision it was stamped
// against, so when another source of the asset commits first the batch is
// stamped again from the new revision. A conflict with an unchanged revision, or
// with a change to a relation the batch withdraws, is returned.
func commitOvertaken(ctx context.Context, tx *transaction) error {
	for {
		err := tx.Commit(ctx)
		var semantic *v1.Error
		if !errors.As(err, &semantic) || semantic.ID != v1.RevisionConflict || !tx.restamp() {
			return err
		}
	}
}

// restamp reopens a transaction whose commit was refused and gives its batch the
// asset's current revision. It reports false when the revision did not move, and
// when a relation the batch withdraws changed since the revision it names.
func (t *transaction) restamp() bool {
	current, err := t.session.Prepare(nil)
	if err != nil {
		return false
	}
	// Read the staged batch without holding the session lock during the
	// continuity check, which takes the service lock.
	t.session.mu.Lock()
	staged := t.batch
	t.session.mu.Unlock()
	if staged == nil || staged.ExpectedSemanticRevision == current.ExpectedSemanticRevision {
		return false
	}
	if err := t.session.svc.relationsUnchanged(staged.AssetID, staged.ExpectedSemanticRevision, staged.RelationWithdrawals); err != nil {
		return false
	}
	t.session.mu.Lock()
	defer t.session.mu.Unlock()
	if t.session.open != nil || t.batch != staged {
		return false
	}
	batch := *staged
	batch.ExpectedSemanticRevision = current.ExpectedSemanticRevision
	if batch.BatchDigest, err = batch.ComputedDigest(); err != nil {
		return false
	}
	t.batch, t.closed, t.session.open = &batch, false, t
	return true
}

func (rt *Runtime) specFor(ref life.Ref, corr life.LifecycleCorrelation) SessionSpec {
	tag := instanceDigest(ref.ID())
	return SessionSpec{
		Driver: ref.Driver, Instance: ref.Instance,
		Asset: rt.assetFor(ref), Source: v1.SourceID("source:instance:" + tag),
		Epoch:      v1.SourceEpochID(corr.Epoch),
		Generation: v1.Uint64(strconv.FormatUint(uint64(corr.Generation), 10)),
		Validators: hostValidators(), Graph: true,
	}
}

func (p *hostPublication) OpenSession(ctx context.Context, corr life.LifecycleCorrelation) (driver.Session, error) {
	planned, ok := p.rt.byID[corr.InstanceID]
	if !ok {
		return nil, fmt.Errorf("runtime: no planned instance for %s", corr.InstanceID)
	}
	// A stop cancels the native attempt before withdrawing its publication.
	// Serialize admission with withdrawal's lookup so a cancelled start
	// cannot register a new session after that lookup.
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	spec := p.rt.openSpec(p.rt.specFor(planned.Ref, corr))
	svc := p.rt.svc
	svc.mu.Lock()
	delete(svc.fencedGen, fenceKey(spec.Source, spec.Epoch, spec.Generation))
	svc.mu.Unlock()
	session, err := svc.OpenSession(spec)
	if err != nil {
		return nil, err
	}
	p.attempts++
	attempt := &hostAttempt{number: p.attempts, session: session, ref: tree.InstanceRef{Driver: planned.Ref.Driver, Instance: planned.Ref.Instance}}
	native, err := p.rt.tree.Registry.Bind(driver.NamespaceID(planned.Ref.Driver), planned.Ref.Instance, attempt.number)
	if err != nil {
		return nil, err
	}
	scope := call.Scope{Instance: string(corr.InstanceID), Generation: attempt.number, Producer: native.Root()}
	attempt.scoped = p.rt.router.ScopeOf(scope)
	key := generationKey{id: corr.InstanceID, epoch: corr.Epoch, generation: corr.Generation}
	if p.open == nil {
		p.open = map[generationKey][]*hostAttempt{}
	}
	p.open[key] = append(p.open[key], attempt)
	return &hostSession{
		native: native, spec: spec, scoped: attempt.scoped, calendar: p.rt.calendar,
		identity: hostResourceIdentity{rt: p.rt, scope: driver.ResourceScope{
			Installation: p.rt.plan.Installation, Bridge: p.rt.plan.Bridge,
			Driver: planned.Ref.Driver, Instance: planned.Ref.Instance,
		}},
		input:        &hostInput{scoped: p.rt.tree.SemanticInput(driver.Filter{}), session: session},
		publisher:    &hostPublisher{session: session, rt: p.rt},
		prepare:      session.Prepare,
		observations: &hostObservations{primary: session, producer: native.Root(), rt: p.rt},
	}, nil
}

// Withdraw stops what the correlation's generation registered: its native
// registrations, its executor registrations and the sources it declared. It is
// idempotent and also settles a correlation of an earlier process.
func (p *hostPublication) Withdraw(ctx context.Context, corr life.LifecycleCorrelation) error {
	planned, ok := p.rt.byID[corr.InstanceID]
	if !ok {
		return fmt.Errorf("runtime: no planned instance for %s", corr.InstanceID)
	}
	key := generationKey{id: corr.InstanceID, epoch: corr.Epoch, generation: corr.Generation}
	p.mu.Lock()
	attempts := p.open[key]
	delete(p.open, key)
	p.mu.Unlock()
	for _, attempt := range attempts {
		attempt.session.Fence()
		attempt.scoped.Retire()
		p.rt.lifecycle.fence(tree.Fence{Instance: attempt.ref, Generation: attempt.number})
	}
	spec := p.rt.withdrawSpec(p.rt.specFor(planned.Ref, corr))
	if err := p.rt.retireMemberObservations(ctx, spec); err != nil {
		return err
	}
	if err := p.rt.withdrawCommitted(ctx, spec); err != nil {
		return err
	}
	root := tree.NodePath{Installation: p.rt.plan.Installation, Driver: planned.Ref.Driver, Instance: planned.Ref.Instance}.NodeID()
	p.rt.svc.withdrawGeneration(spec.Asset, spec.Source, spec.Epoch, spec.Generation, root, p.rt.sharedAsset(spec.Asset))
	return nil
}

// retryEpoch names the n-th source epoch of one lifecycle correlation. A
// withdrawal retires the epoch it publishes under, and a retired epoch accepts no
// publication, so a retry of the same correlation publishes under the next one.
func retryEpoch(base v1.SourceEpochID, n int) v1.SourceEpochID {
	if n == 0 {
		return base
	}
	return v1.SourceEpochID(fmt.Sprintf("%s.retry%d", base, n))
}

// epochStates lists the states of the epochs of the spec's source.
func (rt *Runtime) epochStates(spec SessionSpec) map[v1.SourceEpochID]v1.SourceState {
	rt.svc.mu.Lock()
	kernel := rt.svc.kernels[spec.Asset]
	rt.svc.mu.Unlock()
	states := map[v1.SourceEpochID]v1.SourceState{}
	if kernel == nil {
		return states
	}
	current, _, ok := kernel.Current()
	if !ok {
		return states
	}
	for _, source := range current.Sources {
		if source.SourceID == spec.Source {
			states[source.SourceEpochID] = source.State
		}
	}
	return states
}

// openSpec gives the spec the first epoch of its correlation that has not
// ended. A retry after a withdrawal opens a fresh epoch: the failed attempt's
// bindings, routes and executor stay withdrawn and fenced under the old one.
// An ended epoch keeps its name after it has left the snapshot, so no later
// session takes it.
func (rt *Runtime) openSpec(spec SessionSpec) SessionSpec {
	states := rt.epochStates(spec)
	base := spec.Epoch
	for n := 0; ; n++ {
		epoch := retryEpoch(base, n)
		if state, ok := states[epoch]; ok && state != v1.SourceCurrent || rt.svc.epochEnded(spec, epoch) {
			continue
		}
		spec.Epoch = epoch
		return spec
	}
}

// withdrawSpec gives the spec the latest epoch of its correlation that is
// current, so a withdrawal reaches what a retry published; with none current it
// keeps the correlation's own epoch. An earlier epoch of the correlation may
// have left the snapshot, so the latest is not found by counting up.
func (rt *Runtime) withdrawSpec(spec SessionSpec) SessionSpec {
	base, latest := spec.Epoch, -1
	for epoch, state := range rt.epochStates(spec) {
		if n, ok := retryNumber(base, epoch); ok && state == v1.SourceCurrent && n > latest {
			latest = n
		}
	}
	if latest >= 0 {
		spec.Epoch = retryEpoch(base, latest)
	}
	return spec
}

// retryNumber reports which epoch of the correlation retryEpoch named.
func retryNumber(base, epoch v1.SourceEpochID) (int, bool) {
	if epoch == base {
		return 0, true
	}
	suffix, found := strings.CutPrefix(string(epoch), string(base)+".retry")
	n, err := strconv.Atoi(suffix)
	return n, found && err == nil && n > 0 && retryEpoch(base, n) == epoch
}

// epochEnded reports that the service has ended a session of the epoch for the
// spec's source.
func (s *Service) epochEnded(spec SessionSpec, epoch v1.SourceEpochID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epochEndedLocked(spec.Asset, spec.Source, epoch)
}

// withdrawCommitted commits, through the managed publication path, the
// withdrawal of everything the spec's source currently publishes on the asset,
// so the generation leaves current reads and a reopened installation restores no
// value of it. What another source of a shared asset publishes stays. It commits
// nothing when nothing is current.
func (rt *Runtime) withdrawCommitted(ctx context.Context, spec SessionSpec) error {
	if err := rt.commitWithdrawal(ctx, spec, false); err != nil {
		return err
	}
	return rt.commitWithdrawal(ctx, spec, true)
}

// commitWithdrawal commits one withdrawal batch. The first withdraws the facts,
// services and capabilities of the source that are current; the second retires
// the source epoch while the generation still has a current binding, so its
// effective bindings leave with it. A batch that has nothing to withdraw commits
// nothing.
func (rt *Runtime) commitWithdrawal(ctx context.Context, spec SessionSpec, retireBindings bool) error {
	svc := rt.svc
	svc.mu.Lock()
	kernel := svc.kernels[spec.Asset]
	svc.mu.Unlock()
	if kernel == nil {
		return nil
	}
	current, _, ok := kernel.Current()
	if !ok {
		return nil
	}
	var services []v1.ServiceInstanceID
	var capabilities []v1.CapabilityInstanceID
	var facts []v1.CandidateID
	retire := false
	if retireBindings {
		for _, binding := range current.Bindings {
			if binding.SourceID == spec.Source && binding.SourceEpochID == spec.Epoch && binding.DriverGeneration == spec.Generation && binding.State == v1.BindingCurrent {
				retire = true
			}
		}
		if !retire {
			return nil
		}
	} else {
		bound := bindingSources(current)
		for _, service := range current.Services {
			if service.Availability != v1.AvailabilityWithdrawn && bound[service.BindingID] == spec.Source {
				services = append(services, service.InstanceID)
			}
		}
		for _, capability := range current.Capabilities {
			if capability.Availability != v1.AvailabilityWithdrawn && bound[capability.BindingID] == spec.Source {
				capabilities = append(capabilities, capability.InstanceID)
			}
		}
		publisher := life.Ref{Driver: spec.Driver, Instance: spec.Instance}.ID()
		facts = withdrawnFacts(current, spec.Source, svc.foreignCandidate(spec.Asset, spec.Source, publisher))
		sort.Slice(services, func(i, j int) bool { return services[i] < services[j] })
		sort.Slice(capabilities, func(i, j int) bool { return capabilities[i] < capabilities[j] })
		if len(facts) == 0 && len(services) == 0 && len(capabilities) == 0 {
			return nil
		}
	}
	svc.mu.Lock()
	delete(svc.fencedGen, fenceKey(spec.Source, spec.Epoch, spec.Generation))
	svc.mu.Unlock()
	session, err := svc.OpenSession(spec)
	if err != nil {
		return err
	}
	batch, err := session.Prepare(func(b *v1.PublicationBatch) {
		b.FactWithdrawals = append(b.FactWithdrawals, facts...)
		b.ServiceWithdrawals = append(b.ServiceWithdrawals, services...)
		b.CapabilityWithdrawals = append(b.CapabilityWithdrawals, capabilities...)
		b.SourceRetirements = append(b.SourceRetirements, session.priorEpochs()...)
		if retire {
			b.SourceRetirements = append(b.SourceRetirements, spec.Epoch)
		}
	})
	if err != nil {
		return err
	}
	tx, err := session.Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		return err
	}
	if rt.hasCompetingPublisher(spec.Asset) {
		return commitOvertaken(ctx, tx.(*transaction))
	}
	return tx.Commit(ctx)
}

// withdrawnFacts are the candidates a withdrawal of the source takes from the
// snapshot, while the host runs and when a restore withdraws an instance that
// left the asset.
func withdrawnFacts(snapshot v1.Snapshot, source v1.SourceID, foreignCandidate func(v1.CandidateID, bool, bool) bool) []v1.CandidateID {
	return candidateIDsAscending(sourceFacts(snapshot, source, foreignCandidate))
}

// bindingSources names the source of every binding of the snapshot.
func bindingSources(snapshot v1.Snapshot) map[v1.NativeBindingID]v1.SourceID {
	out := make(map[v1.NativeBindingID]v1.SourceID, len(snapshot.Bindings))
	for _, binding := range snapshot.Bindings {
		out[binding.BindingID] = binding.SourceID
	}
	return out
}

// foreignCandidate attributes an unbound candidate using the host grant
// ledger or the existing driver epoch stamp and declared-candidate issuer.
func (s *Service) foreignCandidate(asset v1.AssetID, source v1.SourceID, publisher life.InstanceID) func(v1.CandidateID, bool, bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	others := map[v1.CandidateID]bool{}
	for candidate, issuer := range s.declaredIssuers[asset] {
		if issuer != publisher {
			others[candidate] = true
		}
	}
	owners := maps.Clone(s.ownedRecords[asset])
	return func(candidate v1.CandidateID, ownStamp, otherStamp bool) bool {
		if owner := owners["candidate:"+string(candidate)]; owner != "" {
			return owner != source
		}
		return otherStamp || !ownStamp && others[candidate]
	}
}

// sourceFacts keeps the candidates the source published. An observed candidate
// belongs to the source of its binding. A candidate without a binding belongs to
// another source when its identifier carries the stamp of that source's epoch. An
// epoch the source holds itself names no other source: its observation sources
// publish under it too. A candidate whose stamp names no epoch of the snapshot
// outlived its epoch, and belongs to the instance that published it.
func sourceFacts(snapshot v1.Snapshot, source v1.SourceID, foreignCandidate func(v1.CandidateID, bool, bool) bool) []v1.FactEnvelope {
	bound := bindingSources(snapshot)
	own := map[v1.SourceEpochID]bool{}
	for _, descriptor := range snapshot.Sources {
		if descriptor.SourceID == source {
			own[descriptor.SourceEpochID] = true
		}
	}
	var others, owned []string
	for _, descriptor := range snapshot.Sources {
		stamp := scopedID(SessionSpec{Epoch: descriptor.SourceEpochID}, "")
		if own[descriptor.SourceEpochID] {
			owned = append(owned, stamp)
		} else {
			others = append(others, stamp)
		}
	}
	out := make([]v1.FactEnvelope, 0, len(snapshot.Facts))
	for _, envelope := range snapshot.Facts {
		var kept []v1.FactCandidate
		for _, candidate := range envelope.Candidates {
			if candidate.BindingID != nil {
				if bound[*candidate.BindingID] != source {
					continue
				}
			} else {
				stamped := func(stamp string) bool { return strings.HasSuffix(string(candidate.CandidateID), stamp) }
				if foreignCandidate(candidate.CandidateID, slices.ContainsFunc(owned, stamped), slices.ContainsFunc(others, stamped)) {
					continue
				}
			}
			kept = append(kept, candidate)
		}
		envelope.Candidates = kept
		out = append(out, envelope)
	}
	return out
}

// candidateIDsAscending lists every candidate of the envelopes in the ascending
// identifier order a withdrawal batch requires; the envelopes themselves are
// ordered by fact key, which is a different order.
func candidateIDsAscending(envelopes []v1.FactEnvelope) []v1.CandidateID {
	var ids []v1.CandidateID
	for _, envelope := range envelopes {
		for _, candidate := range envelope.Candidates {
			ids = append(ids, candidate.CandidateID)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// withdrawGeneration marks the generation fenced, its routes not live and every
// source declared for the asset stopped, so SS06 resolves no value from it. On a
// shared asset the other instances' declarations stay, and only the declarations
// of the generation's sessions and of the instance's own producers stop. A
// declaration that never held a sample, and one a recovery replay restored
// through a session that is no longer registered, belongs to the asset by its
// producer: a node at or below the instance's root.
func (s *Service) withdrawGeneration(asset v1.AssetID, source v1.SourceID, epoch v1.SourceEpochID, generation v1.Uint64, root v1.ResourceID, shared bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopGeneration(source, epoch, generation)
	for key, owner := range s.assetOf {
		if shared || owner != asset {
			continue
		}
		declared, ok := s.declared[key]
		if !ok {
			continue
		}
		s.table.GenerationStopped(driver.SourceRef{For: declared.For, Producer: declared.Producer, PathKey: declared.PathKey})
		s.stopped[key] = true
	}
	for key, declared := range s.declared {
		if declared.Producer.ID != root && !strings.HasPrefix(string(declared.Producer.ID), string(root)+"/") {
			continue
		}
		s.table.GenerationStopped(driver.SourceRef{For: declared.For, Producer: declared.Producer, PathKey: declared.PathKey})
		s.stopped[key] = true
	}
}

// hostSession is the driver.Session of one native start attempt.
type hostSession struct {
	observations *hostObservations
	native       driver.NativeRegistry
	input        driver.SemanticInput
	scoped       *call.Scoped
	calendar     driver.Calendar
	publisher    driver.Publisher
	identity     driver.ResourceIdentity
	spec         SessionSpec
	prepare      func(func(*v1.PublicationBatch)) (v1.PublicationBatch, error)
}

var _ driver.ResourceIdentitySession = (*hostSession)(nil)
var _ driver.ObservationSession = (*hostSession)(nil)

func (s *hostSession) Native() driver.NativeRegistry       { return s.native }
func (s *hostSession) SemanticInput() driver.SemanticInput { return s.input }
func (s *hostSession) ScopedOperations() driver.ScopedOperations {
	return hostScopedOps{inner: s.scoped}
}
func (s *hostSession) Calendar() driver.Calendar                 { return s.calendar }
func (s *hostSession) Publisher() driver.Publisher               { return s.publisher }
func (s *hostSession) ResourceIdentity() driver.ResourceIdentity { return s.identity }

func (s *hostSession) Prepare(mutate func(*v1.PublicationBatch)) (v1.PublicationBatch, error) {
	return s.prepare(mutate)
}

func (s *hostSession) RegisterExecutor(route driver.SettingRoute, exec driver.Executor) (func(), error) {
	return s.scoped.RegisterExecutor(stampRoute(s.spec, route), exec)
}

// scopedID makes a driver-chosen object identifier belong to one source epoch,
// so an epoch that replaces a retired one never re-owns an identifier the
// retired epoch's objects hold.
func scopedID(spec SessionSpec, id string) string {
	sum := sha256.Sum256([]byte(spec.Epoch))
	return id + "@" + hex.EncodeToString(sum[:4])
}

func stampRoute(spec SessionSpec, route driver.SettingRoute) driver.SettingRoute {
	route.Route.CapabilityInstance = v1.CapabilityInstanceID(scopedID(spec, string(route.Route.CapabilityInstance)))
	route.Route.ServiceInstance = v1.ServiceInstanceID(scopedID(spec, string(route.Route.ServiceInstance)))
	route.Route.BindingID = v1.NativeBindingID(scopedID(spec, string(route.Route.BindingID)))
	route.Route.SourceID = spec.Source
	route.Route.SourceEpochID = spec.Epoch
	route.Route.DriverGeneration = spec.Generation
	return route
}

// hostPublisher stamps everything a driver stages with the session's ownership.
type hostPublisher struct {
	session *Session
	rt      *Runtime
}

func (p *hostPublisher) Begin(ctx context.Context) (driver.PublicationTransaction, error) {
	tx, err := p.session.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &hostTransaction{PublicationTransaction: tx, session: p.session, rt: p.rt}, nil
}

// LateRefusal names a batch of an epoch that has left the snapshot.
func (p *hostPublisher) LateRefusal() error { return p.session.svc.removedEpoch(p.session) }

type hostTransaction struct {
	driver.PublicationTransaction
	session  *Session
	rt       *Runtime
	mu       sync.Mutex
	facts    []v1.FactCandidate
	declared []driver.Source
	// driverSampled holds the samples the driver staged itself, so the commit
	// does not stage a second sample for the same fact of the same source.
	driverSampled []driver.Sample
	samplesStaged bool
}

// RetireOwnedDeclaredCandidate forwards a committed ID without epoch stamping.
func (t *hostTransaction) RetireOwnedDeclaredCandidate(key v1.FactKey, id v1.CandidateID) error {
	return t.PublicationTransaction.(*transaction).RetireOwnedDeclaredCandidate(key, id)
}

// StageSample records the driver's own sample. The host stamps a batch and
// rewrites the candidate ids of its facts, so the sample is handed to the
// transaction at commit, carrying the stamped candidate of the fact it names.
func (t *hostTransaction) StageSample(sample driver.Sample) error {
	if err := sample.From.Validate(); err != nil {
		return err
	}
	t.mu.Lock()
	t.driverSampled = append(t.driverSampled, sample)
	t.mu.Unlock()
	return nil
}

// DeclareSource stages the declaration and remembers it, so the commit admits
// the transaction's accepted candidates of that element to the source.
func (t *hostTransaction) DeclareSource(source driver.Source) error {
	if err := t.PublicationTransaction.DeclareSource(source); err != nil {
		return err
	}
	t.mu.Lock()
	t.declared = append(t.declared, source)
	t.mu.Unlock()
	return nil
}

// stageSamples hands the driver's own samples to the transaction at commit,
// each carrying the stamped candidate of the fact it names. A candidate carries
// no statement of which declared path supplied it, so the host admits a candidate
// to a path only through the sample the driver staged for that path.
func (t *hostTransaction) stageSamples() error {
	t.mu.Lock()
	done := t.samplesStaged
	t.samplesStaged = true
	t.mu.Unlock()
	if done {
		return nil
	}
	t.mu.Lock()
	facts := make(map[string]v1.FactCandidate, len(t.facts))
	for _, fact := range t.facts {
		if key, err := v1.CanonicalJSON(fact.Key); err == nil {
			if _, taken := facts[string(key)]; !taken {
				facts[string(key)] = fact
			}
		}
	}
	driverSampled := append([]driver.Sample(nil), t.driverSampled...)
	t.mu.Unlock()
	for _, sample := range driverSampled {
		if sample.Candidate.Origin.Kind == v1.OriginDeclared {
			// A declared sample names its own lineage-bearing candidate, even
			// when another candidate shares its fact key.
			sample.Candidate.CandidateID = v1.CandidateID(scopedID(t.session.spec, string(sample.Candidate.CandidateID)))
		} else if key, err := v1.CanonicalJSON(sample.Candidate.Key); err == nil {
			if fact, ok := facts[string(key)]; ok {
				sample.Candidate = fact
			}
		}
		if err := t.PublicationTransaction.StageSample(sample); err != nil {
			return err
		}
	}
	return nil
}

func (t *hostTransaction) Stage(batch v1.PublicationBatch) error {
	stamped, err := t.stamp(batch)
	if err != nil {
		return err
	}
	if err := t.PublicationTransaction.Stage(stamped); err != nil {
		return err
	}
	t.mu.Lock()
	t.facts = append(t.facts, stamped.FactUpserts...)
	t.mu.Unlock()
	return nil
}

// Commit publishes the transaction and then persists the identity checkpoint,
// so the statements and dispositions the commit made resolvable survive a
// process loss without a clean shutdown. The publication is already committed
// when the checkpoint is written, so a checkpoint failure does not turn the
// result into a failed publication. The failure stays reported by
// Runtime.CheckpointErr, and the next checkpoint write, at the following commit,
// at WaitInitial or at Close, exports the whole identity state again and reports
// its own failure.
func (t *hostTransaction) Commit(ctx context.Context) error {
	if err := t.stageSamples(); err != nil {
		return err
	}
	commit := t.PublicationTransaction.Commit
	if t.rt.hasCompetingPublisher(t.session.spec.Asset) {
		commit = func(ctx context.Context) error {
			return commitOvertaken(ctx, t.PublicationTransaction.(*transaction))
		}
	}
	if err := commit(ctx); err != nil {
		return err
	}
	_ = t.rt.resolveAndSaveCheckpoint()
	return nil
}

func (t *hostTransaction) DeclareSettingRoute(route driver.SettingRoute) error {
	return t.PublicationTransaction.DeclareSettingRoute(stampRoute(t.session.spec, route))
}

// stamp gives a driver's batch the transaction's asset, source, epoch,
// generation, sequence and expected revision, in the batch and in each record
// that carries them, and recomputes the digest. It refuses a relation withdrawal
// prepared before the relation it would now withdraw.
func (t *hostTransaction) stamp(b v1.PublicationBatch) (v1.PublicationBatch, error) {
	spec := t.session.spec
	base, err := t.session.Prepare(nil)
	if err != nil {
		return v1.PublicationBatch{}, err
	}
	// A batch without a revision can still target the current operator
	// relation on an asset with no competing publisher.
	prepared := b.ExpectedSemanticRevision
	if prepared == "" && len(b.RelationWithdrawals) != 0 && !t.rt.hasCompetingPublisher(spec.Asset) {
		prepared = base.ExpectedSemanticRevision
	}
	b.RelationWithdrawals = cloneOf(b.RelationWithdrawals)
	if err := t.session.svc.relationsUnchanged(spec.Asset, prepared, b.RelationWithdrawals); err != nil {
		return v1.PublicationBatch{}, err
	}
	if b.Contract == "" {
		b.Contract = base.Contract
	}
	b.BatchID, b.AssetID, b.SourceID = base.BatchID, spec.Asset, spec.Source
	b.SourceEpochID, b.DriverGeneration = spec.Epoch, spec.Generation
	b.Sequence, b.ExpectedSemanticRevision = base.Sequence, base.ExpectedSemanticRevision
	if b.ObservedAt == (v1.TimePoint{}) {
		b.ObservedAt = base.ObservedAt
	}
	// The batch is the driver's: every slice the stamping rewrites is copied
	// first, so a retry of the same batch stamps from what the driver declared.
	b.FactWithdrawals = cloneOf(b.FactWithdrawals)
	b.ServiceWithdrawals = cloneOf(b.ServiceWithdrawals)
	b.CapabilityWithdrawals = cloneOf(b.CapabilityWithdrawals)
	b.SourceUpserts = cloneOf(b.SourceUpserts)
	b.BindingUpserts = cloneOf(b.BindingUpserts)
	b.IdentityLinkUpserts = cloneOf(b.IdentityLinkUpserts)
	b.ServiceUpserts = cloneOf(b.ServiceUpserts)
	b.CapabilityUpserts = cloneOf(b.CapabilityUpserts)
	b.ResourceUpserts = cloneOf(b.ResourceUpserts)
	b.RelationUpserts = cloneOf(b.RelationUpserts)
	b.AbsenceUpserts = cloneOf(b.AbsenceUpserts)
	b.FactUpserts = cloneOf(b.FactUpserts)
	if b.SourceUpserts == nil {
		b.SourceUpserts = []v1.SourceDescriptor{}
	}
	if b.SourceRetirements == nil {
		b.SourceRetirements = []v1.SourceEpochID{}
	}
	b.SourceRetirements = append(cloneOf(b.SourceRetirements), t.session.priorEpochs()...)
	if b.BindingUpserts == nil {
		b.BindingUpserts = []v1.NativeBinding{}
	}
	if b.IdentityLinkUpserts == nil {
		b.IdentityLinkUpserts = []v1.IdentityLink{}
	}
	if b.FactUpserts == nil {
		b.FactUpserts = []v1.FactCandidate{}
	}
	if b.FactWithdrawals == nil {
		b.FactWithdrawals = []v1.CandidateID{}
	}
	if b.ServiceUpserts == nil {
		b.ServiceUpserts = []v1.ServiceInstance{}
	}
	if b.ServiceWithdrawals == nil {
		b.ServiceWithdrawals = []v1.ServiceInstanceID{}
	}
	if b.CapabilityUpserts == nil {
		b.CapabilityUpserts = []v1.CapabilityInstance{}
	}
	if b.CapabilityWithdrawals == nil {
		b.CapabilityWithdrawals = []v1.CapabilityInstanceID{}
	}
	if b.GenerationFences == nil {
		b.GenerationFences = []v1.GenerationFence{}
	}
	binding := func(id v1.NativeBindingID) v1.NativeBindingID { return v1.NativeBindingID(scopedID(spec, string(id))) }
	for i := range b.FactWithdrawals {
		b.FactWithdrawals[i] = v1.CandidateID(scopedID(spec, string(b.FactWithdrawals[i])))
	}
	for i := range b.ServiceWithdrawals {
		b.ServiceWithdrawals[i] = v1.ServiceInstanceID(scopedID(spec, string(b.ServiceWithdrawals[i])))
	}
	for i := range b.CapabilityWithdrawals {
		b.CapabilityWithdrawals[i] = v1.CapabilityInstanceID(scopedID(spec, string(b.CapabilityWithdrawals[i])))
	}
	for i := range b.SourceUpserts {
		b.SourceUpserts[i].SourceID, b.SourceUpserts[i].SourceEpochID = spec.Source, spec.Epoch
	}
	for i := range b.BindingUpserts {
		n := &b.BindingUpserts[i]
		n.AssetID, n.SourceID, n.SourceEpochID, n.DriverGeneration = spec.Asset, spec.Source, spec.Epoch, spec.Generation
		n.BindingID = binding(n.BindingID)
	}
	for i := range b.IdentityLinkUpserts {
		b.IdentityLinkUpserts[i].AssetID = spec.Asset
		b.IdentityLinkUpserts[i].BindingID = binding(b.IdentityLinkUpserts[i].BindingID)
	}
	for i := range b.ServiceUpserts {
		n := &b.ServiceUpserts[i]
		n.AssetID, n.SourceEpochID, n.DriverGeneration = spec.Asset, spec.Epoch, spec.Generation
		n.InstanceID = v1.ServiceInstanceID(scopedID(spec, string(n.InstanceID)))
		n.BindingID = binding(n.BindingID)
	}
	for i := range b.CapabilityUpserts {
		n := &b.CapabilityUpserts[i]
		n.AssetID, n.SourceEpochID, n.DriverGeneration = spec.Asset, spec.Epoch, spec.Generation
		n.InstanceID = v1.CapabilityInstanceID(scopedID(spec, string(n.InstanceID)))
		n.ServiceInstance = v1.ServiceInstanceID(scopedID(spec, string(n.ServiceInstance)))
		n.BindingID = binding(n.BindingID)
	}
	for i := range b.RelationUpserts {
		stampOrigin(spec, &b.RelationUpserts[i].Origin)
	}
	for i := range b.AbsenceUpserts {
		stampOrigin(spec, &b.AbsenceUpserts[i].Origin)
	}
	for i := range b.ResourceUpserts {
		stampOrigin(spec, &b.ResourceUpserts[i].Origin)
	}
	mono, err := t.session.svc.liveMono()
	if err != nil {
		return v1.PublicationBatch{}, err
	}
	localPaths := make(map[v1.SourcePathRef]bool)
	localCandidates := make(map[v1.CandidateID]bool)
	for _, fact := range b.FactUpserts {
		localCandidates[fact.CandidateID] = true
		if fact.BindingID != nil && fact.Origin.SourceID != nil && fact.SourceEpochID != nil && fact.DriverGeneration != nil {
			localPaths[v1.SourcePathRef{BindingID: *fact.BindingID, SourceID: *fact.Origin.SourceID, SourceEpochID: *fact.SourceEpochID, DriverGeneration: *fact.DriverGeneration}] = true
		}
	}
	for i := range b.FactUpserts {
		f := &b.FactUpserts[i]
		if f.Times.ReceiptMonotonic == (v1.MonotonicPoint{}) {
			f.Times.ReceiptMonotonic = mono
		}
		if f.Times.EvaluateMonotonic == (v1.MonotonicPoint{}) {
			f.Times.EvaluateMonotonic = mono
		}
		f.CandidateID = v1.CandidateID(scopedID(spec, string(f.CandidateID)))
		if f.Derivation != nil {
			derivation := *f.Derivation
			stampDerivation(spec, &derivation, localCandidates, localPaths)
			f.Derivation = &derivation
		}
		if f.BindingID != nil {
			id := binding(*f.BindingID)
			f.BindingID = &id
		}
		if f.Origin.BindingID != nil {
			id := binding(*f.Origin.BindingID)
			f.Origin.BindingID = &id
		}
		epoch, generation, source := spec.Epoch, spec.Generation, spec.Source
		if f.SourceEpochID != nil {
			f.SourceEpochID = &epoch
		}
		if f.DriverGeneration != nil {
			f.DriverGeneration = &generation
		}
		if f.Origin.SourceID != nil {
			f.Origin.SourceID = &source
		}
		if f.Origin.SourceEpochID != nil {
			e := spec.Epoch
			f.Origin.SourceEpochID = &e
		}
	}
	// The suffix changes how identifiers compare (an identifier that is a prefix
	// of another no longer sorts first), so the collections the contract orders by
	// identifier are put back in canonical order before sealing.
	sort.SliceStable(b.BindingUpserts, func(i, j int) bool { return b.BindingUpserts[i].BindingID < b.BindingUpserts[j].BindingID })
	sort.SliceStable(b.IdentityLinkUpserts, func(i, j int) bool { return b.IdentityLinkUpserts[i].BindingID < b.IdentityLinkUpserts[j].BindingID })
	sort.SliceStable(b.FactUpserts, func(i, j int) bool { return b.FactUpserts[i].CandidateID < b.FactUpserts[j].CandidateID })
	sort.SliceStable(b.FactWithdrawals, func(i, j int) bool { return b.FactWithdrawals[i] < b.FactWithdrawals[j] })
	sort.SliceStable(b.ServiceUpserts, func(i, j int) bool { return b.ServiceUpserts[i].InstanceID < b.ServiceUpserts[j].InstanceID })
	sort.SliceStable(b.ServiceWithdrawals, func(i, j int) bool { return b.ServiceWithdrawals[i] < b.ServiceWithdrawals[j] })
	sort.SliceStable(b.CapabilityUpserts, func(i, j int) bool { return b.CapabilityUpserts[i].InstanceID < b.CapabilityUpserts[j].InstanceID })
	sort.SliceStable(b.CapabilityWithdrawals, func(i, j int) bool { return b.CapabilityWithdrawals[i] < b.CapabilityWithdrawals[j] })
	digest, err := b.ComputedDigest()
	if err != nil {
		return v1.PublicationBatch{}, err
	}
	b.BatchDigest = digest
	return b, nil
}

// stampOrigin gives a native relation or absence origin the stamped binding,
// source and epoch of the session, so it resolves to the batch's own binding;
// the record's key, basis and evidence stay as declared.
func stampOrigin(spec SessionSpec, o *v1.OriginRef) {
	if o.BindingID != nil {
		id := v1.NativeBindingID(scopedID(spec, string(*o.BindingID)))
		o.BindingID = &id
	}
	if o.SourceID != nil {
		source := spec.Source
		o.SourceID = &source
	}
	if o.SourceEpochID != nil {
		epoch := spec.Epoch
		o.SourceEpochID = &epoch
	}
}

// stampDerivation maps driver-local references declared by this batch. A
// reference from a retained cut is already in the runtime's coordinates and
// must be handed to publication validation without changing its provenance.
func stampDerivation(spec SessionSpec, d *v1.Derivation, localCandidates map[v1.CandidateID]bool, localPaths map[v1.SourcePathRef]bool) {
	d.Inputs = cloneOf(d.Inputs)
	for i := range d.Inputs {
		input := &d.Inputs[i]
		input.SourcePaths = cloneOf(input.SourcePaths)
		if !localCandidates[input.CandidateID] {
			continue
		}
		stamped := false
		for j, path := range input.SourcePaths {
			if !localPaths[path] {
				continue
			}
			input.SourcePaths[j] = v1.SourcePathRef{
				BindingID: v1.NativeBindingID(scopedID(spec, string(path.BindingID))),
				SourceID:  spec.Source, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			}
			stamped = true
		}
		if stamped {
			input.CandidateID = v1.CandidateID(scopedID(spec, string(input.CandidateID)))
			slices.SortStableFunc(input.SourcePaths, func(a, b v1.SourcePathRef) int {
				return cmp.Or(cmp.Compare(a.SourceID, b.SourceID), cmp.Compare(a.SourceEpochID, b.SourceEpochID),
					cmp.Compare(len(a.DriverGeneration), len(b.DriverGeneration)), cmp.Compare(a.DriverGeneration, b.DriverGeneration), cmp.Compare(a.BindingID, b.BindingID))
			})
		}
	}
	sort.SliceStable(d.Inputs, func(a, b int) bool { return d.Inputs[a].CandidateID < d.Inputs[b].CandidateID })
}

// priorEpochs lists the current epochs of this session's source that an earlier
// lifecycle generation published: a new epoch retires them in its first batch.
func (s *Session) priorEpochs() []v1.SourceEpochID {
	current, ok := s.svc.committed(s.spec.Asset)
	if !ok {
		return nil
	}
	var out []v1.SourceEpochID
	for _, source := range current.Sources {
		if source.SourceID == s.spec.Source && source.SourceEpochID != s.spec.Epoch && source.State == v1.SourceCurrent {
			out = append(out, source.SourceEpochID)
		}
	}
	return out
}

// cloneOf copies a slice, keeping a nil slice nil.
func cloneOf[T any](s []T) []T {
	if s == nil {
		return nil
	}
	return append(make([]T, 0, len(s)), s...)
}

// hostScopedOps carries the session's calling surface into both invoke paths.
// A surface the caller's context already names stays; nothing else is added.
type hostScopedOps struct{ inner *call.Scoped }

func withSessionSurface(ctx context.Context) context.Context {
	caller, _ := call.CallerFrom(ctx)
	if caller.Surface.Digest == "" {
		caller.Surface = hostSurface()
	}
	return call.WithCaller(ctx, caller)
}

func (o hostScopedOps) Invoke(ctx context.Context, request driver.OperationRequest) (driver.OperationResult, error) {
	return o.inner.Invoke(withSessionSurface(ctx), request)
}

func (o hostScopedOps) InvokeCallBound(ctx context.Context, request driver.OperationRequest) (driver.OperationResult, error) {
	return o.inner.InvokeCallBound(withSessionSurface(ctx), request)
}
