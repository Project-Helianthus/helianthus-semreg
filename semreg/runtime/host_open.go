package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// HostOptions are the inputs of OpenHost beyond the installation and the
// factories.
type HostOptions struct {
	// StartupBudget extends the deadline of a new startup or restart. Values
	// at or below the operation budget retain the default deadline.
	StartupBudget time.Duration

	// Statements are the trusted identity declarations of the embedding
	// application.
	Statements []OperatorIdentityStatement
	// ObservationGrants are the embedding application's trusted delegations.
	ObservationGrants []ObservationGrant
	// HostPublicationGrants are the embedding application's source and home declarations.
	HostPublicationGrants []HostPublicationGrant `json:"-"`
	// RetainedObservationCapacity is the per-asset publication reservation.
	// Zero uses the kernel default of 40.
	RetainedObservationCapacity int
	// RestoreBeforeStart restores application state once during Start, after
	// host recovery and installation and before any lifecycle executor call.
	// On error, matching references are withheld. If none match, the whole
	// plan is withheld.
	RestoreBeforeStart func(context.Context) ([]life.Ref, error) `json:"-"`
}

// HostCut is one captured cut of the installation tree with the scoped cut
// reference it was assembled from.
type HostCut struct {
	*tree.TreeCut
	Ref graph.CutRef
	// Identity is the identity resolution at this capture's cut.
	Identity identity.Resolution
	// Links are the retained links at this capture under their effective
	// endpoints: an accepted rebind moves an endpoint to its survivor and a
	// revoked one moves nothing. Each claim keeps its declared key and basis.
	Links []identity.Link
	// Relays are the planned directed links from the bridge to each link node:
	// the relation type, the endpoints as allocated for this installation and
	// the basis the plan carries.
	Relays []PlannedLink
}

// PlannedLink is one planned directed relation between two installation nodes.
type PlannedLink struct {
	Relation v1.DefinitionID
	From     driver.NodeRef
	To       driver.NodeRef
	Basis    v1.RelationBasis
}

// Runtime is one assembled host runtime. It holds no concrete driver and no
// package-level state: two Runtime values in one process are independent.
type Runtime struct {
	plan              life.PlanSet
	byID              map[life.InstanceID]life.PlannedInstance
	observationGrants map[observationGrantKey]observationGrantPlan
	ownedGrants       map[v1.SourceID][]v1.AssetID
	ownedMu           sync.Mutex
	ownedOpen         map[v1.SourceID]*OwnedPublication
	ownedOrdinal      uint64
	ownedReady        bool
	svc               *Service
	recovery          *Recovery
	control           *life.FileStore
	sup               *life.Supervisor
	tree              *tree.Tree
	router            *call.Router
	cuts              *hostCuts
	lifecycle         *hostLifecycle
	calendar          *hostCalendar
	pub               *hostPublication
	operation         *hostOperations
	statePath         string
	// exclusive is true when this runtime holds the installation lock; only
	// then may it write the identity checkpoint.
	exclusive bool
	checkMu   sync.Mutex
	checkErr  error
	closing   bool // protected by checkMu
	captureMu chan struct{}
}

// Open assembles the host runtime for the installation and selected factories.
// It constructs no instance: Start does.
func Open(ctx context.Context, inst life.Installation, factories ...driver.Factory) (*Runtime, error) {
	return OpenHost(ctx, inst, HostOptions{}, factories...)
}

// OpenHost plans the instances, opens the durable lifecycle, identity and
// publication state under Installation.StateDir and assembles the runtime. It
// constructs no instance: Start does.
func OpenHost(ctx context.Context, inst life.Installation, options HostOptions, factories ...driver.Factory) (*Runtime, error) {
	if options.StartupBudget < 0 {
		return nil, fmt.Errorf("%w: startup budget", life.ErrInvalidConfig)
	}
	if inst.StateDir == "" {
		return nil, errors.New("runtime: a state directory is required")
	}
	if inst.Clock == nil {
		clock, err := newProcessClock()
		if err != nil {
			return nil, err
		}
		inst.Clock = clock
	}
	plan, err := life.Plan(inst, factories...)
	if err != nil {
		return nil, err
	}
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	incarnation := "incarnation." + hex.EncodeToString(raw[:])
	sample, err := inst.Clock.Sample()
	if err != nil {
		return nil, fmt.Errorf("runtime: clock: %w", err)
	}
	svc, err := NewCutService(Options{
		Incarnation: incarnation, Clock: inst.Clock, RetainedObservationCapacity: options.RetainedObservationCapacity,
		EvaluateMonotonic: v1.MonotonicPoint{ClockEpochID: v1.ClockEpochID("clock.epoch." + incarnation), Nanoseconds: v1.Uint64(strconv.FormatUint(sample, 10))},
	})
	if err != nil {
		return nil, err
	}
	calendar, err := newHostCalendar(inst.Calendar, inst.Clock.Now)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(inst.StateDir, "lifecycle"), 0o700); err != nil {
		return nil, err
	}
	control, err := life.OpenFileStore(filepath.Join(inst.StateDir, "lifecycle"))
	if err != nil {
		return nil, err
	}
	opened := false
	exclusive := control.Exclusive()
	defer func() {
		if !opened {
			control.Close()
			control.Release()
		}
	}()
	identityDir := filepath.Join(inst.StateDir, "identity")
	if err := os.MkdirAll(filepath.Join(identityDir, "anchors"), 0o700); err != nil {
		return nil, err
	}
	anchors, err := identity.OpenStore(filepath.Join(identityDir, "anchors"))
	if err != nil {
		return nil, err
	}
	allocator, err := identity.NewAllocator(anchors, svc.catalog)
	if err != nil {
		return nil, err
	}
	ledger, err := identity.NewLedger(allocator)
	if err != nil {
		return nil, err
	}
	statePath := filepath.Join(identityDir, "checkpoint.json")
	if data, err := os.ReadFile(statePath); err == nil {
		if err := ledger.Restore(data); err != nil {
			return nil, fmt.Errorf("runtime: restore the identity checkpoint: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err := applyOperatorStatements(ledger, options.Statements); err != nil {
		return nil, err
	}
	svc.ledger = ledger

	rt := &Runtime{plan: plan, byID: map[life.InstanceID]life.PlannedInstance{}, svc: svc, control: control, calendar: calendar, statePath: statePath, exclusive: exclusive, captureMu: make(chan struct{}, 1)}
	for _, planned := range plan.Instances {
		rt.byID[planned.Ref.ID()] = planned
	}
	if err := rt.setObservationGrants(options.ObservationGrants); err != nil {
		return nil, err
	}
	if err := rt.setHostPublicationGrants(options.HostPublicationGrants); err != nil {
		return nil, err
	}
	rt.recovery = svc.BindRecovery(control)
	rt.cuts = &hostCuts{svc: svc}
	rt.lifecycle = &hostLifecycle{}
	rt.router, err = call.NewRouter(call.Config{Capture: svc, Owner: call.NewIntentOwner("runtime:host"), Now: inst.Clock.Now})
	if err != nil {
		return nil, err
	}
	rt.operation = &hostOperations{router: rt.router}
	rt.tree, err = tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: plan.Installation, Bridge: plan.Bridge, Incarnation: incarnation, Lifecycle: rt.lifecycle},
		Cuts:       rt.cuts,
		Operations: rt.operation,
	})
	if err != nil {
		return nil, err
	}
	byKind := map[driver.DriverKind][]driver.InstanceKey{}
	for _, planned := range plan.Instances {
		byKind[planned.Ref.Driver] = append(byKind[planned.Ref.Driver], planned.Ref.Instance)
	}
	for kind, instances := range byKind {
		if err := rt.tree.Registry.Reserve(driver.Namespace{Owner: kind, Key: driver.NamespaceID(kind)}, instances); err != nil {
			return nil, err
		}
	}
	rt.pub = &hostPublication{rt: rt}
	rt.recovery.assets = make(map[life.InstanceID]v1.AssetID, len(plan.Instances))
	for _, planned := range plan.Instances {
		rt.recovery.assets[planned.Ref.ID()] = rt.assetFor(planned.Ref)
		rt.recovery.note(rt.specFor(planned.Ref, life.LifecycleCorrelation{InstanceID: planned.Ref.ID(), Epoch: "epoch.pending", Generation: 1}))
	}
	rt.sup, err = life.NewSupervisor(plan, life.Options{
		Store: control, Recovery: hostRecovery{
			Recovery: rt.recovery, install: rt.install, restoreApplication: options.RestoreBeforeStart, plan: plan.Instances,
		},
		Publication: rt.pub, Incarnation: incarnation, StartupBudget: options.StartupBudget,
	})
	if err != nil {
		return nil, err
	}
	rt.lifecycle.mu.Lock()
	rt.lifecycle.sup = rt.sup
	rt.lifecycle.mu.Unlock()
	if exclusive && len(options.Statements) > 0 {
		if err := rt.saveCheckpoint(); err != nil {
			return nil, err
		}
	}
	opened = true
	return rt, nil
}

// install publishes the installation site, the bridge and the link nodes. It is
// rebuilt from configuration on every start, so it is not journaled.
func (rt *Runtime) install(ctx context.Context) error {
	if err := rt.retireObservations(ctx, func(SessionSpec) bool { return true }); err != nil {
		return err
	}
	rt.svc.mu.Lock()
	held := rt.svc.recovery
	rt.svc.recovery = nil
	rt.svc.mu.Unlock()
	defer func() {
		rt.svc.mu.Lock()
		rt.svc.recovery = held
		rt.svc.mu.Unlock()
	}()
	if err := rt.svc.Install(ctx, rt.plan); err != nil {
		return err
	}
	_ = rt.resolveAndSaveCheckpoint()
	return nil
}

// saveCheckpoint writes the identity checkpoint while this runtime holds the
// installation lock. A contending or superseded host writes nothing.
func (rt *Runtime) saveCheckpoint() error {
	rt.checkMu.Lock()
	defer rt.checkMu.Unlock()
	if !rt.exclusive || !rt.control.Exclusive() {
		return nil
	}
	rt.checkErr = rt.writeCheckpointLocked()
	return rt.checkErr
}

// resolveAndSaveCheckpoint binds the identity resolution and checkpoint to one
// committed installation view, without opening or retaining a reader's cut.
func (rt *Runtime) resolveAndSaveCheckpoint() error {
	rt.checkMu.Lock()
	defer rt.checkMu.Unlock()
	if !rt.exclusive || !rt.control.Exclusive() {
		return nil
	}
	svc := rt.svc
	svc.mu.Lock()
	defer svc.mu.Unlock()
	// The cut and its resolution are read from the held snapshots and keep
	// nothing of them.
	held := svc.heldAssets()
	snaps := make([]v1.Snapshot, len(held))
	for i := range held {
		snaps[i] = held[i].snapshot()
	}
	completeness := graph.CutComplete
	if len(omissionsFor(svc.known, snaps, driver.Filter{})) != 0 {
		completeness = graph.CutPartial
	}
	cut, err := graph.AssembleCut(snaps, svc.catalog, completeness)
	if err == nil {
		var resolved identity.Resolution
		resolved, err = svc.ledger.Resolve(cut)
		if err == nil {
			rt.cuts.resolved = resolved
			rt.cuts.resolvedAt = svc.cursorAt(svc.position)
		}
	}
	if err == nil {
		err = rt.writeCheckpointLocked()
	}
	rt.checkErr = err
	return err
}

func (rt *Runtime) writeCheckpointLocked() error {
	data, err := rt.svc.Ledger().Export()
	if err != nil {
		return err
	}
	return rt.writeCheckpoint(data)
}

func (rt *Runtime) writeCheckpoint(data []byte) error {
	tmp := rt.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, rt.statePath)
}

// CheckpointErr reports the failure of the latest identity checkpoint write, or
// nil when the latest write succeeded or none has failed. A commit whose
// checkpoint write failed is still a committed publication; the failure stays
// reported here until a later write, which exports the whole identity state
// again, succeeds.
func (rt *Runtime) CheckpointErr() error {
	rt.checkMu.Lock()
	defer rt.checkMu.Unlock()
	return rt.checkErr
}

// Start restores the committed publication, publishes the installation and
// starts the instances from their durable desired state.
func (rt *Runtime) Start(ctx context.Context) error {
	err := rt.sup.Start(ctx)
	rt.ownedMu.Lock()
	rt.checkMu.Lock()
	if !rt.closing && rt.sup.AdmissionOpen() {
		rt.ownedReady = true
	}
	rt.checkMu.Unlock()
	rt.ownedMu.Unlock()
	return err
}

// WaitInitial returns when each started instance has committed its initial
// publication or reported its outcome.
func (rt *Runtime) WaitInitial(ctx context.Context) error {
	if err := rt.sup.WaitInitial(ctx); err != nil {
		return err
	}
	return rt.saveCheckpoint()
}

// Close stops the instances, closes the lifecycle store and keeps the identity
// checkpoint.
func (rt *Runtime) Close(ctx context.Context) error {
	rt.ownedMu.Lock()
	rt.ownedReady = false
	rt.checkMu.Lock()
	rt.closing = true
	rt.checkMu.Unlock()
	rt.ownedMu.Unlock()
	before := rt.saveCheckpoint()
	err := rt.sup.Close(ctx)
	rt.tree.Registry.Close()
	return errors.Join(err, before, rt.saveCheckpoint())
}

// Cut captures the installation tree and its semantic cut together.
func (rt *Runtime) Cut(ctx context.Context) (*HostCut, error) {
	select {
	case rt.captureMu <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-rt.captureMu }()
	var sink captureSink
	cut, err := rt.tree.Capture(withRefSink(ctx, &sink), tree.CutOptions{})
	if err != nil {
		return nil, err
	}
	relays, err := rt.plannedLinks()
	if err != nil {
		_ = cut.Close()
		return nil, err
	}
	return &HostCut{TreeCut: cut, Ref: sink.Ref, Identity: sink.Identity, Links: sink.Links, Relays: relays}, nil
}

// plannedLinks resolves the plan's directed edges to the node references the
// installation publication allocated for their durable keys.
func (rt *Runtime) plannedLinks() ([]PlannedLink, error) {
	var out []PlannedLink
	for _, edge := range rt.plan.Edges {
		from, err := rt.svc.ledger.Node(rt.plan.Bridge, edge.From)
		if err != nil {
			return nil, err
		}
		to, err := rt.svc.ledger.Node(rt.plan.Bridge, edge.To)
		if err != nil {
			return nil, err
		}
		out = append(out, PlannedLink{Relation: edge.Relation, From: from, To: to, Basis: edge.Basis})
	}
	return out, nil
}

// Tree is SS09's tree.
func (rt *Runtime) Tree() *tree.Tree { return rt.tree }

// Prepare prepares a method of a cut.
func (rt *Runtime) Prepare(ctx context.Context, cut tree.CutID, method tree.MethodRef, input tree.Input) (tree.Prepared, error) {
	return rt.tree.Prepare(ctx, cut, method, input)
}

// Invoke calls a prepared method once.
func (rt *Runtime) Invoke(ctx context.Context, prepared tree.Prepared) (tree.Receipt, error) {
	return rt.tree.Call(ctx, prepared, tree.CallOptions{})
}

// Outcome returns the outcome of a receipt.
func (rt *Runtime) Outcome(ctx context.Context, id tree.ReceiptID) (tree.Outcome, error) {
	return rt.tree.Outcome(ctx, id)
}

// SetDesired asks the supervisor to start, stop or restart one instance.
func (rt *Runtime) SetDesired(ctx context.Context, ref life.Ref, method life.Method, precondition life.DesiredRevision) (life.DesiredView, error) {
	return rt.sup.SetDesired(ctx, ref, method, precondition)
}

// Snapshot returns the lifecycle state of one instance as observed.
func (rt *Runtime) Snapshot(ref life.Ref) (life.Status, error) { return rt.sup.Snapshot(ref) }

// Watch returns the lifecycle state of one instance and a channel closed when it
// next changes.
func (rt *Runtime) Watch(ref life.Ref) (life.Status, <-chan struct{}, error) {
	return rt.sup.Watch(ref)
}

// WatchLifecycleCatalog returns the current detached lifecycle catalog and
// its publication signal. After shutdown the signal is nil.
func (rt *Runtime) WatchLifecycleCatalog() (life.Catalog, <-chan struct{}) {
	return rt.sup.WatchLifecycleCatalog()
}

// Plan is the installed plan set.
func (rt *Runtime) Plan() life.PlanSet { return rt.plan }
