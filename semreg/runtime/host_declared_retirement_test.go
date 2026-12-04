package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostStartSessionRetiresOnlyItsOwnDeclaredCandidate(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	factory := retirementSessionFactory{sessions: make(chan driver.Session, 1)}
	ref := life.Ref{Driver: binderKind, Instance: "binder.one"}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.test", Bridge: "bridge.test", StateDir: t.TempDir(), Clock: clock,
		Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
	}, HostOptions{}, factory)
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
	var session driver.Session
	select {
	case session = <-factory.sessions:
	default:
		t.Fatal("Instance.Start did not receive a session")
	}
	status, err := rt.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	spec := rt.specFor(ref, life.LifecycleCorrelation{Epoch: status.Epoch, Generation: status.Generation})
	makeFact := func(id string) v1.FactCandidate {
		fact := keepFresh(observedFact(spec, id, "binding:test", "1", "32165", clock.Now(), 100))
		fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.dhw", Value: v1.Value{Kind: v1.ValueText, Text: textPointer("resource:test")}}}
		cert := testEvidence(id)
		cert.Kind = v1.EvidenceKindCertification
		fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
		fact.Quality.Assertion = v1.AssertionInferred
		fact.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + id), Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{cert}}
		fact.Evidence = []v1.EvidenceRef{cert}
		return fact
	}
	begin := func(t *testing.T, p driver.Publisher) driver.PublicationTransaction {
		t.Helper()
		tx, err := p.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Abort(ctx) })
		return tx
	}
	publish := func(p driver.Publisher, spec SessionSpec, fact v1.FactCandidate, resources ...v1.Resource) v1.CandidateID {
		t.Helper()
		tx := begin(t, p)
		if err := tx.Stage(v1.PublicationBatch{
			SourceUpserts:   []v1.SourceDescriptor{descriptorOf(spec, "registry:test")},
			FactUpserts:     []v1.FactCandidate{fact},
			ResourceUpserts: resources,
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return v1.CandidateID(scopedID(spec, string(fact.CandidateID)))
	}

	// Seed a second issuer on the same asset so refusal must distinguish
	// issuers even when both exact candidates are present in the same cut.
	foreignSpec := spec
	foreignSpec.Instance = "binder.foreign"
	foreignSpec.Source, foreignSpec.Epoch = "source:foreign", "epoch:foreign"
	foreign, err := rt.svc.OpenSession(foreignSpec)
	if err != nil {
		t.Fatal(err)
	}
	foreignFact := makeFact("candidate:foreign")
	resource := "resource:test"
	evidence := []v1.EvidenceRef{testEvidence("test resource")}
	foreignID := publish(&hostPublisher{session: foreign, rt: rt}, foreignSpec, foreignFact, v1.Resource{
		ResourceID: v1.ResourceID(resource), Kind: "resource.domestic_hot_water", State: v1.ResourceCurrent, Revision: "1",
		Anchor: v1.ResourceAnchor{Class: v1.AnchorFunction, Basis: v1.AnchorOperatorSlot, Slot: &resource, Evidence: evidence},
		Origin: v1.OriginRef{OriginID: "origin:test:dhw", Kind: v1.OriginOperator, Evidence: evidence},
	})
	ownFact := makeFact("candidate:owned")
	ownID := publish(session.Publisher(), spec, ownFact)

	stageRetirement := func(t *testing.T, key v1.FactKey, id v1.CandidateID) driver.PublicationTransaction {
		t.Helper()
		tx := begin(t, session.Publisher())
		port, ok := tx.(interface {
			RetireOwnedDeclaredCandidate(v1.FactKey, v1.CandidateID) error
		})
		if !ok {
			t.Fatal("Instance.Start transaction lost declared retirement")
		}
		if err := port.RetireOwnedDeclaredCandidate(key, id); err != nil {
			t.Fatal(err)
		}
		if err := tx.Stage(v1.PublicationBatch{}); err != nil {
			t.Fatal(err)
		}
		return tx
	}

	before := assetSnap(t, rt.svc, spec.Asset)
	if factCandidate(before, ownID, ownFact.Revision) == nil || factCandidate(before, foreignID, foreignFact.Revision) == nil {
		t.Fatal("both declared candidates must be present before retirement")
	}
	pack, version, member, dimensionID, dimensionValue := ownFact.Key, ownFact.Key, ownFact.Key, ownFact.Key, ownFact.Key
	pack.PackID = "helianthus.pack.synthetic"
	version.PackVersion = "1.0.1"
	member.FactID = "thermal.measurement.air_temperature"
	dimensionID.Dimensions = []v1.Dimension{{ID: "thermal.dimension.variant", Value: ownFact.Key.Dimensions[0].Value}}
	dimensionValue.Dimensions = []v1.Dimension{{ID: ownFact.Key.Dimensions[0].ID, Value: v1.Value{Kind: v1.ValueText, Text: textPointer("resource:other")}}}
	for _, tc := range []struct {
		name string
		key  v1.FactKey
		id   v1.CandidateID
	}{
		{"different issuing instance", foreignFact.Key, foreignID},
		{"unstamped candidate ID", ownFact.Key, ownFact.CandidateID},
		{"pack ID", pack, ownID},
		{"pack version", version, ownID},
		{"fact ID", member, ownID},
		{"dimension ID", dimensionID, ownID},
		{"dimension value", dimensionValue, ownID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := stageRetirement(t, tc.key, tc.id).Commit(ctx)
			var invalid *v1.Error
			if !errors.As(err, &invalid) || invalid.ID != v1.InvalidValue || invalid.Detail != "declared retirement candidate, key or issuing owner" {
				t.Fatalf("retirement refusal = %v", err)
			}
			if got := assetSnap(t, rt.svc, spec.Asset); got.SnapshotID != before.SnapshotID {
				t.Fatal("refused retirement changed the asset snapshot")
			}
		})
	}
	if err := stageRetirement(t, ownFact.Key, ownID).Abort(ctx); err != nil {
		t.Fatal(err)
	}
	if got := assetSnap(t, rt.svc, spec.Asset); got.SnapshotID != before.SnapshotID {
		t.Fatal("aborted retirement changed the asset snapshot")
	}
	if err := stageRetirement(t, ownFact.Key, ownID).Commit(ctx); err != nil {
		t.Fatal(err)
	}
	after := assetSnap(t, rt.svc, spec.Asset)
	if !candidateGone(before, after, ownID, ownFact.Revision) || factCandidate(after, foreignID, foreignFact.Revision) == nil {
		t.Fatal("commit must remove the owned candidate and preserve the other issuer's candidate")
	}
}

type retirementSessionFactory struct {
	binderFactory
	sessions chan driver.Session
}

func (f retirementSessionFactory) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return &retirementSessionInstance{sessions: f.sessions}, nil
}

type retirementSessionInstance struct {
	binderInstance
	sessions chan<- driver.Session
}

func (i *retirementSessionInstance) Start(ctx context.Context, session driver.Session) error {
	select {
	case i.sessions <- session:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
