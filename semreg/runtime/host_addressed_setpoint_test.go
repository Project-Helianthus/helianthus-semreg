package runtime

import (
	"cmp"
	"context"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostSessionPublishesSetpointsBySubjectFunctionAndRecord(t *testing.T) {
	clock := newTestClock()
	rt := &Runtime{}
	spec := rt.specFor(life.Ref{Driver: testKind, Instance: "unit.one"}, life.LifecycleCorrelation{Epoch: "epoch:setpoint:test", Generation: 1})
	session, err := openService(t, clock).OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	setpoint := v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: "2"}, Unit: "unit.one"}}
	evidence := []v1.EvidenceRef{testEvidence("thermal resource topology")}
	origin := v1.OriginRef{OriginID: "origin:test:setpoint", Kind: v1.OriginOperator, Evidence: evidence}
	type directedValue struct {
		subject, direction, qualifier, coefficient string
	}
	type resourceValues struct {
		id, kind string
		values   []directedValue
	}
	resources := []resourceValues{
		{"resource:dhw:a", "resource.domestic_hot_water", []directedValue{{"dhw", "temperature", "dhw_setpoint", "32315"}}},
		{"resource:dhw:b", "resource.domestic_hot_water", []directedValue{{"dhw", "temperature", "dhw_setpoint", "32815"}}},
		{"resource:room:a", "resource.room", []directedValue{{"room", "cooling", "cooling_setpoint", "29915"}, {"room", "heating", "heating_setpoint", "29315"}}},
		{"resource:room:b", "resource.room", []directedValue{{"room", "cooling", "cooling_setpoint", "30115"}, {"room", "heating", "heating_setpoint", "29715"}}},
	}
	type observationKey struct {
		fact     v1.DefinitionID
		resource string
	}
	expected := map[observationKey]directedValue{}
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "thermal setpoint source")}
		for _, fixture := range resources {
			resource := v1.ResourceID(fixture.id)
			binding := "binding:" + fixture.id
			batch.BindingUpserts = append(batch.BindingUpserts, bindingOf(spec, binding, fixture.id))
			batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, linkOf(spec, binding, fixture.id, &resource))
			batch.ResourceUpserts = append(batch.ResourceUpserts, v1.Resource{
				ResourceID: resource, Kind: v1.DefinitionID(fixture.kind), State: v1.ResourceCurrent, Revision: "1",
				Anchor: v1.ResourceAnchor{Class: v1.AnchorFunction, Basis: v1.AnchorOperatorSlot, Slot: &fixture.id, Evidence: evidence},
				Origin: origin,
			})
			for _, value := range fixture.values {
				fact := keepFresh(observedFact(spec, "candidate:"+fixture.id+":"+value.direction, binding, "1", "0", clock.Now(), 100))
				fact.Key.FactID = v1.DefinitionID("thermal." + value.subject + ".setpoint_" + value.direction + "_value")
				fact.Key.Dimensions = []v1.Dimension{
					{ID: v1.DefinitionID("thermal.dimension." + value.qualifier), Value: setpoint},
					{ID: v1.DefinitionID("thermal.dimension." + value.subject), Value: v1.Value{Kind: v1.ValueText, Text: &fixture.id}},
				}
				slices.SortFunc(fact.Key.Dimensions, func(a, b v1.Dimension) int { return cmp.Compare(a.ID, b.ID) })
				fact.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{
					Number: v1.Decimal{Coefficient: value.coefficient, Exponent10: -2}, Unit: "unit.kelvin",
				}}
				batch.FactUpserts = append(batch.FactUpserts, fact)
				expected[observationKey{fact.Key.FactID, fixture.id}] = value
			}
		}
	}, nil)
	cut, err := session.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Facts) != len(expected) {
		t.Fatalf("ordinary host did not publish all scoped thermal settings: %v", err)
	}
	for _, envelope := range cut.Snapshots[0].Facts {
		key := envelope.Key
		var resource string
		var qualifier v1.Dimension
		for _, dimension := range key.Dimensions {
			if dimension.Value.Text != nil {
				resource = *dimension.Value.Text
			} else if dimension.Value.Quantity != nil {
				qualifier = dimension
			}
		}
		observed := observationKey{key.FactID, resource}
		value, found := expected[observed]
		if !found || len(key.Dimensions) != 2 || qualifier.Value.Quantity == nil ||
			qualifier.ID != v1.DefinitionID("thermal.dimension."+value.qualifier) ||
			*qualifier.Value.Quantity != *setpoint.Quantity ||
			len(envelope.Candidates) != 1 || envelope.Candidates[0].Value.Quantity.Number.Coefficient != value.coefficient {
			t.Fatalf("thermal record did not retain the exact ID and value: %+v", envelope)
		}
		delete(expected, observed)
	}
}
