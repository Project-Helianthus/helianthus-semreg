package runtime

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostSessionPublishesHeatingSetpointsByRoomAndRecord(t *testing.T) {
	clock := newTestClock()
	rt := &Runtime{}
	spec := rt.specFor(life.Ref{Driver: testKind, Instance: "unit.one"}, life.LifecycleCorrelation{Epoch: "epoch:room-setpoint:test", Generation: 1})
	session, err := openService(t, clock).OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	setpoint := v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: "2"}, Unit: "unit.one"}}
	evidence := []v1.EvidenceRef{testEvidence("room topology")}
	origin := v1.OriginRef{OriginID: "origin:test:room-setpoint", Kind: v1.OriginOperator, Evidence: evidence}
	type roomFact struct {
		id          string
		coefficient string
	}
	rooms := []roomFact{{"resource:room:a", "29315"}, {"resource:room:b", "29715"}}
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "room setpoint source")}
		for _, room := range rooms {
			resource := v1.ResourceID(room.id)
			binding := "binding:" + room.id
			batch.BindingUpserts = append(batch.BindingUpserts, bindingOf(spec, binding, room.id))
			batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, linkOf(spec, binding, room.id, &resource))
			batch.ResourceUpserts = append(batch.ResourceUpserts, v1.Resource{
				ResourceID: resource, Kind: "resource.room", State: v1.ResourceCurrent, Revision: "1",
				Anchor: v1.ResourceAnchor{Class: v1.AnchorFunction, Basis: v1.AnchorOperatorSlot, Slot: &room.id, Evidence: evidence},
				Origin: origin,
			})
			fact := keepFresh(observedFact(spec, "candidate:"+room.id, binding, "1", "0", clock.Now(), 100))
			fact.Key.FactID = "thermal.room.setpoint_heating_value"
			fact.Key.Dimensions = []v1.Dimension{
				{ID: "thermal.dimension.heating_setpoint", Value: setpoint},
				{ID: "thermal.dimension.room", Value: v1.Value{Kind: v1.ValueText, Text: &room.id}},
			}
			fact.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{
				Number: v1.Decimal{Coefficient: room.coefficient, Exponent10: -2}, Unit: "unit.kelvin",
			}}
			batch.FactUpserts = append(batch.FactUpserts, fact)
		}
	}, nil)
	cut, err := session.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Facts) != 2 {
		t.Fatalf("ordinary host did not publish two scoped room settings: %v", err)
	}
	for i, envelope := range cut.Snapshots[0].Facts {
		key := envelope.Key
		if len(key.Dimensions) != 2 || *key.Dimensions[0].Value.Quantity != *setpoint.Quantity ||
			*key.Dimensions[1].Value.Text != rooms[i].id || len(envelope.Candidates) != 1 ||
			envelope.Candidates[0].Value.Quantity.Number.Coefficient != rooms[i].coefficient {
			t.Fatalf("room %s did not retain the exact ID and value: %+v", rooms[i].id, envelope)
		}
	}
}
