package runtime

import (
	"context"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostSessionPublishesIndependentRoomModeLists(t *testing.T) {
	clock := newTestClock()
	svc := openService(t, clock)
	rt := &Runtime{}
	spec := rt.specFor(life.Ref{Driver: testKind, Instance: "unit.one"}, life.LifecycleCorrelation{Epoch: "epoch:room:test", Generation: 1})
	session, err := svc.OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	const binding = "binding:room"
	room := v1.ResourceID("resource:room:office")
	roomID := string(room)
	slot := "office"
	evidence := []v1.EvidenceRef{testEvidence("room topology")}
	const heating = v1.DefinitionID("thermal.room.mode_zone_supported")
	const cooling = v1.DefinitionID("thermal.room.mode_zone_cooling_supported")
	expected := map[v1.DefinitionID][]string{heating: {"auto", "off"}, cooling: {"eco", "on"}}
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "room")}
		batch.BindingUpserts = []v1.NativeBinding{bindingOf(spec, binding, "room")}
		batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(spec, binding, "room mapping", &room)}
		batch.ResourceUpserts = []v1.Resource{{
			ResourceID: room, Kind: "resource.room", State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorFunction, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
			Origin: v1.OriginRef{OriginID: "origin:test:room", Kind: v1.OriginOperator, Evidence: evidence},
		}}
		for _, id := range []v1.DefinitionID{cooling, heating} {
			tokens := expected[id]
			fact := keepFresh(observedFact(spec, "candidate:"+string(id), binding, "1", "0", clock.Now(), 100))
			fact.Key.FactID = id
			fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.room", Value: v1.Value{Kind: v1.ValueText, Text: &roomID}}}
			fact.Value = &v1.Value{Kind: v1.ValueSymbols, Symbols: []v1.Symbol{
				{Namespace: id, Token: tokens[0], Known: true},
				{Namespace: id, Token: tokens[1], Known: true},
			}}
			batch.FactUpserts = append(batch.FactUpserts, fact)
		}
	}, nil)
	cut, err := session.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Facts) != len(expected) {
		t.Fatalf("host room publication: %v, %d snapshots", err, len(cut.Snapshots))
	}
	for _, envelope := range cut.Snapshots[0].Facts {
		if len(envelope.Candidates) != 1 {
			t.Fatalf("room mode %s has %d candidates", envelope.Key.FactID, len(envelope.Candidates))
		}
		value := envelope.Candidates[0].Value
		if value == nil || value.Kind != v1.ValueSymbols {
			t.Fatalf("room mode %s has no symbol list: %+v", envelope.Key.FactID, value)
		}
		var tokens []string
		for _, symbol := range value.Symbols {
			tokens = append(tokens, symbol.Token)
		}
		if !slices.Equal(tokens, expected[envelope.Key.FactID]) {
			t.Fatalf("room mode %s has tokens %v", envelope.Key.FactID, tokens)
		}
	}
}
