package runtime

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const sharedTestAsset v1.AssetID = "asset:shared"

// openSharedBinders starts two instances that name one asset. Each publishes an
// observed fact and a fact derived from it, which has no binding.
func openSharedBinders(t *testing.T) (*Runtime, life.Ref, life.Ref) {
	t.Helper()
	ctx := context.Background()
	one, two := life.Ref{Driver: binderKind, Instance: "binder.one"}, life.Ref{Driver: binderKind, Instance: "binder.two"}
	var instances []life.InstanceConfig
	for _, ref := range []life.Ref{one, two} {
		instances = append(instances, life.InstanceConfig{Driver: ref.Driver, Instance: ref.Instance, Enabled: true,
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true}, Asset: sharedTestAsset})
	}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.test", Bridge: "bridge.test", StateDir: t.TempDir(), Clock: newTestClock(), Instances: instances,
	}, HostOptions{}, binderFactory{derived: true, supplier: "configuration"})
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
	for _, ref := range []life.Ref{one, two} {
		if status, err := rt.Snapshot(ref); err != nil || status.ObservedState != life.ObservedRunning {
			t.Fatalf("%s status = %+v, %v", ref, status, err)
		}
	}
	return rt, one, two
}

// candidateSources counts the current candidates of the shared asset by the
// source that published them; a derived candidate counts under its input's.
func candidateSources(t *testing.T, rt *Runtime) (observed map[v1.SourceID]int, derived int) {
	t.Helper()
	observed = map[v1.SourceID]int{}
	for _, envelope := range assetSnap(t, rt.svc, sharedTestAsset).Facts {
		for _, candidate := range envelope.Candidates {
			if candidate.BindingID == nil {
				derived++
				continue
			}
			observed[*candidate.Origin.SourceID]++
		}
	}
	return observed, derived
}

func sessionOf(t *testing.T, rt *Runtime, ref life.Ref) *Session {
	t.Helper()
	rt.svc.mu.Lock()
	defer rt.svc.mu.Unlock()
	for _, session := range rt.svc.sessions {
		if session.id == ref.ID() {
			return session
		}
	}
	t.Fatalf("no session of %s", ref)
	return nil
}

func TestSharedAssetWithdrawalKeepsThePeersPublication(t *testing.T) {
	ctx := context.Background()
	rt, one, two := openSharedBinders(t)
	sourceOne, sourceTwo := sessionOf(t, rt, one).spec.Source, sessionOf(t, rt, two).spec.Source
	if observed, derived := candidateSources(t, rt); observed[sourceOne] != 1 || observed[sourceTwo] != 1 || derived != 2 {
		t.Fatalf("published %v and %d derived candidates", observed, derived)
	}

	// The peer commits between the withdrawal's preparation and its commit, so
	// the withdrawal names a revision the peer has overtaken.
	peer := sessionOf(t, rt, two)
	overtaken := false
	rt.recovery.beforeApply = func() {
		if overtaken {
			return
		}
		overtaken = true
		batch, err := peer.Prepare(func(b *v1.PublicationBatch) {
			for _, envelope := range assetSnap(t, rt.svc, sharedTestAsset).Facts {
				for _, candidate := range envelope.Candidates {
					if candidate.BindingID == nil && candidate.Derivation.Inputs[0].SourcePaths[0].SourceID == sourceTwo {
						b.FactWithdrawals = []v1.CandidateID{candidate.CandidateID}
					}
				}
			}
		})
		if err != nil {
			t.Error(err)
			return
		}
		if err := rt.svc.apply(ctx, peer, stagedCommit{batch: batch}, livePublication); err != nil {
			t.Error(err)
		}
	}

	status, err := rt.Snapshot(one)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.pub.Withdraw(ctx, life.LifecycleCorrelation{InstanceID: one.ID(), Epoch: status.Epoch, Generation: status.Generation}); err != nil {
		t.Fatalf("withdrawal overtaken by the peer: %v", err)
	}
	if !overtaken {
		t.Fatal("the peer did not commit during the withdrawal")
	}
	observed, derived := candidateSources(t, rt)
	if observed[sourceOne] != 0 || observed[sourceTwo] != 1 || derived != 0 {
		t.Fatalf("after the withdrawal %v and %d derived candidates", observed, derived)
	}
	rt.svc.mu.Lock()
	defer rt.svc.mu.Unlock()
	var stopped, running int
	for key, declared := range rt.svc.declared {
		if rt.svc.stopped[key] {
			stopped++
		} else {
			running++
		}
		peerRoot := peer.sources[0].Producer
		if rt.svc.stopped[key] == (declared.Producer == peerRoot) {
			t.Fatalf("declaration of %s stopped = %v", declared.Producer.ID, rt.svc.stopped[key])
		}
	}
	if stopped != 1 || running != 1 {
		t.Fatalf("%d stopped and %d running declarations", stopped, running)
	}
}

// A candidate without a binding stays with the source whose epoch stamped it.
func TestSharedAssetKeepsThePeersUnboundCandidate(t *testing.T) {
	ctx := context.Background()
	rt, one, two := openSharedBinders(t)
	sourceOne, sourceTwo := sessionOf(t, rt, one).spec.Source, sessionOf(t, rt, two).spec.Source
	status, err := rt.Snapshot(one)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.pub.Withdraw(ctx, life.LifecycleCorrelation{InstanceID: one.ID(), Epoch: status.Epoch, Generation: status.Generation}); err != nil {
		t.Fatal(err)
	}
	observed, derived := candidateSources(t, rt)
	if observed[sourceOne] != 0 || observed[sourceTwo] != 1 || derived != 1 {
		t.Fatalf("after the withdrawal %v and %d derived candidates", observed, derived)
	}
}

// An observation source publishes under its observer's epoch. Stopping the
// observer still withdraws its own declared fact, which has no binding, and
// keeps the peer's.
func TestSharedAssetObserverWithdrawsItsDeclaredFact(t *testing.T) {
	ctx := context.Background()
	rt, one, two := openSharedBinders(t)
	publish := func(session *Session, batch v1.PublicationBatch) {
		t.Helper()
		tx, err := (&hostPublisher{session: session, rt: rt}).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Stage(batch); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	name := "resource:test"
	evidence := []v1.EvidenceRef{testEvidence("test resource")}
	declare := func(ref life.Ref, id string) v1.CandidateID {
		t.Helper()
		session := sessionOf(t, rt, ref)
		fact := keepFresh(observedFact(session.spec, id, "binding:test", "1", "32165", newTestClock().Now(), 100))
		fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.dhw", Value: v1.Value{Kind: v1.ValueText, Text: textPointer(name)}}}
		certification := testEvidence(id)
		certification.Kind = v1.EvidenceKindCertification
		fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
		fact.Quality.Assertion = v1.AssertionInferred
		fact.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + id), Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{certification}}
		fact.Evidence = []v1.EvidenceRef{certification}
		publish(session, v1.PublicationBatch{
			FactUpserts: []v1.FactCandidate{fact},
			ResourceUpserts: []v1.Resource{{
				ResourceID: v1.ResourceID(name), Kind: "resource.domestic_hot_water", State: v1.ResourceCurrent, Revision: "1",
				Anchor: v1.ResourceAnchor{Class: v1.AnchorFunction, Basis: v1.AnchorOperatorSlot, Slot: &name, Evidence: evidence},
				Origin: v1.OriginRef{OriginID: "origin:test:dhw", Kind: v1.OriginOperator, Evidence: evidence},
			}},
		})
		return v1.CandidateID(scopedID(session.spec, id))
	}
	own, peers := declare(one, "candidate:declared:one"), declare(two, "candidate:declared:two")

	spec := sessionOf(t, rt, one).spec
	spec.Source = "source:observation:binder"
	observation, err := rt.svc.OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	publish(observation, v1.PublicationBatch{SourceUpserts: []v1.SourceDescriptor{descriptorOf(spec, "observation")}})

	status, err := rt.Snapshot(one)
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.pub.Withdraw(ctx, life.LifecycleCorrelation{InstanceID: one.ID(), Epoch: status.Epoch, Generation: status.Generation}); err != nil {
		t.Fatal(err)
	}
	held := map[v1.CandidateID]bool{}
	for _, envelope := range assetSnap(t, rt.svc, sharedTestAsset).Facts {
		for _, candidate := range envelope.Candidates {
			held[candidate.CandidateID] = true
		}
	}
	if held[own] || !held[peers] {
		t.Fatalf("after the withdrawal the observer's declared fact is held = %v, the peer's = %v", held[own], held[peers])
	}
}

func TestSharedAssetStopKeepsThePeersObservation(t *testing.T) {
	ctx := context.Background()
	svc := openService(t, newTestClock())
	rt := &Runtime{svc: svc}
	owner := openPlain(t, svc, "unit.owner", string(sharedTestAsset), "source:owner", "epoch:owner", "1")
	peer := openPlain(t, svc, "unit.peer", string(sharedTestAsset), "source:peer", "epoch:peer", "1")
	spec := owner.spec
	spec.Driver, spec.Instance, spec.Source = "observer.test", "observer", "source:observation"
	if _, err := svc.openSession(spec, &observationAuthority{owner: owner.id, ownerSource: owner.spec.Source}); err != nil {
		t.Fatal(err)
	}
	svc.observedScopes = map[observationScope]SessionSpec{observationScopeOf(spec): spec}
	retired := func() bool {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		return svc.fencedGen[fenceKey(spec.Source, spec.Epoch, spec.Generation)]
	}
	if err := rt.retireMemberObservations(ctx, peer.spec); err != nil || retired() {
		t.Fatalf("stopping the peer retired the owner's observation: %v", err)
	}
	if err := rt.retireMemberObservations(ctx, owner.spec); err != nil || !retired() {
		t.Fatalf("stopping the owner kept its observation: %v", err)
	}
}

func TestOnlyASupersededAssetIsNotRestored(t *testing.T) {
	moved, stays, removed := instanceOf("unit.moved"), instanceOf("unit.stays"), instanceOf("unit.removed")
	record := func(owner life.InstanceID, asset v1.AssetID, delegated bool, position uint64) replayItem {
		return replayItem{owner: owner, record: journalRecord{Instance: owner, Asset: asset, Delegated: delegated, Position: position}}
	}
	recovery := &Recovery{assets: map[life.InstanceID]v1.AssetID{moved: "asset:new", stays: "asset:kept"}}
	items := []replayItem{
		record(moved, "asset:old", false, 7),     // superseded
		record(stays, "asset:old", true, 9),      // an observation on a superseded asset leaves with it
		record(moved, "asset:new", false, 1),     // the asset now configured
		record(moved, "asset:kept", false, 2),    // the instance moved off an asset another still names
		record(stays, "asset:foreign", true, 3),  // an observation alone supersedes nothing
		record(removed, "asset:other", false, 4), // the instance is not planned
	}
	kept, passed := recovery.dropSuperseded(items)
	var positions []uint64
	for _, item := range kept {
		positions = append(positions, item.record.Position)
	}
	if !slices.Equal(positions, []uint64{1, 3, 4}) || passed != 9 {
		t.Fatalf("kept %v, passed %d", positions, passed)
	}
}

// A commit after a restore is ordered after the stored records that were not
// replayed, so a later restore replays them in commit order.
func TestCommitsAreOrderedAfterTheRecordsNotRestored(t *testing.T) {
	owner := instanceOf("unit.moved")
	raw, err := appendRecord(nil, journalRecord{Instance: owner, Asset: "asset:old", Outcome: "accepted", Applied: true, Position: 9})
	if err != nil {
		t.Fatal(err)
	}
	svc := openService(t, newTestClock())
	recovery := svc.BindRecovery(life.NewMemoryStore())
	recovery.assets = map[life.InstanceID]v1.AssetID{owner: "asset:new"}
	if err := recovery.Restore(context.Background(), &life.RecoveryMaterial{Payload: raw}); err != nil {
		t.Fatal(err)
	}
	if position := svc.positionUnsafe(); position != 9 {
		t.Fatalf("commit position after the restore = %d, want 9", position)
	}
}

// copyState copies a running host's state directory, which is what a process
// that ended without closing leaves behind.
func copyState(t *testing.T, from, to string) {
	t.Helper()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(to, relative), 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, relative), data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An instance that moves off an asset another instance still names, and two
// instances that swap their assets, hold their resources under the new asset
// only, and every instance's publication stays readable over later restarts.
func TestMovingOffAnAssetLeavesNoResourceBehind(t *testing.T) {
	const other v1.AssetID = "asset:other"
	const one, two = "binder.one", "binder.two"
	for _, ending := range []string{"clean close", "crash"} {
		t.Run(ending, func(t *testing.T) {
			ctx := context.Background()
			dir, clock := t.TempDir(), newTestClock()
			var previous *Runtime
			for step, assets := range [][2]v1.AssetID{
				{sharedTestAsset, sharedTestAsset},
				{sharedTestAsset, other}, // two moves away
				{sharedTestAsset, other},
				{other, sharedTestAsset}, // the names are swapped
				{other, sharedTestAsset},
				{sharedTestAsset, sharedTestAsset}, // shared again
				{sharedTestAsset, sharedTestAsset},
			} {
				if previous != nil {
					if ending == "crash" {
						image := t.TempDir()
						copyState(t, dir, image)
						dir = image
					} else if err := previous.Close(ctx); err != nil {
						t.Fatal(err)
					}
				}
				var instances []life.InstanceConfig
				for i, key := range []driver.InstanceKey{one, two} {
					instances = append(instances, life.InstanceConfig{Driver: binderKind, Instance: key, Enabled: true,
						Config: driver.Config{Instance: string(key), Enabled: true}, Asset: assets[i]})
				}
				rt, err := OpenHost(ctx, life.Installation{
					Key: "installation.test", Bridge: "bridge.test", StateDir: dir, Clock: clock, Instances: instances,
				}, HostOptions{}, binderFactory{ownZone: true, supplier: "configuration"})
				if err != nil {
					t.Fatal(err)
				}
				previous = rt
				t.Cleanup(func() { _ = rt.Close(ctx) })
				if err := rt.Start(ctx); err != nil {
					t.Fatalf("step %d: %v", step, err)
				}
				if err := rt.WaitInitial(ctx); err != nil {
					t.Fatalf("step %d: %v", step, err)
				}
				view, err := rt.svc.CaptureView(ctx, driver.Filter{})
				if err != nil || len(view.Omissions) != 0 {
					t.Fatalf("step %d: omissions %+v, %v", step, view.Omissions, err)
				}
				held := map[v1.ResourceID][]v1.AssetID{}
				facts := map[v1.AssetID]int{}
				for _, snapshot := range view.Members {
					for _, resource := range snapshot.Resources {
						if resource.State == v1.ResourceCurrent {
							held[resource.ResourceID] = append(held[resource.ResourceID], snapshot.AssetID)
						}
					}
					for _, envelope := range snapshot.Facts {
						facts[snapshot.AssetID] += len(envelope.Candidates)
					}
				}
				want := map[v1.AssetID]int{}
				for i, key := range []string{one, two} {
					ref := life.Ref{Driver: binderKind, Instance: driver.InstanceKey(key)}
					if status, err := rt.Snapshot(ref); err != nil || status.ObservedState != life.ObservedRunning {
						t.Fatalf("step %d: %s status = %+v, %v", step, ref, status, err)
					}
					zone := v1.ResourceID("resource:zone:binder:" + key)
					if !slices.Equal(held[zone], []v1.AssetID{assets[i]}) {
						t.Fatalf("step %d: %s is current under %v, want %s", step, zone, held[zone], assets[i])
					}
					want[assets[i]]++
				}
				for _, asset := range []v1.AssetID{sharedTestAsset, other} {
					if facts[asset] != want[asset] {
						t.Fatalf("step %d: %d facts under %s, want %d", step, facts[asset], asset, want[asset])
					}
				}
			}
		})
	}
}

// An observation of what an instance took with it to another asset has nothing
// left to observe there; its stored record fails no restore.
func TestObservationOfAMovedInstanceFailsNoRestore(t *testing.T) {
	moved, observer := instanceOf("unit.moved"), instanceOf("unit.observer")
	record := func(owner life.InstanceID, delegated bool) journalRecord {
		return journalRecord{Instance: owner, Asset: sharedTestAsset, Delegated: delegated, Outcome: "accepted", Applied: true, Position: 1,
			Batch: v1.PublicationBatch{AssetID: sharedTestAsset}}
	}
	raw, err := appendRecord(nil, record(moved, false))
	if err != nil {
		t.Fatal(err)
	}
	// The observation's record is refused by the publisher, as one naming a
	// resource that left the asset is.
	if raw, err = appendRecord(raw, record(observer, true)); err != nil {
		t.Fatal(err)
	}
	recovery := openService(t, newTestClock()).BindRecovery(life.NewMemoryStore())
	recovery.assets = map[life.InstanceID]v1.AssetID{moved: "asset:new", observer: sharedTestAsset}
	if err := recovery.Restore(context.Background(), &life.RecoveryMaterial{Payload: raw}); err != nil {
		t.Fatal(err)
	}
}
