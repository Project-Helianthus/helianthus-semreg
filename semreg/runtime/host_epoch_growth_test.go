package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

const growthKind driver.DriverKind = "driver.growth"

// growthDevice is one synthetic device with one fact on one zone resource. Its
// one instance publishes once at each start; a test can then lose its child and
// admit it again through the same session.
type growthDevice struct {
	clock *testClock
	// siblings is the number of further children the first publication binds.
	// They stay current, so a test can start close to the binding limit.
	siblings int

	mu       sync.Mutex
	value    int
	sessions []driver.Session
	source   driver.Source
}

func (d *growthDevice) Descriptor() driver.Descriptor { return driver.Descriptor{} }

func (d *growthDevice) Plan(c driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{Driver: growthKind, Instance: driver.InstanceKey(c.Instance)}}, nil
}

func (d *growthDevice) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return &growthInstance{device: d}, nil
}

type growthInstance struct{ device *growthDevice }

func (i *growthInstance) FenceWithdrawal() {}

func (i *growthInstance) Stop(context.Context) driver.CloseReport {
	return driver.CloseReport{Confirmed: true}
}

func (i *growthInstance) Start(ctx context.Context, s driver.Session) error {
	i.device.mu.Lock()
	i.device.sessions = append(i.device.sessions, s)
	i.device.mu.Unlock()
	return i.device.publish(ctx, s, 1, 0)
}

// publish admits the child under its own binding and, when lost is not zero,
// withdraws the identity link and the fact of the child admitted before.
func (d *growthDevice) publish(ctx context.Context, s driver.Session, child, lost int) error {
	d.mu.Lock()
	d.value++
	value := d.value
	d.mu.Unlock()

	var op v1.OperationMetadata
	meta := thermal.New().(v1.PackMetadataProvider).Metadata()
	for _, candidate := range meta.Operations {
		if candidate.Ref.ID == "thermal.operation.set_temperature" {
			op = candidate
		}
	}
	var dimension v1.DefinitionID
	for _, field := range meta.Fields {
		if field.Ref.ID == op.Argument.ID {
			dimension = field.Dimension.ID
		}
	}
	catalog, err := graph.Embedded()
	if err != nil {
		return err
	}
	kind, _ := catalog.ServiceSubjectKind(op.Service)
	class, _ := catalog.ResourceKindClass(kind)
	text := "resource:zone:growth"
	key := v1.FactKey{PackID: op.Ref.Pack.ID, PackVersion: op.Ref.Pack.Version, FactID: op.Argument.ID,
		Dimensions: []v1.Dimension{{ID: dimension, Value: v1.Value{Kind: v1.ValueText, Text: &text}}}}
	producer := s.Native().(interface{ Root() driver.NodeRef }).Root()
	resourceID := v1.ResourceID(text)
	anchor := v1.ResourceAnchor{Class: class, Basis: v1.AnchorOperatorSlot, Slot: &text, Evidence: []v1.EvidenceRef{testEvidence("anchor")}}
	if class == v1.AnchorComponent || class == v1.AnchorEpisode {
		parent := v1.ResourceID("resource:parent:growth")
		anchor.Parent = &parent
	}
	started := wallPoint(time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC))
	now := wallPoint(d.clock.Now())
	binding := v1.NativeBindingID(fmt.Sprintf("binding:child:%04d", child))
	epoch, generation, source := v1.SourceEpochID("placeholder"), v1.Uint64("1"), v1.SourceID("placeholder")
	quantity := kelvinQuantity(growthCoefficient(value), -3)
	observed := v1.FactCandidate{
		CandidateID: v1.CandidateID(fmt.Sprintf("candidate:child:%04d", child)), Key: key,
		Value:   &v1.Value{Kind: v1.ValueQuantity, Quantity: &quantity},
		Quality: v1.Quality{Assertion: v1.AssertionObserved, Qualification: v1.QualificationQualified, Promotion: v1.PromotionPromoted, Validity: v1.ValidityGood, Availability: v1.AvailabilityAvailable, Freshness: v1.FreshnessFresh, Reasons: []v1.DefinitionID{}},
		Times:   v1.Times{ReceivedAt: now, EvaluatedAt: now},
		FreshnessPolicy: v1.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0",
			FreshForNS: "30000000000", RetainForNS: "120000000000", MaxWallUncertaintyNS: "0"},
		BindingID: &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
		Origin:   v1.OriginRef{OriginID: "origin:native", Kind: v1.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []v1.EvidenceRef{testEvidence("origin")}},
		Evidence: []v1.EvidenceRef{testEvidence("fact")}, Revision: "1",
	}
	link := func(id v1.NativeBindingID, state v1.LinkState, revision v1.Uint64) v1.IdentityLink {
		return v1.IdentityLink{BindingID: id, State: state, Basis: []v1.EvidenceRef{testEvidence("link")}, Revision: revision, Resource: &resourceID}
	}
	batch := v1.PublicationBatch{
		SourceUpserts: []v1.SourceDescriptor{{ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: testEvidence("registry"), StartedAt: started, State: v1.SourceCurrent, Revision: "1"}},
		BindingUpserts: []v1.NativeBinding{{BindingID: binding, NativeResource: testEvidence("native"), State: v1.BindingCurrent, Revision: "1"}},
		ResourceUpserts: []v1.Resource{{ResourceID: resourceID, Kind: kind, Anchor: anchor, State: v1.ResourceCurrent,
			Origin: v1.OriginRef{OriginID: "origin:operator:growth", Kind: v1.OriginOperator, Evidence: []v1.EvidenceRef{testEvidence("origin-resource")}}, Revision: "1"}},
		IdentityLinkUpserts: []v1.IdentityLink{link(binding, v1.LinkQualified, "1")},
		FactUpserts:         []v1.FactCandidate{observed},
		ObservedAt:          now,
	}
	if child == 1 {
		for sibling := range d.siblings {
			id := v1.NativeBindingID(fmt.Sprintf("binding:sibling:%04d", sibling))
			batch.BindingUpserts = append(batch.BindingUpserts, v1.NativeBinding{BindingID: id, NativeResource: testEvidence(string(id)), State: v1.BindingCurrent, Revision: "1"})
		}
	}
	if lost != 0 {
		gone := v1.NativeBindingID(fmt.Sprintf("binding:child:%04d", lost))
		batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, link(gone, v1.LinkWithdrawn, "2"))
		batch.FactWithdrawals = []v1.CandidateID{v1.CandidateID(fmt.Sprintf("candidate:child:%04d", lost))}
	}
	tx, err := s.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	abort := func(err error) error {
		_ = tx.Abort(ctx)
		return err
	}
	if err := tx.Stage(batch); err != nil {
		return abort(err)
	}
	declared := driver.Source{For: driver.Element{Subject: driver.NodeRef{Bridge: producer.Bridge, ID: resourceID}, Key: key}, Producer: producer, PathKey: "configuration", Priority: 10}
	if child == 1 {
		if err := tx.DeclareSource(declared); err != nil {
			return abort(err)
		}
	}
	if err := tx.StageSample(driver.Sample{From: declared, Candidate: observed}); err != nil {
		return abort(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	d.mu.Lock()
	d.source = declared
	d.mu.Unlock()
	return nil
}

// growthCoefficient gives each publication its own canonical decimal.
func growthCoefficient(value int) string { return fmt.Sprint(290001 + 10*value) }

func (d *growthDevice) latest() (string, driver.Source) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return growthCoefficient(d.value), d.source
}

func (d *growthDevice) session(t *testing.T, index int) driver.Session {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if index < 0 {
		index += len(d.sessions)
	}
	if index < 0 || index >= len(d.sessions) {
		t.Fatalf("no session %d of %d", index, len(d.sessions))
	}
	return d.sessions[index]
}

var growthRef = life.Ref{Driver: growthKind, Instance: "device.one"}

func openGrowth(ctx context.Context, t *testing.T, device *growthDevice, dir string) *Runtime {
	t.Helper()
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.test", Bridge: "bridge.test", StateDir: dir, Clock: device.clock,
		Instances: []life.InstanceConfig{{Driver: growthRef.Driver, Instance: growthRef.Instance, Enabled: true,
			Config: driver.Config{Instance: string(growthRef.Instance), Enabled: true}}},
	}, HostOptions{}, device)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func startGrowth(ctx context.Context, t *testing.T, device *growthDevice, dir string) *Runtime {
	t.Helper()
	rt := openGrowth(ctx, t, device, dir)
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return rt
}

// endWithoutClose leaves the state directory as a process leaves it that ended
// without closing: nothing is withdrawn and no later write reaches the store.
func endWithoutClose(t *testing.T, rt *Runtime) {
	t.Helper()
	rt.control.Close()
	rt.control.Release()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = rt.Close(ctx)
	})
}

func growthSnapshot(t *testing.T, rt *Runtime) v1.Snapshot {
	t.Helper()
	asset := rt.assetFor(growthRef)
	rt.svc.mu.Lock()
	kernel := rt.svc.kernels[asset]
	rt.svc.mu.Unlock()
	if kernel == nil {
		t.Fatal("the instance has no publication kernel")
	}
	current, _, ok := kernel.Current()
	if !ok {
		t.Fatal("the instance published nothing")
	}
	return current
}

type growthCounts struct{ sources, bindings, links, cursors, fences, facts int }

func countGrowth(s v1.Snapshot) growthCounts {
	return growthCounts{len(s.Sources), len(s.Bindings), len(s.IdentityLinks), len(s.Cursors), len(s.Fences), len(s.Facts)}
}

// growth remembers the first snapshot that held more than it should. The long
// tests report it after their last start, so that a start that is not served is
// reported where it happens.
type growth struct{ first string }

func (g *growth) check(at string, got, want growthCounts) {
	if got != want && g.first == "" {
		g.first = fmt.Sprintf("%s: snapshot holds %+v, want %+v", at, got, want)
	}
}

func (g *growth) require(t *testing.T) {
	t.Helper()
	if g.first != "" {
		t.Fatal(g.first)
	}
}

// requireServed checks that the instance is RUNNING and that the value of its
// latest publication is the value the host serves.
func requireServed(t *testing.T, device *growthDevice, rt *Runtime, at string) {
	t.Helper()
	status, err := rt.Snapshot(growthRef)
	if err != nil {
		t.Fatal(err)
	}
	if status.ObservedState != life.ObservedRunning {
		t.Fatalf("%s: instance is %s (%s), want RUNNING", at, status.ObservedState, status.Reason)
	}
	want, source := device.latest()
	view, err := rt.svc.CaptureView(context.Background(), driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := valueCoefficient(rt.svc.Element(source.For, view).Value); got != want {
		t.Fatalf("%s: served value %q, want %q", at, got, want)
	}
}

// Every start replays the whole journal, so this test does not build it up start
// by start. One process takes it past the source limit of 32 with RESTART
// decisions, which replay nothing: decision 32 is the 33rd source epoch. The
// state directory is then opened again, after clean closes and after processes
// that ended without closing.
func TestHostPublishesAtEveryStartPastTheSourceLimit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	device := &growthDevice{clock: newTestClock()}
	dir := t.TempDir()
	oneOfEach := growthCounts{sources: 1, bindings: 1, links: 1, cursors: 1, facts: 1}
	// The batch that ends an epoch keeps it, so two epochs are the most a
	// snapshot holds after a process that ended without closing.
	twoOfEach := growthCounts{sources: 2, bindings: 2, links: 2, cursors: 2, facts: 1}
	var grown growth

	rt := startGrowth(ctx, t, device, dir)
	for decision := 1; decision <= 32; decision++ {
		at := fmt.Sprintf("RESTART decision %d", decision)
		restartGrowth(ctx, t, rt, at)
		requireServed(t, device, rt, at)
		grown.check(at, countGrowth(growthSnapshot(t, rt)), oneOfEach)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}

	for i, open := range []struct {
		closes bool
		want   growthCounts
	}{
		{true, oneOfEach},
		{true, oneOfEach},
		{false, oneOfEach}, // the previous process closed
		{false, twoOfEach},
		{false, twoOfEach},
	} {
		rt := startGrowth(ctx, t, device, dir)
		at := fmt.Sprintf("open %d of the state directory", i+1)
		requireServed(t, device, rt, at)
		grown.check(at, countGrowth(growthSnapshot(t, rt)), open.want)
		if !open.closes {
			endWithoutClose(t, rt)
			device.clock.advance(3 * time.Minute)
		} else if err := rt.Close(ctx); err != nil {
			t.Fatalf("%s: close: %v", at, err)
		}
	}
	grown.require(t)
}

// restartGrowth takes one RESTART decision and waits for the next generation to
// run.
func restartGrowth(ctx context.Context, t *testing.T, rt *Runtime, at string) {
	t.Helper()
	before, err := rt.Snapshot(growthRef)
	if err != nil {
		t.Fatal(err)
	}
	for {
		_, err := rt.SetDesired(ctx, growthRef, life.MethodRestart, before.DesiredRevision)
		if err == nil {
			break
		}
		// The work slot of the previous decision is still being pruned.
		var refusal *life.Refusal
		if !errors.As(err, &refusal) || refusal.Code != life.RefusalTransitionBusy || ctx.Err() != nil {
			t.Fatalf("%s: %v", at, err)
		}
		time.Sleep(time.Millisecond)
		if before, err = rt.Snapshot(growthRef); err != nil {
			t.Fatal(err)
		}
	}
	for {
		status, changed, err := rt.Watch(growthRef)
		if err != nil {
			t.Fatal(err)
		}
		if status.ObservedState == life.ObservedFailed {
			t.Fatalf("%s: instance is FAILED (%s)", at, status.Reason)
		}
		if status.ObservedState == life.ObservedRunning && status.Epoch != before.Epoch {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("%s: instance stays %s (%s)", at, status.ObservedState, status.Reason)
		}
	}
}

// The further children of the device leave room for two more bindings under the
// limit of 128, so the third lost child would be one too many if the lost ones
// stayed.
func TestHostPublishesAChildLostAndAdmittedAgainPastTheBindingLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	device := &growthDevice{clock: newTestClock(), siblings: 125}
	dir := t.TempDir()
	rt := startGrowth(ctx, t, device, dir)
	session := device.session(t, -1)
	var grown growth
	for cycle := 1; cycle <= 6; cycle++ {
		at := fmt.Sprintf("cycle %d", cycle)
		if err := device.publish(ctx, session, cycle+1, cycle); err != nil {
			t.Fatalf("%s: %v", at, err)
		}
		requireServed(t, device, rt, at)
		// The batch that loses a child keeps its binding and link, so the
		// snapshot holds the admitted child and the one lost last.
		grown.check(at, countGrowth(growthSnapshot(t, rt)), growthCounts{sources: 1, bindings: 127, links: 2, cursors: 1, facts: 1})
	}
	grown.require(t)
	// The stored entries give the same snapshot again.
	live := growthSnapshot(t, rt)
	endWithoutClose(t, rt)
	restored := replayGrowth(ctx, t, device, dir)
	if got := growthSnapshot(t, restored); got.SnapshotID != live.SnapshotID {
		t.Fatalf("replay gives %+v, the live run gave %+v", countGrowth(got), countGrowth(live))
	}
}

// replayGrowth restores the stored publication of a state directory and starts
// no instance.
func replayGrowth(ctx context.Context, t *testing.T, device *growthDevice, dir string) *Runtime {
	t.Helper()
	rt := openGrowth(ctx, t, device, dir)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	if err := rt.recovery.Restore(ctx, rt.control.Recovery()); err != nil {
		t.Fatal(err)
	}
	return rt
}

// Each start that ends without closing, within the retention of the earlier
// observations, leaves one epoch that a retained observation holds. Once the
// retention has passed, those epochs leave.
func TestHostKeepsHeldEpochsUntilTheirRetentionPassed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	device := &growthDevice{clock: newTestClock()}
	dir := t.TempDir()
	for start := 1; start <= 4; start++ {
		rt := startGrowth(ctx, t, device, dir)
		at := fmt.Sprintf("start %d", start)
		requireServed(t, device, rt, at)
		snapshot := growthSnapshot(t, rt)
		want := growthCounts{sources: start, bindings: start, links: start, cursors: start, facts: 1}
		if got := countGrowth(snapshot); got != want || len(snapshot.Retained) != start-1 {
			t.Fatalf("%s: snapshot holds %+v and %d retained observations, want %+v and %d", at, got, len(snapshot.Retained), want, start-1)
		}
		requireRetainedResolve(t, snapshot, at)
		endWithoutClose(t, rt)
		device.clock.advance(time.Second)
	}

	device.clock.advance(3 * time.Minute)
	rt := startGrowth(ctx, t, device, dir)
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	requireServed(t, device, rt, "start 5")
	// The three held epochs have left. The one this start ended leaves with the
	// next accepted batch.
	if got, want := countGrowth(growthSnapshot(t, rt)), (growthCounts{sources: 2, bindings: 2, links: 2, cursors: 2, facts: 1}); got != want {
		t.Fatalf("start 5: snapshot holds %+v, want %+v", got, want)
	}
}

// The source limit stays 32 while a retained observation holds every epoch.
// Once the retention has passed, the same service publishes again.
func TestHostRefusesAnEpochBeyondTheLimitWhileEveryEpochIsHeld(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	svc := openService(t, clock)
	// epoch publishes one observation under a new epoch and retires the one
	// before it.
	epoch := func(n int) error {
		session := openPlain(t, svc, "unit.one", "asset:one", "source:one", fmt.Sprintf("epoch:%02d", n), "1")
		binding := fmt.Sprintf("binding:%02d", n)
		fact := keepFresh(observedFact(session.spec, fmt.Sprintf("candidate:%02d", n), binding, "1", "32165", clock.Now(), 100))
		return commitErr(session, func(b *v1.PublicationBatch) {
			b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, binding)}
			b.BindingUpserts = []v1.NativeBinding{bindingOf(session.spec, binding, binding)}
			b.IdentityLinkUpserts = []v1.IdentityLink{linkOf(session.spec, binding, binding, nil)}
			b.FactUpserts = []v1.FactCandidate{fact}
			if n > 1 {
				b.SourceRetirements = []v1.SourceEpochID{v1.SourceEpochID(fmt.Sprintf("epoch:%02d", n-1))}
			}
		}, nil)
	}
	for n := 1; n <= 32; n++ {
		if err := epoch(n); err != nil {
			t.Fatalf("epoch %d: %v", n, err)
		}
	}
	held := assetSnap(t, svc, "asset:one")
	if len(held.Sources) != 32 || len(held.Retained) != 31 {
		t.Fatalf("%d sources and %d retained observations, want 32 and 31", len(held.Sources), len(held.Retained))
	}
	requireRetainedResolve(t, held, "epoch 32")

	err := epoch(33)
	var semantic *v1.Error
	if !errors.As(err, &semantic) || semantic.ID != v1.BoundsExceeded {
		t.Fatalf("epoch 33 while 32 are held: %v, want %s", err, v1.BoundsExceeded)
	}
	if after := assetSnap(t, svc, "asset:one"); after.SnapshotID != held.SnapshotID {
		t.Fatal("the refused batch changed the snapshot")
	}

	clock.advance(3 * time.Minute)
	if err := epoch(33); err != nil {
		t.Fatalf("epoch 33 after the retention: %v", err)
	}
	if after := assetSnap(t, svc, "asset:one"); len(after.Sources) != 2 {
		t.Fatalf("snapshot holds %d sources, want the retired one and the current one", len(after.Sources))
	}
}

// requireRetainedResolve checks that the binding and the source epoch of every
// retained observation are in the snapshot.
func requireRetainedResolve(t *testing.T, snapshot v1.Snapshot, at string) {
	t.Helper()
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("%s: %v", at, err)
	}
	for _, record := range snapshot.Retained {
		var binding, source bool
		for _, held := range snapshot.Bindings {
			binding = binding || held.BindingID == *record.Candidate.BindingID
		}
		for _, held := range snapshot.Sources {
			source = source || held.SourceID == *record.Candidate.Origin.SourceID && held.SourceEpochID == *record.Candidate.SourceEpochID
		}
		if !binding || !source {
			t.Fatalf("%s: retained observation of epoch %s does not resolve", at, *record.Candidate.SourceEpochID)
		}
	}
}

func TestHostRefusesALateBatchOfARemovedEpoch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	device := &growthDevice{clock: newTestClock()}
	rt := startGrowth(ctx, t, device, t.TempDir())
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	late := device.session(t, 0)
	first := growthSnapshot(t, rt).Sources[0].SourceEpochID
	restartGrowth(ctx, t, rt, "restart")
	before := growthSnapshot(t, rt)
	for _, source := range before.Sources {
		if source.SourceEpochID == first {
			t.Fatal("the first epoch is still in the snapshot")
		}
	}
	err := device.publish(ctx, late, 1, 0)
	var semantic *v1.Error
	if !errors.As(err, &semantic) || semantic.ID != v1.StaleSourceEpoch {
		t.Fatalf("late batch of the removed epoch: %v, want %s", err, v1.StaleSourceEpoch)
	}
	if after := growthSnapshot(t, rt); after.SnapshotID != before.SnapshotID {
		t.Fatal("the refused batch changed the snapshot")
	}
}

// The kernel keeps no record of a removed epoch, so it would take a batch that
// declares it again under the current revision for a new one. The service ended
// the session and refuses it, and no later session takes the epoch's name.
func TestHostEndsARemovedEpochAndNeverReusesItsName(t *testing.T) {
	svc := openService(t, newTestClock())
	declare := func(session *Session, retired ...v1.SourceEpochID) func(*v1.PublicationBatch) {
		return func(b *v1.PublicationBatch) {
			b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "epoch")}
			b.SourceRetirements = append(b.SourceRetirements, retired...)
		}
	}
	first := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:a", "1")
	commit(t, first, declare(first), nil)
	// The second retry is current, and no first retry was ever published.
	second := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:a.retry2", "1")
	commit(t, second, declare(second, "epoch:a"), nil)
	commit(t, second, declare(second), nil)
	before := assetSnap(t, svc, "asset:one")
	if len(before.Sources) != 1 || before.Sources[0].SourceEpochID != "epoch:a.retry2" {
		t.Fatalf("snapshot holds %+v, want the second retry alone", before.Sources)
	}

	stale := func(at string, err error) {
		t.Helper()
		var semantic *v1.Error
		if !errors.As(err, &semantic) || semantic.ID != v1.StaleSourceEpoch {
			t.Fatalf("%s: %v, want %s", at, err, v1.StaleSourceEpoch)
		}
		if after := assetSnap(t, svc, "asset:one"); after.SnapshotID != before.SnapshotID {
			t.Fatalf("%s: the refused batch changed the snapshot", at)
		}
	}
	_, err := first.Begin(context.Background())
	stale("a late transaction", err)
	again := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:a", "1")
	stale("a second session of the removed epoch", commitErr(again, declare(again), nil))

	rt := &Runtime{svc: svc}
	spec := first.spec
	if got := rt.openSpec(spec).Epoch; got != "epoch:a.retry1" {
		t.Fatalf("a retry opens %s, want epoch:a.retry1", got)
	}
	if got := rt.withdrawSpec(spec).Epoch; got != "epoch:a.retry2" {
		t.Fatalf("a withdrawal reaches %s, want epoch:a.retry2", got)
	}
}

func TestHostReadsTheRetryNumberOfAnEpoch(t *testing.T) {
	for _, row := range []struct {
		epoch v1.SourceEpochID
		n     int
		named bool
	}{
		{"epoch:a", 0, true}, {"epoch:a.retry1", 1, true}, {"epoch:a.retry10", 10, true},
		{"epoch:a.retry0", 0, false}, {"epoch:a.retry01", 0, false}, {"epoch:a.retry1.retry1", 0, false},
		{"epoch:ab", 0, false}, {"epoch:b.retry1", 0, false},
	} {
		n, named := retryNumber("epoch:a", row.epoch)
		if named != row.named || named && n != row.n {
			t.Errorf("%s: retry %d, %v; want %d, %v", row.epoch, n, named, row.n, row.named)
		}
	}
}

// A retirement ends the sessions of its asset, source and epoch and no other.
func TestHostEndsOnlyTheSessionsOfARetiredEpoch(t *testing.T) {
	svc := openService(t, newTestClock())
	retired := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:a", "1")
	sibling := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:b", "1")
	peer := openPlain(t, svc, "unit.two", "asset:one", "source:two", "epoch:a", "1")
	elsewhere := openPlain(t, svc, "unit.one", "asset:two", "source:one", "epoch:a", "1")
	svc.mu.Lock()
	defer svc.mu.Unlock()
	svc.endSessionsLocked(v1.PublicationBatch{AssetID: "asset:one", SourceID: "source:one", SourceRetirements: []v1.SourceEpochID{"epoch:a"}})
	for name, row := range map[string]struct {
		session *Session
		ended   bool
	}{"the retired epoch": {retired, true}, "another epoch": {sibling, false}, "another source": {peer, false}, "another asset": {elsewhere, false}} {
		if row.session.ended != row.ended {
			t.Errorf("%s: ended = %v, want %v", name, row.session.ended, row.ended)
		}
	}
}

// A candidate without a binding holds no epoch, so it can outlive the epoch
// that stamped it. A withdrawal on a shared asset still leaves the peer's and
// reaches the instance's own.
func TestSharedAssetWithdrawalAfterAnEpochLeft(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	declared := func(session *Session) v1.FactCandidate {
		id := scopedID(session.spec, "candidate:"+string(session.spec.Instance))
		fact := keepFresh(observedFact(session.spec, id, "binding:none", "1", "32165", clock.Now(), 100))
		certification := testEvidence(id)
		certification.Kind = v1.EvidenceKindCertification
		fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
		fact.Quality.Assertion = v1.AssertionInferred
		fact.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + id), Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{certification}}
		fact.Evidence = []v1.EvidenceRef{certification}
		return fact
	}
	left := map[string]v1.CandidateID{}
	current := map[string]*Session{}
	for _, unit := range []string{"own", "peer"} {
		old := openPlain(t, svc, "unit."+unit, "asset:shared", "source:"+unit, "epoch:"+unit+":old", "1")
		fact := declared(old)
		left[unit] = fact.CandidateID
		commit(t, old, func(b *v1.PublicationBatch) {
			b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(old.spec, unit)}
			b.FactUpserts = []v1.FactCandidate{fact}
		}, nil)
		next := openPlain(t, svc, "unit."+unit, "asset:shared", "source:"+unit, "epoch:"+unit+":new", "1")
		for _, retired := range [][]v1.SourceEpochID{{old.spec.Epoch}, {}} {
			commit(t, next, func(b *v1.PublicationBatch) {
				b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(next.spec, unit)}
				b.SourceRetirements = retired
			}, nil)
		}
		current[unit] = next
	}
	if snap := assetSnap(t, svc, "asset:shared"); len(snap.Sources) != 2 {
		t.Fatalf("snapshot holds %+v, want the two current epochs", snap.Sources)
	}

	if err := (&Runtime{svc: svc}).commitWithdrawal(ctx, current["own"].spec, false); err != nil {
		t.Fatal(err)
	}
	held := map[v1.CandidateID]bool{}
	for _, envelope := range assetSnap(t, svc, "asset:shared").Facts {
		for _, candidate := range envelope.Candidates {
			held[candidate.CandidateID] = true
		}
	}
	if held[left["own"]] || !held[left["peer"]] {
		t.Fatalf("after the withdrawal the instance's own candidate is held = %v, the peer's = %v", held[left["own"]], held[left["peer"]])
	}
}

// A second restore of the same store meets records of epochs that have left the
// snapshot with their cursors, and applies none of them again.
func TestHostRestoresAStoreTwiceAfterItsEpochsLeft(t *testing.T) {
	ctx := context.Background()
	device := &growthDevice{clock: newTestClock()}
	dir := t.TempDir()
	for start := 1; start <= 3; start++ {
		rt := startGrowth(ctx, t, device, dir)
		if err := rt.Close(ctx); err != nil {
			t.Fatalf("start %d: close: %v", start, err)
		}
	}
	restored := replayGrowth(ctx, t, device, dir)
	once := growthSnapshot(t, restored)
	if err := restored.recovery.Restore(ctx, restored.control.Recovery()); err != nil {
		t.Fatal(err)
	}
	if got := growthSnapshot(t, restored); got.SnapshotID != once.SnapshotID {
		t.Fatalf("the second restore gives %+v, the first gave %+v", countGrowth(got), countGrowth(once))
	}
}
