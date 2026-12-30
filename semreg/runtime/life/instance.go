package life

import (
	"context"
	"errors"
	"fmt"
	"sync"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// Publication is the lifecycle-to-publication handoff of one runtime. The
// publication layer implements it: it hands each generation its session and
// withdraws everything published under a correlation. The lifecycle package
// constructs no publication of its own.
type Publication interface {
	// OpenSession returns the session of one generation. Everything the instance
	// stages through it carries the correlation's instance, epoch and
	// generation.
	OpenSession(ctx context.Context, corr LifecycleCorrelation) (driver.Session, error)
	// Withdraw withdraws what was registered in the correlation's generation:
	// effective bindings, extensions, native handles and operations. It is
	// idempotent and also settles a correlation of an earlier process, for which
	// no instance exists.
	Withdraw(ctx context.Context, corr LifecycleCorrelation) error
}

// withdrawPendingError is a start refused while the withdrawal of an earlier
// failed start is still outstanding. It is a retryable failure: the manager's
// retry series owns the next attempt, which settles the withdrawal first.
type withdrawPendingError struct{ err error }

func (e *withdrawPendingError) Error() string {
	return "life: the withdrawal of the failed start is still pending: " + e.err.Error()
}
func (e *withdrawPendingError) Unwrap() error   { return e.err }
func (e *withdrawPendingError) Retryable() bool { return true }

// tracker follows the publication transactions of one native generation. A
// generation is held out of RUNNING while a transaction it began is staged and
// not yet committed or aborted, so initial publications are staged before
// readiness is announced.
type tracker struct {
	mu     sync.Mutex
	open   int
	fenced bool
	idle   chan struct{}
	// refusal refuses the work of this generation once it is fenced. It is a
	// direct *v1.Error, returned unwrapped, because v1.ErrorIdentifier reads no
	// wrapped one: a driver that stops thereby knows that the host withdraws its
	// generation. A driver can write to it, so no two generations share one, and
	// refuse replaces one that was changed.
	refusal *v1.Error
}

func newTracker() *tracker {
	return &tracker{idle: make(chan struct{}), refusal: newRefusal()}
}

func newRefusal() *v1.Error {
	return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "the generation is fenced"}
}

// refuse returns the refusal of a fenced generation. It stays one value for
// errors.Is until the driver writes to it; then a new one takes its place, and
// the driver keeps the one it changed. The caller holds mu.
func (t *tracker) refuse() error {
	if intact := newRefusal(); *t.refusal != *intact {
		t.refusal = intact
	}
	return t.refusal
}

func (t *tracker) begin() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fenced {
		return t.refuse()
	}
	if t.open == 0 {
		t.idle = make(chan struct{})
	}
	t.open++
	return nil
}

// refused returns the refusal once the generation is fenced, and nil before.
func (t *tracker) refused() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.fenced {
		return t.refuse()
	}
	return nil
}

func (t *tracker) end() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.open--
	if t.open == 0 {
		close(t.idle)
	}
}

func (t *tracker) fence() {
	t.mu.Lock()
	t.fenced = true
	t.mu.Unlock()
}

// waitIdle returns once no transaction of the generation is staged.
func (t *tracker) waitIdle(ctx context.Context, signal <-chan struct{}) error {
	held := false
	for {
		t.mu.Lock()
		open, idle := t.open, t.idle
		t.mu.Unlock()
		if open == 0 {
			// A loss that raced release of a real hold still belongs to
			// the held attempt. With no pending work, the usual running
			// monitor owns the signal.
			if held {
				select {
				case <-signal:
					return errHeldProviderLoss
				default:
				}
			}
			return nil
		}
		held = true
		select {
		case <-idle:
		case <-signal:
			return errHeldProviderLoss
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type trackedSession struct {
	driver.Session
	track *tracker
}

func (s trackedSession) Publisher() driver.Publisher {
	return trackedPublisher{inner: s.Session.Publisher(), track: s.track}
}

type trackedIdentitySession struct {
	trackedSession
	identity driver.ResourceIdentity
}

func (s trackedIdentitySession) ResourceIdentity() driver.ResourceIdentity {
	return trackedResourceIdentity{ResourceIdentity: s.identity, track: s.track}
}

type trackedObservationSession struct {
	driver.Session
	observation driver.ObservationSession
	track       *tracker
}

func (s trackedObservationSession) OpenObservation(resource v1.ResourceID) (driver.ObservationPublication, error) {
	publication, err := s.observation.OpenObservation(resource)
	if err != nil {
		return nil, err
	}
	return trackedObservationPublication{ObservationPublication: publication, track: s.track}, nil
}

type trackedObservationPublication struct {
	driver.ObservationPublication
	track *tracker
}

func (p trackedObservationPublication) Begin(ctx context.Context) (driver.PublicationTransaction, error) {
	return (trackedPublisher{inner: p.ObservationPublication, track: p.track}).Begin(ctx)
}

type trackedIdentityObservationSession struct {
	trackedObservationSession
	identity driver.ResourceIdentitySession
}

func (s trackedIdentityObservationSession) ResourceIdentity() driver.ResourceIdentity {
	return s.identity.ResourceIdentity()
}

type trackedResourceIdentity struct {
	driver.ResourceIdentity
	track *tracker
}

func (p trackedResourceIdentity) Allocate(key driver.NodeKey) (v1.ResourceID, error) {
	if err := p.track.refused(); err != nil {
		return "", err
	}
	return p.ResourceIdentity.Allocate(key)
}

// lateRefusal is the publisher of a publication handoff that can name why a
// batch is late.
type lateRefusal interface{ LateRefusal() error }

type trackedPublisher struct {
	inner driver.Publisher
	track *tracker
}

func (p trackedPublisher) Begin(ctx context.Context) (driver.PublicationTransaction, error) {
	if err := p.track.begin(); err != nil {
		// The publication handoff says whether the generation's source epoch
		// has ended and left the snapshot.
		if late, ok := p.inner.(lateRefusal); ok {
			if cause := late.LateRefusal(); cause != nil {
				return nil, fmt.Errorf("%w: %w", cause, err)
			}
		}
		return nil, err
	}
	tx, err := p.inner.Begin(ctx)
	if err != nil {
		p.track.end()
		return nil, err
	}
	tracked := &trackedTransaction{PublicationTransaction: tx, track: p.track}
	if retirement, ok := tx.(declaredRetirement); ok {
		return &trackedDeclaredRetirementTransaction{trackedTransaction: tracked, declaredRetirement: retirement}, nil
	}
	return tracked, nil
}

type declaredRetirement interface {
	RetireOwnedDeclaredCandidate(v1.FactKey, v1.CandidateID) error
}

type trackedDeclaredRetirementTransaction struct {
	*trackedTransaction
	declaredRetirement
}

type trackedTransaction struct {
	driver.PublicationTransaction
	track *tracker
	once  sync.Once
}

func (t *trackedTransaction) Commit(ctx context.Context) error {
	err := t.PublicationTransaction.Commit(ctx)
	t.once.Do(t.track.end)
	return err
}

func (t *trackedTransaction) Abort(ctx context.Context) error {
	err := t.PublicationTransaction.Abort(ctx)
	t.once.Do(t.track.end)
	return err
}

// instanceRuntime is the Runtime of one planned instance: each native
// generation constructs the instance afresh and starts it on a session of the
// publication handoff.
type instanceRuntime struct {
	id      InstanceID
	plan    driver.InstancePlan
	factory driver.Factory
	pub     Publication
	manager *Manager

	stopMu          sync.Mutex
	mu              sync.Mutex
	inst            driver.Instance
	track           *tracker
	signal          <-chan struct{}
	monitor         *providerMonitor
	corr            LifecycleCorrelation
	generation      uint64
	revision        uint64
	quarantined     bool
	admission       *AdmissionObservation
	admissionFence  <-chan struct{}
	nativeStart     NativeStart
	startGeneration uint64
	// pending is the correlation of a failed start whose withdrawal did not
	// complete: the cleanup obligation stays until a withdrawal succeeds, and no
	// later start proceeds over it.
	pending    LifecycleCorrelation
	hasPending bool
}

func newInstanceRuntime(id InstanceID, pi PlannedInstance, pub Publication) *instanceRuntime {
	return &instanceRuntime{id: id, plan: pi.Plan, factory: pi.factory, pub: pub, revision: 1}
}

// bind records the correlation the next native generation belongs to.
func (r *instanceRuntime) bind(corr LifecycleCorrelation, fence <-chan struct{}) {
	r.mu.Lock()
	r.corr, r.admissionFence = corr, fence
	r.mu.Unlock()
}

// fenceEpoch orders the outer fence with evidence from the native owner.
func (r *instanceRuntime) fenceEpoch(corr LifecycleCorrelation, fence chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	close(fence)
	if r.corr == corr {
		r.retireStartLocked()
	}
}

func (r *instanceRuntime) Generation() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.generation
}

func (r *instanceRuntime) Revision() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revision
}

func (r *instanceRuntime) SafetyQuarantined() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.quarantined
}

// FenceWithdrawal is nonblocking: it fences the generation's publications and
// the instance's own work. Resource drain and close proof remain Stop's job.
func (r *instanceRuntime) FenceWithdrawal() {
	r.mu.Lock()
	inst, track := r.inst, r.track
	r.retireStartLocked()
	r.cancelMonitoringLocked()
	r.mu.Unlock()
	if track != nil {
		track.fence()
	}
	if inst != nil {
		inst.FenceWithdrawal()
	}
}

// Start constructs the instance and starts it on its session. A failed start
// leaves nothing open: a partially started instance is stopped, and an
// unconfirmed close quarantines the runtime.
func (r *instanceRuntime) Start(ctx context.Context) (uint64, error) {
	generation, _, err := r.startNative(ctx, false)
	return generation, err
}

// Replace closes the current instance and withdraws what its generation
// registered, then starts a new native generation.
func (r *instanceRuntime) Replace(ctx context.Context) (uint64, error) {
	generation, _, err := r.startNative(ctx, true)
	return generation, err
}

// nativeRetryOrigin carries the start identity and outer correlation through
// retirement to the manager decision that may commit a retry.
type nativeRetryOrigin struct {
	corr  LifecycleCorrelation
	start NativeStart
}

func (r *instanceRuntime) startNative(ctx context.Context, replace bool) (uint64, *nativeRetryOrigin, error) {
	if replace {
		r.mu.Lock()
		corr := r.corr
		r.mu.Unlock()
		if err := r.Stop(ctx); err != nil {
			return 0, nil, err
		}
		if err := r.pub.Withdraw(ctx, corr); err != nil {
			return 0, nil, err
		}
	}
	r.mu.Lock()
	corr := r.corr
	pending, hasPending := r.pending, r.hasPending
	r.mu.Unlock()
	if hasPending {
		if err := r.pub.Withdraw(ctx, pending); err != nil {
			return 0, nil, &withdrawPendingError{err: err}
		}
		r.mu.Lock()
		if r.hasPending && r.pending == pending {
			r.hasPending = false
		}
		r.mu.Unlock()
	}
	inst, err := r.factory.Construct(ctx, r.plan)
	if err != nil {
		return 0, nil, err
	}
	if inst == nil {
		return 0, nil, errors.New("life: the factory constructed no instance")
	}
	session, err := r.pub.OpenSession(ctx, corr)
	if err != nil {
		// The constructed instance is stopped before the error is returned: its
		// close result decides quarantine and the release of the store lock.
		ctx, cancel := context.WithTimeout(context.Background(), defaultLateRetireTimeout)
		defer cancel()
		_ = r.closeInstance(ctx, inst)
		return 0, nil, err
	}
	track := newTracker()
	r.mu.Lock()
	r.inst, r.track = inst, track
	var nativeStart NativeStart
	if r.admission != nil && r.corr == corr {
		select {
		case <-r.admissionFence:
		default:
			nativeStart = NativeStart{InstanceID: corr.InstanceID, Epoch: corr.Epoch, HostGeneration: corr.Generation, token: new(byte)}
			r.nativeStart = nativeStart
		}
	}
	r.mu.Unlock()
	tracked := trackedSession{Session: session, track: track}
	var startSession driver.Session = tracked
	if scoped, ok := session.(driver.ResourceIdentitySession); ok {
		startSession = trackedIdentitySession{trackedSession: tracked, identity: scoped.ResourceIdentity()}
	}
	if observation, ok := session.(driver.ObservationSession); ok {
		withObservation := trackedObservationSession{Session: startSession, observation: observation, track: track}
		startSession = withObservation
		if identity, ok := withObservation.Session.(driver.ResourceIdentitySession); ok {
			startSession = trackedIdentityObservationSession{trackedObservationSession: withObservation, identity: identity}
		}
	}
	startCtx := ctx
	if nativeStart.token != nil {
		startCtx = context.WithValue(ctx, nativeStartKey{}, nativeStart)
	}
	if err := inst.Start(startCtx, startSession); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), defaultLateRetireTimeout)
		defer cancel()
		_ = r.Stop(cleanupCtx)
		if werr := r.withdrawFailed(corr); werr != nil {
			err = errors.Join(err, werr)
		}
		return 0, &nativeRetryOrigin{corr: corr, start: nativeStart}, err
	}
	var signal <-chan struct{}
	if source, ok := inst.(driver.TerminalFailureSource); ok {
		signal = source.TerminalFailure()
	}
	r.mu.Lock()
	if r.track == track {
		r.signal = signal
	}
	r.generation++
	r.revision++
	generation := r.generation
	if nativeStart.token != nil && r.nativeStart == nativeStart {
		r.startGeneration = generation
		r.admission.record(AdmissionEvent{Kind: NativeStarted, Start: nativeStart})
	}
	r.mu.Unlock()
	return generation, nil, nil
}

// Stop stops the current instance. An unconfirmed close quarantines the
// runtime and is returned as ErrSafetyQuarantined.
func (r *instanceRuntime) Stop(ctx context.Context) error {
	r.stopMu.Lock()
	defer r.stopMu.Unlock()
	r.mu.Lock()
	inst, track, monitor := r.inst, r.track, r.monitor
	r.retireStartLocked()
	r.cancelMonitoringLocked()
	r.inst, r.track = nil, nil
	r.mu.Unlock()
	if monitor != nil {
		<-monitor.done
	}
	if inst == nil {
		return nil
	}
	if track != nil {
		track.fence()
	}
	return r.closeInstance(ctx, inst)
}

func (r *instanceRuntime) closeInstance(ctx context.Context, inst driver.Instance) error {
	report := inst.Stop(ctx)
	if !report.Confirmed {
		r.mu.Lock()
		r.quarantined = true
		r.mu.Unlock()
		if report.Err != nil {
			return fmt.Errorf("%w: %v", ErrSafetyQuarantined, report.Err)
		}
		return ErrSafetyQuarantined
	}
	return nil
}

// withdrawFailed withdraws what a failed start registered, on the manager's
// independent late-retirement deadline. A withdrawal that fails stays pending,
// and the next start settles it first.
func (r *instanceRuntime) withdrawFailed(corr LifecycleCorrelation) error {
	ctx, cancel := context.WithTimeout(context.Background(), defaultLateRetireTimeout)
	defer cancel()
	err := r.pub.Withdraw(ctx, corr)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil {
		r.pending, r.hasPending = corr, true
		return fmt.Errorf("life: withdrawing the failed start: %w", err)
	}
	r.hasPending = false
	return nil
}

// holdAdmission is the manager's admission hold: the generation is admitted
// only once its staged publications are committed or aborted.
func (r *instanceRuntime) holdAdmission(ctx context.Context, _ AdmissionHold) error {
	r.mu.Lock()
	inst, track, signal, corr := r.inst, r.track, r.signal, r.corr
	r.mu.Unlock()
	if track == nil {
		return nil
	}
	err := track.waitIdle(ctx, signal)
	if errors.Is(err, errHeldProviderLoss) {
		failure := r.providerFailure()
		failure.Detail = terminalFailureDetail(inst)
		return &heldProviderLoss{runtime: r, corr: corr, failure: failure}
	}
	return err
}
