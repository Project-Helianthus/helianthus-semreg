package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestObservedForeignVehicleNeedsPublicationAuthority(t *testing.T) {
	svc := openService(t, newTestClock())
	rt := &Runtime{svc: svc}
	openMember := func(kind driver.DriverKind, name string) *Session {
		t.Helper()
		spec := rt.specFor(life.Ref{Driver: kind, Instance: driver.InstanceKey(name)}, life.LifecycleCorrelation{Epoch: life.SourceEpoch("epoch:" + name), Generation: 1})
		session, err := svc.OpenSession(spec)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	owner, observer := openMember(testKind, "owner"), openMember("observer.test", "observer")
	store := loadStore(t, owner.id, observer.id)
	svc.BindRecovery(store)
	first, second := v1.ResourceID("vehicle.first"), v1.ResourceID("vehicle.second")
	commit(t, owner, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(owner.spec, "owner")}

		for _, vehicle := range []v1.ResourceID{first, second} {
			slot := string(vehicle)
			evidence := []v1.EvidenceRef{testEvidence(slot)}
			batch.ResourceUpserts = append(batch.ResourceUpserts, v1.Resource{
				ResourceID: vehicle, Kind: "resource.vehicle", State: v1.ResourceCurrent, Revision: "1",
				Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
				Origin: v1.OriginRef{OriginID: v1.OriginID("origin:" + slot), Kind: v1.OriginOperator, Evidence: evidence},
			})
		}
	}, nil)
	cut, err := observer.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{owner.spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Resources) != 2 {
		t.Fatalf("read of the owner's committed vehicles: %+v, %v", cut.Snapshots, err)
	}

	binding := v1.NativeBindingID("binding:peer")
	const roleDimension = "evse.dimension.coordination_peer_role"
	received := time.Unix(0, 1)
	candidate := observedFact(observer.spec, "candidate:peer", string(binding), "1", "1", received, 1)
	subject := string(first)
	candidate.Key = v1.FactKey{PackID: "helianthus.pack.evse", PackVersion: "1.0.0", FactID: "evse.coordination.peer.counter", Dimensions: []v1.Dimension{
		{ID: roleDimension, Value: v1.Value{Kind: v1.ValueSymbol, Symbol: &v1.Symbol{Namespace: roleDimension, Token: "energy_guard", Known: true}}},
		{ID: "evse.dimension.vehicle", Value: v1.Value{Kind: v1.ValueText, Text: &subject}},
	}}
	candidate.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: "1"}, Unit: "unit.one"}}
	producer := driver.NodeRef{Bridge: "bridge.test", ID: "native.observer"}
	publish := func(session *Session, priority *int32) error {
		candidate := candidate
		candidate.BindingID, candidate.Origin.BindingID = &binding, &binding
		if session.spec.Source != observer.spec.Source {
			candidate.Origin.SourceID = &session.spec.Source
			candidate.Origin.SourceEpochID = &session.spec.Epoch
			candidate.SourceEpochID = &session.spec.Epoch
		}
		var stage func(*transaction)
		if priority != nil {
			source := driver.Source{
				For:      driver.Element{Subject: driver.NodeRef{Bridge: producer.Bridge, ID: first}, Key: candidate.Key},
				Producer: producer, PathKey: "counter", Priority: *priority, Via: []driver.NodeRef{},
			}
			stage = func(tx *transaction) {
				t.Helper()
				if err := tx.DeclareSource(source); err != nil {
					t.Fatal(err)
				}
				if err := tx.StageSample(driver.Sample{From: source, Candidate: candidate}); err != nil {
					t.Fatal(err)
				}
			}
		}
		return commitErr(session, func(batch *v1.PublicationBatch) {
			batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "peer")}
			batch.BindingUpserts = []v1.NativeBinding{bindingOf(session.spec, string(binding), "peer")}
			batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(session.spec, string(binding), "peer", &first)}
			batch.FactUpserts = []v1.FactCandidate{candidate}
		}, stage)
	}
	err = publish(observer, nil)
	if err == nil {
		t.Fatal("reading a committed foreign vehicle conferred observation authority")
	}
	t.Logf("foreign publisher refused: %v", err)

	ownerRef := life.Ref{Driver: owner.spec.Driver, Instance: owner.spec.Instance}
	observerRef := life.Ref{Driver: observer.spec.Driver, Instance: observer.spec.Instance}
	rt.byID = map[life.InstanceID]life.PlannedInstance{ownerRef.ID(): {}, observerRef.ID(): {}}
	if err := rt.setObservationGrants([]ObservationGrant{{
		Owner: ownerRef, Observer: observerRef, Resource: first, Keys: []v1.FactKey{candidate.Key}, Priority: 17, Freshness: candidate.FreshnessPolicy,
	}}); err != nil {
		t.Fatal(err)
	}
	port := &hostSession{observations: &hostObservations{primary: observer, producer: producer, rt: rt}}
	if _, err := port.OpenObservation(second); err == nil {
		t.Fatal("opening the ungranted second vehicle observation succeeded")
	}
	publication, err := port.OpenObservation(first)
	if err != nil {
		t.Fatal(err)
	}
	if publication.Priority() != 17 {
		t.Fatalf("installed priority %d, want 17", publication.Priority())
	}
	sameHome := publication.(*hostObservationPublication).session
	authority := sameHome.observation
	if ownerAfterOpen := svc.ownerOf[owner.spec.Asset]; ownerAfterOpen != owner.id {
		t.Fatalf("opening an observer replaced the asset owner with %s", ownerAfterOpen)
	}
	if err := publish(sameHome, nil); err == nil {
		t.Fatal("observation without its scoped sample was admitted")
	}
	badPriority := publication.Priority() + 1
	if err := publish(sameHome, &badPriority); err == nil {
		t.Fatal("observer changed the assigned source priority")
	}
	priority := publication.Priority()
	if err := publish(sameHome, &priority); err != nil {
		t.Fatalf("the kernel refused a second qualified source on the home asset: %v", err)
	}
	cut, err = observer.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{owner.spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Resources) != 2 || len(cut.Snapshots[0].Facts) != 1 {
		t.Fatalf("home asset snapshot: %v, %v", cut.Snapshots, err)
	}
	if ownerAfterCommit := svc.ownerOf[owner.spec.Asset]; ownerAfterCommit != owner.id {
		t.Fatalf("publishing an observation replaced the asset owner with %s", ownerAfterCommit)
	}
	got := cut.Snapshots[0].Facts[0]
	if got.Key.FactID != candidate.Key.FactID || len(got.Candidates) != 1 || got.Candidates[0].Origin.SourceID == nil ||
		*got.Candidates[0].Origin.SourceID != sameHome.spec.Source {
		t.Fatalf("home asset lost observer evidence: %+v", got)
	}
	restored := openService(t, newTestClock())
	restoreStore := loadStore(t, owner.id, observer.id)
	recovery := restored.BindRecovery(restoreStore)
	recovery.note(owner.spec)
	recovery.note(observer.spec)
	if err := recovery.Restore(context.Background(), store.Recovery()); err != nil {
		t.Fatalf("restore correctly stamped observations: %v", err)
	}
	if got := restored.ownerOf[owner.spec.Asset]; got != owner.id {
		t.Fatalf("replayed observer replaced the asset owner with %s", got)
	}
	reopened := &Runtime{svc: restored}
	if err := reopened.retireObservations(context.Background(), func(SessionSpec) bool { return true }); err != nil {
		t.Fatalf("fence replayed observer evidence: %v", err)
	}
	reopenedCut, err := restored.Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{owner.spec.Asset}})
	if err != nil || len(reopenedCut.Snapshots) != 1 || len(reopenedCut.Snapshots[0].Resources) != 2 || len(reopenedCut.Snapshots[0].Facts) != 0 {
		t.Fatalf("reopen retained published observations from an ended generation: %+v, %v", reopenedCut.Snapshots, err)
	}
	wrong := candidate
	wrong.Key.Dimensions = append([]v1.Dimension(nil), candidate.Key.Dimensions...)
	wrongSubject := string(second)
	wrong.Key.Dimensions[1].Value.Text = &wrongSubject
	if err := authority.admits(stagedCommit{batch: v1.PublicationBatch{FactUpserts: []v1.FactCandidate{wrong}}}); err == nil {
		t.Fatal("grant admitted a fact about the second vehicle")
	}
	if err := authority.admits(stagedCommit{batch: v1.PublicationBatch{ResourceUpserts: cut.Snapshots[0].Resources}}); err == nil {
		t.Fatal("grant admitted resource mutation")
	}
	commit(t, owner, func(batch *v1.PublicationBatch) {
		batch.SourceRetirements = []v1.SourceEpochID{owner.spec.Epoch}
	}, nil)
	owner.Fence()
	if err := publish(sameHome, &priority); err == nil {
		t.Fatal("an observer committed after the owner generation was fenced")
	}
	if err := rt.retireMemberObservations(context.Background(), owner.spec); err != nil {
		t.Fatalf("retire ended home generation: %v", err)
	}
	successorSpec := owner.spec
	successorSpec.Epoch, successorSpec.Generation = "epoch:successor", "2"
	successor, err := svc.OpenSession(successorSpec)
	if err != nil {
		t.Fatal(err)
	}
	commit(t, successor, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(successor.spec, "successor")}
	}, nil)
	newPublication, err := port.OpenObservation(first)
	if err != nil {
		t.Fatal(err)
	}
	newHome := newPublication.(*hostObservationPublication).session
	if newHome.spec.Source == sameHome.spec.Source {
		t.Fatal("successor reused the retired observation source")
	}
	binding = "binding:successor-peer"
	if err := publish(newHome, &priority); err != nil {
		t.Fatalf("healthy observer could not use replacement owner: %v", err)
	}
	observer.Fence()
	if err := publish(newHome, &priority); err == nil {
		t.Fatal("an already opened observation survived its primary session fence")
	}
	if err := rt.retireMemberObservations(context.Background(), observer.spec); err != nil {
		t.Fatalf("retire observed facts: %v", err)
	}
	cut, err = observer.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{owner.spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Resources) != 2 || len(cut.Snapshots[0].Facts) != 0 {
		t.Fatalf("observer retirement changed the owners resources: %+v, %v", cut.Snapshots, err)
	}
	owner.Fence()
	if err := publish(sameHome, &priority); err == nil {
		t.Fatal("an observer committed after the owner generation was fenced")
	}
}
