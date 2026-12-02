package runtime

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestRecoveryKeepsAcceptedFactsAcrossReducedReservation(t *testing.T) {
	clock := newTestClock()
	ctx := context.Background()
	store, err := life.OpenFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		store.Release()
	})
	registerIDs(t, store, false, instanceOf("unit.retention"))
	origin := retainedService(t, clock, 2)
	origin.BindRecovery(store)
	writer := retainedSession(t, origin)
	first := observedFact(writer.spec, "candidate:first", "binding:retention", "1", "30165", clock.Now(), 100)
	second := observedFact(writer.spec, "candidate:second", "binding:retention", "1", "31165", clock.Now(), 100)
	second.Key.FactID = "thermal.readback.other"
	commit(t, writer, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(writer.spec, "registry:retention")}
		batch.BindingUpserts = []v1.NativeBinding{bindingOf(writer.spec, "binding:retention", "native:retention")}
		batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(writer.spec, "binding:retention", "qualification:retention", nil)}
		batch.FactUpserts = []v1.FactCandidate{first, second}
	}, nil)

	restored := retainedService(t, clock, 1)
	session := retainedSession(t, restored)
	if err := restored.BindRecovery(store).Restore(ctx, store.Recovery()); err != nil {
		t.Fatalf("restore trusted journal: %v", err)
	}
	kernel := restored.kernels[session.spec.Asset]
	capacity, err := kernel.RetainedCapacity()
	if err != nil || capacity.CurrentObserved != 2 || !capacity.RecoveryBlocked {
		t.Fatalf("restored capacity: %+v (%v)", capacity, err)
	}
	err = commitErr(session, func(batch *v1.PublicationBatch) {}, nil)
	if v1.ErrorIdentifier(err) != v1.BoundsExceeded {
		t.Fatalf("live admission under reduced reservation: %v", err)
	}
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.FactWithdrawals = []v1.CandidateID{first.CandidateID}
	}, nil)
	capacity, err = kernel.RetainedCapacity()
	if err != nil || capacity.CurrentObserved != 1 || capacity.RecoveryBlocked {
		t.Fatalf("recovered capacity: %+v (%v)", capacity, err)
	}
}

func retainedService(t *testing.T, clock *testClock, capacity int) *Service {
	t.Helper()
	service, err := NewCutService(Options{
		Incarnation: "incarnation.test", Clock: clock,
		EvaluateMonotonic:           v1.MonotonicPoint{ClockEpochID: "clock.epoch.test", Nanoseconds: "1000"},
		RetainedObservationCapacity: capacity,
	})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func retainedSession(t *testing.T, service *Service) *Session {
	t.Helper()
	return openPlain(t, service, "unit.retention", "asset:retention", "source:retention", "epoch:retention", "1")
}
