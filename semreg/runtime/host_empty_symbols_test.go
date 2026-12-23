package runtime

import (
	"context"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// A fault that has gone away is cleared by the next reading: the driver
// publishes the empty set and the read gives an empty list.
func TestHostSessionClearsAFaultWithAnEmptySet(t *testing.T) {
	clock := newTestClock()
	svc := openService(t, clock)
	rt := &Runtime{}
	spec := rt.specFor(life.Ref{Driver: testKind, Instance: "unit.one"}, life.LifecycleCorrelation{Epoch: "epoch:faults:test", Generation: 1})
	session, err := svc.OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	const binding = "binding:battery"
	const faults = v1.DefinitionID("storage.status.faults")
	battery := v1.ResourceID("resource:battery:one")
	batteryID, slot := string(battery), "one"
	evidence := []v1.EvidenceRef{testEvidence("battery topology")}
	reading := func(revision string, symbols []v1.Symbol) v1.FactCandidate {
		fact := keepFresh(observedFact(spec, "candidate:faults", binding, revision, "0", clock.Now(), 100))
		fact.Key = v1.FactKey{PackID: "helianthus.pack.storage", PackVersion: "1.1.0", FactID: faults,
			Dimensions: []v1.Dimension{{ID: "storage.dimension.pack", Value: v1.Value{Kind: v1.ValueText, Text: &batteryID}}}}
		fact.Value = &v1.Value{Kind: v1.ValueSymbols, Symbols: symbols}
		return fact
	}
	read := func() (v1.Snapshot, v1.Value) {
		t.Helper()
		cut, err := session.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{spec.Asset}})
		if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Facts) != 1 {
			t.Fatalf("capture: %v, %+v", err, cut.Snapshots)
		}
		envelope := cut.Snapshots[0].Facts[0]
		if envelope.Key.FactID != faults || len(envelope.Candidates) != 1 || envelope.Candidates[0].Value == nil {
			t.Fatalf("fault envelope %+v", envelope)
		}
		return cut.Snapshots[0], *envelope.Candidates[0].Value
	}

	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "battery")}
		batch.BindingUpserts = []v1.NativeBinding{bindingOf(spec, binding, "battery")}
		batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(spec, binding, "battery mapping", &battery)}
		batch.ResourceUpserts = []v1.Resource{{
			ResourceID: battery, Kind: "resource.battery_pack", State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
			Origin: v1.OriginRef{OriginID: "origin:test:battery", Kind: v1.OriginOperator, Evidence: evidence},
		}}
		batch.FactUpserts = []v1.FactCandidate{reading("1", []v1.Symbol{{Namespace: faults, Token: "over_temperature", Known: true}})}
	}, nil)
	if _, value := read(); len(value.Symbols) != 1 || value.Symbols[0].Token != "over_temperature" {
		t.Fatalf("first read %#v", value)
	}

	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.FactUpserts = []v1.FactCandidate{reading("2", []v1.Symbol{})}
	}, nil)
	// Two reads: each one is its own copy of the retained snapshot.
	for range [2]struct{}{} {
		snapshot, value := read()
		if value.Symbols == nil || len(value.Symbols) != 0 {
			t.Fatalf("read after the empty set %#v", value)
		}
		raw, err := v1.CanonicalJSON(snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"value":{"kind":"symbols","symbols":[]}`) || strings.Contains(string(raw), "over_temperature") {
			t.Fatalf("encoded snapshot %s", raw)
		}
		decoded, err := v1.Decode[v1.Snapshot](raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := decoded.Facts[0].Candidates[0].Value.Symbols; got == nil || len(got) != 0 {
			t.Fatalf("decoded snapshot set %#v", got)
		}
	}
}
