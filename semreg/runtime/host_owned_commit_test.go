package runtime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestOwnedCommitReplayRetentionTracksEachChangedHome(t *testing.T) {
	ctx := context.Background()
	const stableHome, otherHome v1.AssetID = "asset:owned-c", "asset:owned-d"
	options := ownedOptions()
	options.HostPublicationGrants[0].Assets = append(options.HostPublicationGrants[0].Assets, stableHome, otherHome)
	rt := openOwnedRuntime(t, t.TempDir(), options)
	rt.svc.historyBudget = 2
	clock := rt.svc.clock.(*testClock)
	owner := openOwned(t, rt, ownedSource)
	cuts := &hostCuts{svc: rt.svc}
	filter := func(assets ...v1.AssetID) driver.Filter { return driver.Filter{Assets: assets} }
	commit := func(batches ...v1.PublicationBatch) {
		t.Helper()
		staged, err := owner.Stage(ctx, batches...)
		if err != nil {
			t.Fatal(err)
		}
		if err := staged.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	add := func(home v1.AssetID, name string) v1.PublicationBatch {
		batch := ownedVehicle(home, ownedSource, name)
		batch.SourceUpserts = nil
		return batch
	}
	start := ownedHostCapture(t, ctx, rt).Cursor
	commit(
		ownedVehicle(ownedHomeA, ownedSource, "vehicle.a"),
		ownedVehicle(ownedHomeB, ownedSource, "vehicle.b"),
		ownedVehicle(stableHome, ownedSource, "vehicle.c"),
	)
	before := ownedHostCapture(t, ctx, rt)
	views := make(map[v1.AssetID]tree.CutView)
	for _, home := range []v1.AssetID{ownedHomeA, ownedHomeB, stableHome} {
		changes, replayed, err := cuts.ResumeViews(ctx, start, filter(home))
		if err != nil || changes.Resync || changes.Cursor != before.Cursor || len(replayed) != 1 {
			t.Fatalf("initial replay for %s: %d views, cursor %v, resync %v, error %v", home, len(replayed), changes.Cursor, changes.Resync, err)
		}
		views[home] = replayed[0]
	}

	clock.advance(time.Second)
	expiry := clock.Now().Add(graph.CutRetention)
	commit(add(ownedHomeA, "vehicle.a-added"), add(ownedHomeB, "vehicle.b-added"))
	assertOneOwnedStep(t, ctx, rt, before, ownedHostCapture(t, ctx, rt))
	clock.advance(time.Second)
	commit(ownedVehicle(otherHome, ownedSource, "vehicle.d"))
	t.Run("unrelated filter", func(t *testing.T) {
		resumeCtx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		changes, err := rt.svc.Resume(resumeCtx, before.Cursor, filter(stableHome, otherHome))
		if err != nil || changes.Resync || len(changes.Commits) != 1 || changes.Cursor != ownedHostCapture(t, ctx, rt).Cursor {
			t.Fatalf("unrelated filter got %d commits, cursor %v, resync %v, error %v", len(changes.Commits), changes.Cursor, changes.Resync, err)
		}
	})
	commit(add(otherHome, "vehicle.d-added"))

	checkRetention := func(t *testing.T, expired bool) {
		t.Helper()
		for home, view := range views {
			err := view.CheckRetention()
			if !expired || home == stableHome {
				if err != nil {
					t.Errorf("cut for %s must still be readable, got %v", home, err)
				}
				continue
			}
			var gone *tree.ExpiredError
			if !errors.As(err, &gone) || !gone.ExpiredAt.Equal(expiry) {
				t.Errorf("cut for %s must expire at %s, got %v", home, expiry, err)
			}
		}
	}
	clock.advance(expiry.Sub(clock.Now()) - time.Nanosecond)
	checkRetention(t, false)
	clock.advance(time.Nanosecond)
	t.Run("trimmed", func(t *testing.T) { checkRetention(t, true) })
	commit(add(otherHome, "vehicle.d-later"))
	t.Run("folded", func(t *testing.T) { checkRetention(t, true) })
}

func TestOwnedCommitUsesPublicationTimeAfterStaging(t *testing.T) {
	ctx := context.Background()
	state := t.TempDir()
	rt := openOwnedRuntime(t, state, ownedOptions())
	owner := openOwned(t, rt, ownedSource)
	before := ownedHostCapture(t, ctx, rt)
	staged, err := owner.Stage(ctx, ownedObservedRoom(rt, ownedHomeA, ownedSource, "room.owned", "29115", false))
	if err != nil {
		t.Fatal(err)
	}
	preview := staged.Snapshots()[0]
	rt.svc.clock.(*testClock).advance(time.Millisecond)
	publicationTime, err := rt.svc.liveMono()
	if err != nil {
		t.Fatal(err)
	}
	if err := staged.Commit(ctx); err != nil {
		t.Fatalf("commit after the clock advanced: %v", err)
	}
	after := ownedHostCapture(t, ctx, rt)
	if len(after.Members) != 1 || after.Members[0].EvaluateMonotonic != publicationTime ||
		after.Members[0].SnapshotID == preview.SnapshotID {
		t.Fatal("the committed snapshot did not use the commit-time evaluation point")
	}
	changes, err := rt.svc.Resume(ctx, before.Cursor, ownedFilter())
	if err != nil || changes.Resync || changes.Cursor != after.Cursor || len(changes.Commits) != 1 ||
		!reflect.DeepEqual(changes.Commits[0].Snapshots, after.Members) {
		t.Fatalf("resume did not return the committed snapshot: %v, %v", changes.Cursor, err)
	}
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	reopened := openOwnedRuntime(t, state, ownedOptions())
	if restored := ownedHostCapture(t, ctx, reopened); !reflect.DeepEqual(restored.Members, after.Members) {
		t.Fatal("restart did not recover the commit-time snapshot")
	}
}

func TestOwnedCommitInspectedStateIsPrivateAndFenced(t *testing.T) {
	ctx := context.Background()
	rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
	owner, peer := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedPeer)
	first := ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned")
	for _, tc := range []struct {
		name   string
		mutate func(*v1.PublicationBatch)
		want   v1.ErrorID
	}{
		{"home", func(b *v1.PublicationBatch) { b.AssetID = "asset:ungranted" }, v1.InvalidValue},
		{"source", func(b *v1.PublicationBatch) { b.SourceID = ownedPeer }, v1.InvalidValue},
		{"source descriptor", func(b *v1.PublicationBatch) { b.SourceUpserts[0].SourceID = ownedPeer }, v1.InvalidValue},
		{"epoch", func(b *v1.PublicationBatch) { b.SourceEpochID = "epoch:ungranted" }, v1.StaleDriverGeneration},
		{"generation", func(b *v1.PublicationBatch) { b.DriverGeneration = "7" }, v1.StaleDriverGeneration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batch := ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned")
			tc.mutate(&batch)
			if _, err := owner.Stage(ctx, batch); v1.ErrorIdentifier(err) != tc.want {
				t.Fatalf("Stage = %v, want %s", err, tc.want)
			}
		})
	}
	staged, err := owner.Stage(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	first.ResourceUpserts[0].ResourceID = "vehicle.caller-edit"
	*first.ResourceUpserts[0].Anchor.Slot = "edited by caller"
	inspected := staged.Snapshots()
	*inspected[0].Resources[0].Anchor.Slot = "edited preview"
	if got := staged.Snapshots()[0].Resources[0]; got.ResourceID != "vehicle.owned" || *got.Anchor.Slot != "vehicle.owned" {
		t.Fatalf("preview changed after caller mutation: %v", got)
	}
	owner = openOwned(t, rt, ownedSource)
	if err := staged.Commit(ctx); v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
		t.Fatalf("superseded generation committed: %v", err)
	}
	next, err := owner.Stage(ctx, ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned"))
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.Publish(ctx, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer")); err != nil {
		t.Fatal(err)
	}
	before := ownedHostCapture(t, ctx, rt)
	if err := next.Commit(ctx); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("commit over intervening publication: %v", err)
	}
	assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
	if _, err := owner.Stage(ctx, ownedVehicle(ownedHomeA, ownedSource, "vehicle.peer")); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("overwriting peer: %v", err)
	}
	remote, err := owner.Stage(ctx, ownedVehicle(ownedHomeB, ownedSource, "vehicle.later"))
	if err != nil {
		t.Fatal(err)
	}
	newPeer := ownedVehicle(ownedHomeA, ownedPeer, "vehicle.later")
	newPeer.SourceUpserts = nil
	if err := peer.Publish(ctx, newPeer); err != nil {
		t.Fatal(err)
	}
	before = ownedHostCapture(t, ctx, rt)
	if err := remote.Commit(ctx); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("missed intervening collision in an untouched home: %v", err)
	}
	assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)

	// A grant on both homes cannot withdraw a subject another source owns.
	both := openOwned(t, rt, ownedSource)
	forged := ownedVehicle(ownedHomeA, ownedSource, "vehicle.peer")
	forged.ResourceUpserts[0].State, forged.ResourceUpserts[0].Revision = v1.ResourceWithdrawn, "2"
	if _, err := both.Stage(ctx, forged, ownedVehicle(ownedHomeB, ownedSource, "vehicle.peer")); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("moving foreign subject: %v", err)
	}
	assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
}

func TestOwnedCommitRefusedObservationsStayInvisibleDuringPersistence(t *testing.T) {
	for _, mode := range []string{"first", "replacement", "extra binding"} {
		t.Run(mode, func(t *testing.T) {
			ctx, finish := context.WithTimeout(context.Background(), 10*time.Second)
			defer finish()
			rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
			owner := openOwned(t, rt, ownedSource)
			batch := ownedObservedRoom(rt, ownedHomeA, ownedSource, "room.first", "29115", false)
			if mode != "first" {
				if err := owner.Publish(ctx, batch); err != nil {
					t.Fatal(err)
				}
				if mode == "replacement" {
					fact := ownedObservedRoom(rt, ownedHomeA, ownedSource, "room.first", "29215", false).FactUpserts[0]
					fact.Revision = "2"
					batch = v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource, FactUpserts: []v1.FactCandidate{fact}}
				} else {
					batch = ownedObservedRoom(rt, ownedHomeA, ownedSource, "room.extra", "29515", false)
					batch.SourceUpserts = nil
				}
			}
			before := ownedHostCapture(t, ctx, rt)
			staged, err := owner.Stage(ctx, batch)
			if err != nil {
				t.Fatal(err)
			}
			gate := &ownedStoreGate{Store: rt.recovery.store, entered: make(chan struct{}), resume: make(chan struct{})}
			rt.recovery.store = gate
			commitCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- staged.Commit(commitCtx) }()
			select {
			case <-gate.entered:
			case err := <-result:
				t.Fatalf("commit failed before reaching store: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
			cancel()
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled commit: %v", err)
			}
			assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
		})
	}
}

func TestOwnedCommitCaptureWhilePersistenceIsPending(t *testing.T) {
	for _, exchange := range []bool{false, true} {
		name := "move"
		if exchange {
			name = "exchange"
		}
		t.Run(name, func(t *testing.T) {
			for _, canceled := range []bool{false, true} {
				name := "accepted"
				if canceled {
					name = "canceled"
				}
				t.Run(name, func(t *testing.T) {
					ctx, finish := context.WithTimeout(context.Background(), 10*time.Second)
					defer finish()
					rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
					write := stageOwnedMove(t, ctx, rt, exchange)
					before := ownedHostCapture(t, ctx, rt)
					original := rt.recovery.store
					gate := &ownedStoreGate{Store: original, entered: make(chan struct{}), resume: make(chan struct{})}
					rt.recovery.store = gate
					commitCtx, cancel := context.WithCancel(ctx)
					defer cancel()
					result := make(chan error, 1)
					go func() { result <- write.Commit(commitCtx) }()
					select {
					case <-gate.entered:
					case err := <-result:
						t.Fatalf("commit failed before reaching store: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
					assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
					if canceled {
						cancel()
						if err := <-result; !errors.Is(err, context.Canceled) {
							t.Fatalf("canceled commit: %v", err)
						}
						assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
						return
					}
					// Cancellation immediately after durable acceptance cannot
					// turn it into a refusal or leave the live host one-sided.
					gate.afterWrite = cancel
					close(gate.resume)
					if err := <-result; err != nil {
						t.Fatal(err)
					}
					after := ownedHostCapture(t, ctx, rt)
					assertOwnedMove(t, after, exchange, true)
					assertOwnedMove(t, before, exchange, false)
					assertOneOwnedStep(t, ctx, rt, before, after)
				})
			}
		})
	}
}

type ownedStoreGate struct {
	life.Store
	entered, resume chan struct{}
	afterWrite      func()
}

func (g *ownedStoreGate) CommitRecovery(ctx context.Context, material *life.RecoveryMaterial) error {
	close(g.entered)
	select {
	case <-g.resume:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := g.Store.CommitRecovery(ctx, material)
	if err == nil && g.afterWrite != nil {
		g.afterWrite()
	}
	return err
}

func TestOwnedCommitRecoverySettlesOneDecision(t *testing.T) {
	for _, mode := range []string{"refused", "readback refused", "readback accepted"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
			write := stageOwnedMove(t, ctx, rt, true)
			before := ownedHostCapture(t, ctx, rt)

			r := rt.recovery
			store := &gateStore{MemoryStore: life.NewMemoryStore()}
			registerIDs(t, store.MemoryStore, false)
			if err := store.MemoryStore.CommitRecovery(ctx, r.store.Recovery()); err != nil {
				t.Fatal(err)
			}
			r.store = store
			r.BindReadback(nil) // The test chooses the exact readback boundary.
			store.failOpen, store.fail = mode == "refused", mode != "refused"
			store.persist = mode == "readback accepted"
			err := write.Commit(ctx)
			if err == nil || errors.Is(err, ErrOwnedCommitUncertain) != (mode != "refused") {
				t.Fatalf("persistence response: %v", err)
			}
			assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
			if mode != "refused" {
				if err := write.Commit(ctx); !errors.Is(err, ErrOwnedCommitUncertain) || store.writeCount() != 1 {
					t.Fatalf("unresolved commit submitted again: %v, %d writes", err, store.writeCount())
				}
				if err := store.ResolveReadback(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := write.Commit(ctx); err == nil || store.writeCount() != 1 {
				t.Fatalf("refused commit submitted again: %v, %d writes", err, store.writeCount())
			}
			// Reopen from the durable bytes before the original runtime has
			// received its response. The whole decision must be recoverable.
			restored := openService(t, newTestClock())
			if err := restored.BindRecovery(store).Restore(ctx, store.Recovery()); err != nil {
				t.Fatal(err)
			}
			reopened, err := restored.CaptureView(ctx, ownedFilter())
			if err != nil {
				t.Fatal(err)
			}
			accepted := mode == "readback accepted"
			assertOwnedMove(t, reopened, true, accepted)
			if mode != "refused" {
				r.ReadbackResolved()
				err = write.Commit(ctx)
				if (err == nil) != accepted || errors.Is(err, ErrOwnedCommitUncertain) || store.writeCount() != 1 {
					t.Fatalf("resolved decision: %v, %d writes", err, store.writeCount())
				}
			}
			after := ownedHostCapture(t, ctx, rt)
			assertOwnedMove(t, after, true, accepted)
			if accepted {
				assertOneOwnedStep(t, ctx, rt, before, after)
				if !reflect.DeepEqual(reopened.Members, after.Members) {
					t.Fatal("restart did not recover the live committed members")
				}
			} else {
				assertOwnedView(t, after, before)
			}
		})
	}
}

func stageOwnedMove(t *testing.T, ctx context.Context, rt *Runtime, exchange bool) *OwnedCommit {
	t.Helper()
	p, peer := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedPeer)
	a := ownedObservedRoom(rt, ownedHomeA, ownedSource, "room.left", "29115", false)
	b := ownedObservedRoom(rt, ownedHomeB, ownedSource, "room.right", "29315", false)
	initial, err := p.Stage(ctx, a, b)
	if err != nil {
		t.Fatal(err)
	}
	if err := initial.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := peer.Publish(ctx, ownedObservedRoom(rt, ownedHomeA, ownedPeer, "room.peer", "29515", false)); err != nil {
		t.Fatal(err)
	}
	left := ownedObservedRoom(rt, ownedHomeB, ownedSource, "room.left", "29115", true)
	left.SourceUpserts = nil
	depart := func(b v1.PublicationBatch) v1.PublicationBatch {
		resource, link := b.ResourceUpserts[0], b.IdentityLinkUpserts[0]
		resource.State, resource.Revision = v1.ResourceWithdrawn, "2"
		link.State, link.Revision = v1.LinkWithdrawn, "2"
		return v1.PublicationBatch{
			AssetID: b.AssetID, SourceID: b.SourceID, ResourceUpserts: []v1.Resource{resource},
			IdentityLinkUpserts: []v1.IdentityLink{link}, FactWithdrawals: []v1.CandidateID{b.FactUpserts[0].CandidateID},
		}
	}
	fromA := depart(a)
	if exchange {
		right := ownedObservedRoom(rt, ownedHomeA, ownedSource, "room.right", "29315", true)
		fromA.ResourceUpserts = append(fromA.ResourceUpserts, right.ResourceUpserts...)
		fromA.BindingUpserts = right.BindingUpserts
		fromA.IdentityLinkUpserts = append(fromA.IdentityLinkUpserts, right.IdentityLinkUpserts...)
		fromA.FactUpserts = right.FactUpserts
		fromB := depart(b)
		left.ResourceUpserts = append(left.ResourceUpserts, fromB.ResourceUpserts...)
		left.IdentityLinkUpserts = append(left.IdentityLinkUpserts, fromB.IdentityLinkUpserts...)
		left.FactWithdrawals = fromB.FactWithdrawals
	}
	staged, err := p.Stage(ctx, left, fromA)
	if err != nil {
		t.Fatal(err)
	}
	return staged
}

func ownedObservedRoom(rt *Runtime, asset v1.AssetID, source v1.SourceID, room, value string, moved bool) v1.PublicationBatch {
	b := ownedVehicle(asset, source, room)
	b.ResourceUpserts[0].Kind, b.ResourceUpserts[0].Anchor.Class = "resource.room", v1.AnchorFunction
	spec := SessionSpec{Source: source, Asset: asset}
	binding, revision := "binding:"+room, "1"
	if moved {
		binding, revision = binding+":moved", "2"
	}
	fact := keepFresh(observedFact(spec, "candidate:"+room, binding, revision, value, rt.svc.clock.Now(), 100))
	fact.SourceEpochID, fact.DriverGeneration, fact.Origin.SourceEpochID = nil, nil, nil
	fact.Key = v1.FactKey{
		PackID: labPack.ID, PackVersion: labPack.Version, FactID: "thermal.room.setpoint_heating_value",
		Dimensions: []v1.Dimension{
			{ID: "thermal.dimension.heating_setpoint", Value: v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: "2"}, Unit: "unit.one"}}},
			{ID: "thermal.dimension.room", Value: v1.Value{Kind: v1.ValueText, Text: &room}},
		},
	}
	b.BindingUpserts = []v1.NativeBinding{bindingOf(spec, binding, room)}
	b.IdentityLinkUpserts = []v1.IdentityLink{linkOf(spec, binding, room, &b.ResourceUpserts[0].ResourceID)}
	b.FactUpserts = []v1.FactCandidate{fact}
	return b
}

func ownedFilter() driver.Filter {
	return driver.Filter{Assets: []v1.AssetID{ownedHomeA, ownedHomeB}}
}

func ownedHostCapture(t *testing.T, ctx context.Context, rt *Runtime) View {
	t.Helper()
	tree, err := rt.Cut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	view, err := rt.svc.CaptureView(ctx, ownedFilter())
	if err != nil {
		t.Fatal(err)
	}
	if view.Cursor != tree.Cursor().Semantic {
		t.Fatal("host capture and semantic capture disagreed on the commit position")
	}
	return view
}

func assertOwnedView(t *testing.T, got, want View) {
	t.Helper()
	if got.Cursor != want.Cursor || !reflect.DeepEqual(got.Members, want.Members) || !reflect.DeepEqual(got.Ref, want.Ref) {
		t.Fatalf("accepted view changed at %v -> %v", want.Cursor, got.Cursor)
	}
}

func assertOwnedMove(t *testing.T, view View, exchange, accepted bool) {
	t.Helper()
	actual := map[v1.ResourceID][]v1.AssetID{}
	observations := map[v1.CandidateID][]v1.AssetID{}
	values := map[v1.CandidateID]string{"candidate:room.left": "29115", "candidate:room.right": "29315", "candidate:room.peer": "29515"}
	for _, snapshot := range view.Members {
		for _, resource := range snapshot.Resources {
			if resource.State == v1.ResourceCurrent {
				actual[resource.ResourceID] = append(actual[resource.ResourceID], snapshot.AssetID)
			}
		}
		for _, envelope := range snapshot.Facts {
			for _, fact := range envelope.Candidates {
				if fact.Value == nil || fact.Value.Quantity == nil || values[fact.CandidateID] != string(fact.Value.Quantity.Number.Coefficient) {
					t.Fatalf("wrong observation %s in %s", fact.CandidateID, snapshot.AssetID)
				}
				observations[fact.CandidateID] = append(observations[fact.CandidateID], snapshot.AssetID)
			}
		}
	}
	left, right := ownedHomeA, ownedHomeB
	if accepted {
		left = ownedHomeB
		if exchange {
			right = ownedHomeA
		}
	}
	if len(actual) != 3 || !slices.Equal(actual["room.left"], []v1.AssetID{left}) ||
		!slices.Equal(actual["room.right"], []v1.AssetID{right}) || !slices.Equal(actual["room.peer"], []v1.AssetID{ownedHomeA}) {
		t.Fatalf("missing, duplicate or mixed placement: %v", actual)
	}
	if len(observations) != 3 || !slices.Equal(observations["candidate:room.left"], []v1.AssetID{left}) ||
		!slices.Equal(observations["candidate:room.right"], []v1.AssetID{right}) ||
		!slices.Equal(observations["candidate:room.peer"], []v1.AssetID{ownedHomeA}) {
		t.Fatalf("missing, duplicate or mixed observations: %v", observations)
	}
}

func assertOneOwnedStep(t *testing.T, ctx context.Context, rt *Runtime, before, after View) {
	t.Helper()
	for _, filter := range []driver.Filter{ownedFilter(), {Assets: []v1.AssetID{ownedHomeA}}, {Assets: []v1.AssetID{ownedHomeB}}} {
		changes, err := rt.svc.Resume(ctx, before.Cursor, filter)
		if err != nil || changes.Resync || changes.Cursor != after.Cursor || len(changes.Commits) != 1 {
			t.Fatalf("related commit produced extra or missing cursor steps: %v, %v", changes.Cursor, err)
		}
		if !reflect.DeepEqual(changes.Commits[0].Snapshots, filterSnaps(after.Members, filter)) {
			t.Fatal("replay and capture returned different members")
		}
	}
}
