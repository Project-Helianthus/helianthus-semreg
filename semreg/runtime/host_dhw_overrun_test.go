package runtime

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostSessionPublishesDHWOverrunForExactCircuits(t *testing.T) {
	clock := newTestClock()
	rt := &Runtime{}
	spec := rt.specFor(life.Ref{Driver: testKind, Instance: "unit.one"}, life.LifecycleCorrelation{Epoch: "epoch:dhw:test", Generation: 1})
	session, err := openService(t, clock).OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	const element = v1.DefinitionID("thermal.dhw.one_time_overrun")
	system := v1.ResourceID("resource:thermal-system:house")
	circuits := []v1.ResourceID{"resource:dhw:a", "resource:dhw:b"}
	bindings := []string{"binding:dhw:a", "binding:dhw:b"}
	evidence := []v1.EvidenceRef{testEvidence("one system and two circuits")}
	origin := v1.OriginRef{OriginID: "origin:test:dhw", Kind: v1.OriginOperator, Evidence: evidence}
	resource := func(id v1.ResourceID, kind v1.DefinitionID) v1.Resource {
		slot := string(id)
		return v1.Resource{ResourceID: id, Kind: kind, State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorFunction, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
			Origin: origin}
	}
	observation := func(index int, token, revision string, receipt uint64) v1.FactCandidate {
		id := string(circuits[index])
		fact := observedFact(spec, "candidate:"+id, bindings[index], revision, "0", clock.Now(), receipt)
		fact.FreshnessPolicy.FreshForNS = "5000"
		fact.FreshnessPolicy.RetainForNS = "9000"
		fact.Key.FactID = element
		fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.dhw", Value: v1.Value{Kind: v1.ValueText, Text: &id}}}
		fact.Value = &v1.Value{Kind: v1.ValueSymbol, Symbol: &v1.Symbol{Namespace: element, Token: token, Known: true}}
		sourceAt := fact.Times.ReceivedAt
		fact.Times.SourceAt = &sourceAt
		return fact
	}
	first := observation(0, "running", "1", 100)
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "thermal source")}
		batch.ResourceUpserts = []v1.Resource{resource(system, "resource.thermal_system")}
		for i, circuit := range circuits {
			batch.ResourceUpserts = append(batch.ResourceUpserts, resource(circuit, "resource.domestic_hot_water"))
			batch.BindingUpserts = append(batch.BindingUpserts, bindingOf(spec, bindings[i], string(circuit)))
			batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, linkOf(spec, bindings[i], string(circuit), &circuit))
			batch.RelationUpserts = append(batch.RelationUpserts, v1.RelationInstance{
				Definition: v1.PackElement(v1.DefinitionRef{Pack: v1.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}, ID: "thermal.relation.system_member", Version: "1.0.0"}),
				From:       system, To: circuit, State: v1.LinkQualified, BasisClass: v1.RelationConfiguration,
				Basis: evidence, Origin: origin, Revision: "1",
			})
		}
		slices.SortFunc(batch.ResourceUpserts, func(a, b v1.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
		batch.FactUpserts = []v1.FactCandidate{first}
	}, nil)
	assertDHWOverrunObservations(t, session, spec.Asset, first)

	wrongSubject := observation(0, "running", "2", 101)
	systemID := string(system)
	wrongSubject.Key.Dimensions[0].Value.Text = &systemID
	if err := commitErr(session, func(batch *v1.PublicationBatch) {
		batch.FactUpserts = []v1.FactCandidate{wrongSubject}
	}, nil); err == nil {
		t.Fatal("thermal system was admitted as a circuit overrun subject")
	}
	assertDHWOverrunObservations(t, session, spec.Asset, first)

	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.FactWithdrawals = []v1.CandidateID{first.CandidateID}
	}, nil)
	assertDHWOverrunObservations(t, session, spec.Asset)

	finished, active := observation(0, "finished", "2", 101), observation(1, "active", "1", 101)
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.FactUpserts = []v1.FactCandidate{finished, active}
	}, nil)
	assertDHWOverrunObservations(t, session, spec.Asset, finished, active)
}

func assertDHWOverrunObservations(t *testing.T, session *Session, asset v1.AssetID, expected ...v1.FactCandidate) {
	t.Helper()
	cut, err := session.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Facts) != len(expected) {
		t.Fatalf("host DHW overrun publication: %v, snapshots %d, want %d facts", err, len(cut.Snapshots), len(expected))
	}
	want := make(map[v1.CandidateID]v1.FactCandidate, len(expected))
	for _, candidate := range expected {
		want[candidate.CandidateID] = candidate
	}
	for _, envelope := range cut.Snapshots[0].Facts {
		if len(envelope.Candidates) != 1 {
			t.Fatalf("DHW overrun has %d candidates", len(envelope.Candidates))
		}
		actual := envelope.Candidates[0]
		expected, ok := want[actual.CandidateID]
		if !ok || !reflect.DeepEqual(actual.Key, expected.Key) || !reflect.DeepEqual(actual.Value, expected.Value) ||
			!reflect.DeepEqual(actual.Times, expected.Times) || !reflect.DeepEqual(actual.BindingID, expected.BindingID) ||
			!reflect.DeepEqual(actual.Evidence, expected.Evidence) || !reflect.DeepEqual(actual.Origin, expected.Origin) ||
			!reflect.DeepEqual(actual.Quality, expected.Quality) {
			t.Fatalf("DHW overrun observation = %+v, want %+v", actual, expected)
		}
	}
}
