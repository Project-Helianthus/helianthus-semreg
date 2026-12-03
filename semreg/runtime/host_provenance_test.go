package runtime

import (
	"context"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostCommitsDeclaredLineageWithEachExactSample(t *testing.T) {
	ctx := context.Background()
	rt, ref := openBinder(t, binderFactory{supplier: "configuration"})
	status, err := rt.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := rt.pub.OpenSession(ctx, life.LifecycleCorrelation{InstanceID: ref.ID(), Epoch: status.Epoch, Generation: status.Generation})
	if err != nil {
		t.Fatal(err)
	}
	session := owner.(*hostSession).publisher.(*hostPublisher).session
	before := assetSnap(t, rt.svc, session.spec.Asset)
	observed := before.Facts[0].Candidates[0]
	producer := owner.Native().(interface{ Root() driver.NodeRef }).Root()
	subject := driver.NodeRef{Bridge: producer.Bridge, ID: "resource:zone:binder"}
	facts := []v1.FactCandidate{observed, observed}
	facts[0].CandidateID, facts[0].Revision = "candidate:certificate:a", "3"
	facts[1].CandidateID, facts[1].Revision = "candidate:certificate:b", "7"
	facts[1].Key.FactID = "thermal.measurement.air_temperature"
	value := kelvinQuantity("30115", -2)
	facts[1].Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &value}
	declared := make([]driver.Source, len(facts))
	for i := range facts {
		fact := &facts[i]
		cert := testEvidence(string(fact.CandidateID))
		cert.Kind = v1.EvidenceKindCertification
		fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
		fact.Quality.Assertion = v1.AssertionInferred
		fact.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + fact.CandidateID), Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{cert}}
		fact.Evidence = []v1.EvidenceRef{cert}
		declared[i] = declareFact(subject, producer, "certificate:"+string(fact.CandidateID), int32(i+1), *fact)
	}
	stage := func(candidates []v1.FactCandidate, alterSample func(*v1.FactCandidate)) driver.PublicationTransaction {
		t.Helper()
		tx, err := owner.Publisher().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Abort(ctx) })
		for i := range candidates {
			if err := tx.DeclareSource(declared[i]); err != nil {
				t.Fatal(err)
			}
			sample := driver.Sample{From: declared[i], Candidate: candidates[i]}
			if i == 1 && alterSample != nil {
				alterSample(&sample.Candidate)
			}
			if err := tx.StageSample(sample); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Stage(v1.PublicationBatch{FactUpserts: candidates}); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	if err := stage(facts, nil).Commit(ctx); err != nil {
		t.Fatal(err)
	}
	accepted := assetSnap(t, rt.svc, session.spec.Asset)
	position := rt.svc.positionUnsafe()
	checkAccepted := func(t *testing.T) {
		t.Helper()
		view, err := rt.svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for i, fact := range facts {
			id := v1.CandidateID(scopedID(session.spec, string(fact.CandidateID)))
			line, found := session.FactLineage(id, fact.Revision)
			if !found || line.Origin.Kind != driver.OriginDeclared || !reflect.DeepEqual(line.Origin.Evidence, fact.Origin.Evidence) || len(line.Inputs) != 0 {
				t.Fatalf("lineage for %s at %s: %+v", id, fact.Revision, line)
			}
			if _, found := session.FactLineage(fact.CandidateID, fact.Revision); found {
				t.Fatal("lineage resolved by the unstamped candidate ID")
			}
			if _, found := session.FactLineage(id, facts[1-i].Revision); found {
				t.Fatal("lineage resolved at the other candidate's revision")
			}
			state := rt.svc.Element(declared[i].For, view)
			matches := 0
			for _, entry := range state.States {
				if entry.Source.PathKey != declared[i].PathKey {
					continue
				}
				matches++
				if entry.Source.Priority != declared[i].Priority || entry.Latest == nil ||
					entry.Latest.Candidate.CandidateID != id || entry.Latest.Candidate.Revision != fact.Revision ||
					!reflect.DeepEqual(entry.Latest.Candidate.Origin.Evidence, fact.Origin.Evidence) ||
					!reflect.DeepEqual(entry.Latest.Candidate.Value, fact.Value) {
					t.Fatalf("accepted source %s: %+v", entry.Source.PathKey, entry)
				}
			}
			if matches != 1 {
				t.Fatalf("source %s occurs %d times in %+v", declared[i].PathKey, matches, state.States)
			}
		}
		if got := assetSnap(t, rt.svc, session.spec.Asset).SnapshotID; got != accepted.SnapshotID || rt.svc.positionUnsafe() != position {
			t.Fatal("the current member or cursor changed")
		}
	}
	checkAccepted(t)
	revised := append([]v1.FactCandidate(nil), facts...)
	revised[0].Revision, revised[1].Revision = "4", "8"
	for _, tc := range []struct {
		name  string
		alter func(*v1.FactCandidate)
	}{
		{name: "abort"},
		{name: "candidate ID", alter: func(c *v1.FactCandidate) { c.CandidateID = facts[0].CandidateID }},
		{name: "revision", alter: func(c *v1.FactCandidate) { c.Revision = "19" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := stage(revised, tc.alter)
			if tc.alter == nil {
				if err := tx.Abort(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := tx.Commit(ctx); err == nil {
				t.Fatal("the commit accepted a sample of a different candidate")
			}
			checkAccepted(t)
			for _, fact := range revised {
				id := v1.CandidateID(scopedID(session.spec, string(fact.CandidateID)))
				if _, found := session.FactLineage(id, fact.Revision); found {
					t.Fatalf("uncommitted lineage for %s at %s", id, fact.Revision)
				}
			}
		})
	}
}

func TestHostStampKeepsAnotherProducersCapturedDerivationInput(t *testing.T) {
	ctx := context.Background()
	producer, producerRef := openBinder(t, binderFactory{})
	cut, err := producer.svc.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var observed v1.FactCandidate
	for _, member := range cut.Snapshots {
		for _, fact := range member.Facts {
			for _, candidate := range fact.Candidates {
				if candidate.BindingID != nil {
					observed = candidate
				}
			}
		}
	}
	if observed.CandidateID == "" {
		t.Fatal("fixture did not publish a retained candidate")
	}
	foreign := v1.DerivationInput{CandidateID: observed.CandidateID, CandidateRevision: observed.Revision,
		SourcePaths: []v1.SourcePathRef{{BindingID: *observed.BindingID, SourceID: *observed.Origin.SourceID,
			SourceEpochID: *observed.SourceEpochID, DriverGeneration: *observed.DriverGeneration}}}

	publisher := producer
	ref := life.Ref{Driver: binderKind, Instance: "binder.two"}
	spec := publisher.specFor(ref, life.LifecycleCorrelation{InstanceID: ref.ID(), Epoch: "epoch:publisher", Generation: 5})
	session, err := publisher.svc.OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	// A local ID collision alone cannot make the captured dependency local.
	local := observed
	localSource, localEpoch, localGeneration, localBinding := v1.SourceID("local:source"), v1.SourceEpochID("local:epoch"), v1.Uint64("17"), v1.NativeBindingID("local:binding")
	local.Origin.SourceID, local.SourceEpochID, local.DriverGeneration, local.BindingID = &localSource, &localEpoch, &localGeneration, &localBinding
	local.Origin.BindingID, local.Origin.SourceEpochID = &localBinding, &localEpoch
	derived := observed
	derived.CandidateID = "candidate:dependent"
	derived.Quality.Assertion = v1.AssertionInferred
	derived.BindingID, derived.SourceEpochID, derived.DriverGeneration = nil, nil, nil
	derived.Origin = v1.OriginRef{OriginID: "origin:derived", Kind: v1.OriginDerived, Evidence: []v1.EvidenceRef{testEvidence("derived origin")}}
	derived.Derivation = &v1.Derivation{Algorithm: "algorithm.fixture", Version: "1.0.0", Evidence: []v1.EvidenceRef{}, Inputs: []v1.DerivationInput{foreign}}
	front, err := (&hostTransaction{session: session}).stamp(v1.PublicationBatch{FactUpserts: []v1.FactCandidate{local, derived}})
	if err != nil {
		t.Fatal(err)
	}
	if len(front.FactUpserts) != 2 || front.FactUpserts[0].Derivation == nil || !reflect.DeepEqual(front.FactUpserts[0].Derivation.Inputs, []v1.DerivationInput{foreign}) {
		t.Fatalf("rewritten retained dependency: %+v, want %+v", front.FactUpserts, foreign)
	}

	// Publish on the same asset as the dependency: the existing kernel admits
	// it only if the exact referenced candidate, revision and binding are live.
	status, err := producer.Snapshot(producerRef)
	if err != nil {
		t.Fatal(err)
	}
	ownerSpec := producer.specFor(producerRef, life.LifecycleCorrelation{InstanceID: producerRef.ID(), Epoch: status.Epoch, Generation: status.Generation})
	spec.Asset = ownerSpec.Asset
	session, err = publisher.svc.OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := (&hostPublisher{session: session, rt: publisher}).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Abort(ctx)
	batch := v1.PublicationBatch{FactUpserts: []v1.FactCandidate{derived}, SourceUpserts: []v1.SourceDescriptor{{
		ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1", RegistryEvidence: testEvidence("derived registry"),
		StartedAt: observed.Times.ReceivedAt, State: v1.SourceCurrent, Revision: "1",
	}}}
	if err := tx.Stage(batch); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("publication with an exact retained dependency: %v", err)
	}
	view, err := producer.svc.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range view.Snapshots {
		for _, fact := range member.Facts {
			for _, candidate := range fact.Candidates {
				if candidate.CandidateID == v1.CandidateID(scopedID(spec, string(derived.CandidateID))) && candidate.Derivation != nil && reflect.DeepEqual(candidate.Derivation.Inputs, []v1.DerivationInput{foreign}) {
					return
				}
			}
		}
	}
	t.Fatal("accepted cut does not contain the derived candidate with exact provenance")
}

func TestHostStampIdentifiesLocalDependenciesByTheWholePath(t *testing.T) {
	spec := SessionSpec{Source: "source:target", Epoch: "epoch:target", Generation: "101"}
	local := v1.SourcePathRef{BindingID: "binding:local", SourceID: "source:local", SourceEpochID: "epoch:local", DriverGeneration: "27"}
	const localID v1.CandidateID = "candidate:local"
	for _, tc := range []struct {
		field string
		vary  func(*v1.DerivationInput)
	}{
		{"local", nil},
		{"candidate ID", func(in *v1.DerivationInput) { in.CandidateID = "candidate:other" }},
		{"binding ID", func(in *v1.DerivationInput) { in.SourcePaths[0].BindingID = "binding:other" }},
		{"source ID", func(in *v1.DerivationInput) { in.SourcePaths[0].SourceID = "source:other" }},
		{"epoch", func(in *v1.DerivationInput) { in.SourcePaths[0].SourceEpochID = "epoch:other" }},
		{"generation", func(in *v1.DerivationInput) { in.SourcePaths[0].DriverGeneration = "31" }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			for _, revision := range []v1.Uint64{"3", "29"} {
				input := v1.DerivationInput{CandidateID: localID, CandidateRevision: revision, SourcePaths: []v1.SourcePathRef{local}}
				if tc.vary != nil {
					tc.vary(&input)
				}
				want := input
				if tc.vary == nil {
					want.CandidateID = v1.CandidateID(scopedID(spec, string(localID)))
					want.SourcePaths = []v1.SourcePathRef{{BindingID: v1.NativeBindingID(scopedID(spec, string(local.BindingID))), SourceID: spec.Source, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation}}
				}
				d := v1.Derivation{Inputs: []v1.DerivationInput{input}}
				stampDerivation(spec, &d, map[v1.CandidateID]bool{localID: true}, map[v1.SourcePathRef]bool{local: true})
				if !reflect.DeepEqual(d.Inputs, []v1.DerivationInput{want}) {
					t.Fatalf("got %+v, want %+v", d.Inputs, want)
				}
			}
		})
	}
}
