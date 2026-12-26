package runtime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	ownedHomeA  v1.AssetID  = "asset:owned-a"
	ownedHomeB  v1.AssetID  = "asset:owned-b"
	ownedSource v1.SourceID = "source:persisted"
	ownedPeer   v1.SourceID = "source:peer"
)

func ownedOptions() HostOptions {
	return HostOptions{HostPublicationGrants: []HostPublicationGrant{
		{Source: ownedSource, Assets: []v1.AssetID{ownedHomeA, ownedHomeB}},
		{Source: ownedPeer, Assets: []v1.AssetID{ownedHomeA}},
	}}
}

func openOwnedRuntime(t *testing.T, state string, options HostOptions) *Runtime {
	t.Helper()
	ctx := context.Background()
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: newTestClock(),
	}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return rt
}

func openOwned(t *testing.T, rt *Runtime, source v1.SourceID) *OwnedPublication {
	t.Helper()
	p, err := rt.OpenOwnedPublication(context.Background(), source)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func ownedVehicle(asset v1.AssetID, source v1.SourceID, name string) v1.PublicationBatch {
	slot := name
	evidence := []v1.EvidenceRef{testEvidence(name)}
	return v1.PublicationBatch{
		AssetID: asset, SourceID: source,
		SourceUpserts: []v1.SourceDescriptor{descriptorOf(SessionSpec{Source: source}, "owned")},
		ResourceUpserts: []v1.Resource{{
			ResourceID: v1.ResourceID(name), Kind: "resource.vehicle", State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
			Origin: v1.OriginRef{OriginID: v1.OriginID("origin:" + name), Kind: v1.OriginOperator, Evidence: evidence},
		}},
	}
}

func TestOwnedPublicationRejectsForeignIdentity(t *testing.T) {
	ctx := context.Background()
	rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
	p, peer := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedPeer)
	first := ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned")
	if err := p.Publish(ctx, first); err != nil {
		t.Fatal(err)
	}
	other := ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer")
	if err := peer.Publish(ctx, other); err != nil {
		t.Fatal(err)
	}
	capture := func() driver.SemanticCut {
		t.Helper()
		cut, err := rt.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{Assets: []v1.AssetID{ownedHomeA}})
		if err != nil {
			t.Fatal(err)
		}
		return cut
	}
	before := capture()
	wrongRecord := ownedVehicle(ownedHomeA, ownedSource, "vehicle.own-third")
	wrongRecord.SourceUpserts[0].SourceID = ownedPeer
	callerEpoch := ownedVehicle(ownedHomeA, ownedSource, "vehicle.own-third")
	callerEpoch.SourceEpochID = "epoch:caller"
	callerGeneration := ownedVehicle(ownedHomeA, ownedSource, "vehicle.own-third")
	callerGeneration.DriverGeneration = "7"
	mixed := ownedVehicle(ownedHomeA, ownedSource, "vehicle.a-new")
	mixed.ResourceUpserts = append(mixed.ResourceUpserts, other.ResourceUpserts...)
	unknownKind := ownedVehicle(ownedHomeA, ownedSource, "vehicle.unknown")
	unknownKind.ResourceUpserts[0].Kind = "resource.missing"
	for _, tc := range []struct {
		name  string
		batch v1.PublicationBatch
		want  v1.ErrorID
	}{
		{"ungranted home", ownedVehicle("asset:foreign", ownedSource, "vehicle.owned"), v1.InvalidValue},
		{"foreign source", ownedVehicle(ownedHomeA, ownedPeer, "vehicle.third"), v1.InvalidValue},
		{"foreign source record", wrongRecord, v1.InvalidValue},
		{"caller epoch", callerEpoch, v1.StaleDriverGeneration},
		{"caller generation", callerGeneration, v1.StaleDriverGeneration},
		{"mixed owned and foreign identities", mixed, v1.DuplicateIdentity},
		{"unknown resource kind", unknownKind, v1.MembershipMissing},
		{"occupied resource in home", ownedVehicle(ownedHomeA, ownedSource, "vehicle.peer"), v1.DuplicateIdentity},
		{"same identity in second home", ownedVehicle(ownedHomeB, ownedSource, "vehicle.owned"), v1.DuplicateIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.Publish(ctx, tc.batch); v1.ErrorIdentifier(err) != tc.want {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
			if after := capture(); !reflect.DeepEqual(before.Ref, after.Ref) {
				t.Fatalf("refusal changed the cut: %v -> %v", before.Ref.Members, after.Ref.Members)
			}
		})
	}
	replacement := openOwned(t, rt, ownedSource)
	if err := p.Publish(ctx, first); v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
		t.Fatalf("replaced handle: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := replacement.Withdraw(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled withdrawal: %v", err)
	}
	if err := replacement.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replacement.Publish(ctx, first); v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
		t.Fatalf("withdrawn handle: %v", err)
	}
	after := capture()
	if len(after.Snapshots) != 1 || len(after.Snapshots[0].Resources) != 2 {
		t.Fatalf("unexpected cut after withdrawal: %+v", after.Snapshots)
	}
	for i, want := range []v1.ResourceState{v1.ResourceWithdrawn, v1.ResourceCurrent} {
		if got := after.Snapshots[0].Resources[i].State; got != want {
			t.Fatalf("resource %d: %s, want %s", i, got, want)
		}
	}
}

func TestOwnedPublicationConcurrentCaptureReplacementAndCancellation(t *testing.T) {
	ctx := context.Background()
	rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
	p := openOwned(t, rt, ownedSource)
	first := ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned")
	if err := p.Publish(ctx, first); err != nil {
		t.Fatal(err)
	}
	second := ownedVehicle(ownedHomeB, ownedSource, "vehicle.other-home")
	if err := p.Publish(ctx, second); err != nil {
		t.Fatal(err)
	}

	entered, proceed := make(chan struct{}), make(chan struct{})
	rt.recovery.beforeApply = func() {
		close(entered)
		<-proceed
	}
	cancelled, cancel := context.WithCancel(ctx)
	inFlight := make(chan error, 1)
	go func() { inFlight <- p.Publish(cancelled, first) }()
	select {
	case <-entered:
	case err := <-inFlight:
		cancel()
		t.Fatalf("publication did not reach apply: %v", err)
	}
	cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	replaced := make(chan *OwnedPublication, 1)
	go func() {
		defer wg.Done()
		next, err := rt.OpenOwnedPublication(ctx, ownedSource)
		if err != nil {
			t.Error(err)
		}
		replaced <- next
	}()
	go func() {
		defer wg.Done()
		cut, err := rt.Cut(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		defer cut.Close()
		if len(cut.Ref.Members) != 3 {
			t.Errorf("capture lost a home during replacement: %v", cut.Ref.Members)
		}
	}()
	close(proceed)
	if err := <-inFlight; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled publication returned %v", err)
	}
	wg.Wait()
	rt.recovery.beforeApply = nil

	next := <-replaced
	if next == nil {
		t.FailNow()
	}
	first.SourceUpserts = nil
	if err := next.Publish(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := p.Withdraw(ctx); v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
		t.Errorf("a replaced handle withdrew the active source: %v", err)
	}
	if err := next.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	for _, home := range []v1.AssetID{ownedHomeA, ownedHomeB} {
		snapshot := assetSnap(t, rt.svc, home)
		if len(snapshot.Sources) != 1 || snapshot.Sources[0].State != v1.SourceRetired ||
			len(snapshot.Resources) != 1 || snapshot.Resources[0].State != v1.ResourceWithdrawn {
			t.Fatalf("withdrawal missed %s", home)
		}
	}
}

func openBinderWithOwnedPublication(t *testing.T) (*Runtime, life.Ref, *OwnedPublication) {
	t.Helper()
	ctx := context.Background()
	ref := life.Ref{Driver: binderKind, Instance: "binder.one"}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: t.TempDir(), Clock: newTestClock(),
		Instances: []life.InstanceConfig{{
			Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Asset: ownedHomeA,
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true},
		}},
	}, ownedOptions(), binderFactory{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return rt, ref, openOwned(t, rt, ownedSource)
}

func TestOwnedPublicationOvertakesSingleDriverCommit(t *testing.T) {
	ctx := context.Background()
	rt, ref, owned := openBinderWithOwnedPublication(t)
	port := &hostPublisher{session: sessionOf(t, rt, ref), rt: rt}
	tx, err := port.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Abort(ctx) }()
	driverBatch := ownedVehicle(ownedHomeA, port.session.spec.Source, "vehicle.driver")
	driverBatch.SourceUpserts = nil
	if err := tx.Stage(driverBatch); err != nil {
		t.Fatal(err)
	}
	if err := owned.Publish(ctx, ownedVehicle(ownedHomeA, ownedSource, "vehicle.host-owned")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("driver commit overtaken by host publication: %v", err)
	}
	current := assetSnap(t, rt.svc, ownedHomeA)
	for _, id := range []v1.ResourceID{"vehicle.driver", "vehicle.host-owned"} {
		if !slices.ContainsFunc(current.Resources, func(r v1.Resource) bool {
			return r.ResourceID == id && r.State == v1.ResourceCurrent
		}) {
			t.Errorf("resource %s is missing from the current home", id)
		}
	}
}

func TestOwnedPublicationOvertakesSingleDriverWithdrawal(t *testing.T) {
	ctx := context.Background()
	rt, ref, owned := openBinderWithOwnedPublication(t)
	status, err := rt.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	owner := sessionOf(t, rt, ref).spec.Source
	session, current := owned.session(ownedHomeA)
	batch, err := owned.seal(ownedVehicle(ownedHomeA, ownedSource, "vehicle.host-owned"), session.spec, current)
	if err != nil {
		t.Fatal(err)
	}
	// The recovery hook runs after the driver withdrawal has been staged.
	// Apply the host batch directly because recovery holds the sequence lock.
	var applied bool
	rt.recovery.beforeApply = func() {
		if applied {
			return
		}
		applied = true
		if err := rt.svc.apply(ctx, session, stagedCommit{batch: batch}, livePublication); err != nil {
			t.Errorf("apply overtaking host batch: %v", err)
		}
	}
	defer func() { rt.recovery.beforeApply = nil }()
	if err := rt.pub.Withdraw(ctx, life.LifecycleCorrelation{InstanceID: ref.ID(), Epoch: status.Epoch, Generation: status.Generation}); err != nil {
		t.Fatalf("driver withdrawal overtaken by host publication: %v", err)
	}
	current = assetSnap(t, rt.svc, ownedHomeA)
	if !slices.ContainsFunc(current.Resources, func(r v1.Resource) bool {
		return r.ResourceID == "vehicle.host-owned" && r.State == v1.ResourceCurrent
	}) {
		t.Error("withdrawal lost the host's resource")
	}
	if slices.ContainsFunc(current.Bindings, func(b v1.NativeBinding) bool {
		return b.SourceID == owner && b.State == v1.BindingCurrent
	}) {
		t.Error("withdrawal left a current driver binding")
	}
}

func TestOwnedPublicationOvertakenByDriver(t *testing.T) {
	for _, operation := range []string{"publish", "withdraw"} {
		t.Run(operation, func(t *testing.T) {
			ctx := context.Background()
			rt, ref, owned := openBinderWithOwnedPublication(t)
			hostBatch := ownedVehicle(ownedHomeA, ownedSource, "vehicle.host-owned")
			wantHostState := v1.ResourceCurrent
			if operation == "withdraw" {
				if err := owned.Publish(ctx, hostBatch); err != nil {
					t.Fatal(err)
				}
				wantHostState = v1.ResourceWithdrawn
			}

			// Pause the host operation after sealing, before it enters recovery.
			session, current := owned.session(ownedHomeA)
			var sealed v1.PublicationBatch
			var err error
			if operation == "withdraw" {
				rt.svc.mu.Lock()
				batch := ownedWithdrawal(current, session.spec, rt.svc.ownedRecords[ownedHomeA])
				rt.svc.mu.Unlock()
				sealed, err = owned.finalize(batch, session.spec, current)
			} else {
				sealed, err = owned.seal(hostBatch, session.spec, current)
			}
			if err != nil {
				t.Fatal(err)
			}

			port := &hostPublisher{session: sessionOf(t, rt, ref), rt: rt}
			tx, err := port.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Abort(ctx) }()
			driverBatch := ownedVehicle(ownedHomeA, port.session.spec.Source, "vehicle.driver")
			driverBatch.SourceUpserts = nil
			if err := tx.Stage(driverBatch); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := owned.commit(ctx, session, sealed); err != nil {
				t.Fatalf("host %s overtaken by driver commit: %v", operation, err)
			}
			current = assetSnap(t, rt.svc, ownedHomeA)
			for id, state := range map[v1.ResourceID]v1.ResourceState{
				"vehicle.driver": v1.ResourceCurrent, "vehicle.host-owned": wantHostState,
			} {
				if !slices.ContainsFunc(current.Resources, func(r v1.Resource) bool {
					return r.ResourceID == id && r.State == state
				}) {
					t.Errorf("resource %s is missing from the home in state %s", id, state)
				}
			}
		})
	}
}

func TestOwnedPublicationLeavesDriverAuthority(t *testing.T) {
	ctx := context.Background()
	rt, _, last := openSharedBinders(t)
	member := sessionOf(t, rt, last)
	before := assetSnap(t, rt.svc, sharedTestAsset)
	rt.svc.mu.Lock()
	previousOwner := rt.svc.ownerOf[sharedTestAsset]
	rt.svc.mu.Unlock()
	if err := rt.setHostPublicationGrants([]HostPublicationGrant{
		{Source: ownedSource, Assets: []v1.AssetID{sharedTestAsset, ownedHomeB}},
	}); err != nil {
		t.Fatal(err)
	}
	owned := openOwned(t, rt, ownedSource)
	hostBatch := ownedVehicle(sharedTestAsset, ownedSource, "vehicle.host-owned")
	if err := owned.Publish(ctx, hostBatch); err != nil {
		t.Fatal(err)
	}
	rt.svc.mu.Lock()
	owner := rt.svc.ownerOf[sharedTestAsset]
	rt.svc.mu.Unlock()
	if owner != previousOwner {
		t.Fatalf("host publication replaced the observed driver owner: %s", owner)
	}
	port := &hostPublisher{session: member, rt: rt}
	publishDriver := func(batch v1.PublicationBatch) error {
		tx, err := port.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Abort(ctx)
		if err := tx.Stage(batch); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	hostBatch.AssetID = ownedHomeB
	hostBatch.SourceUpserts = nil
	if err := publishDriver(hostBatch); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("ordinary publisher took an owned identity: %v", err)
	}
	driverBatch := ownedVehicle(ownedHomeB, ownedSource, "vehicle.ordinary")
	driverBatch.SourceUpserts = nil
	if err := publishDriver(driverBatch); err != nil {
		t.Fatalf("ordinary driver could not publish to its own home: %v", err)
	}
	if _, found := rt.svc.committed(ownedHomeB); found {
		t.Fatal("ordinary publication followed the host grant into a second home")
	}
	if err := owned.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	after := assetSnap(t, rt.svc, sharedTestAsset)
	if !reflect.DeepEqual(before.Facts, after.Facts) || !reflect.DeepEqual(before.Bindings, after.Bindings) {
		t.Fatalf("withdrawal changed driver facts or bindings on %s", sharedTestAsset)
	}
}
