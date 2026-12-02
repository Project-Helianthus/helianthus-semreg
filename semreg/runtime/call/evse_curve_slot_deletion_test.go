package call

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

func TestVehicleCurveSlotDeletionKeepsSiblings(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	spec := vehicleSpec(t, vector, fixture)
	series := vector.Input.Route.Selector
	slot := vector.Input.Route.Slot
	sibling := qty("3", "unit.one")
	siblingKey := vehicleFact(spec.resource, coord+"curve.maximum_power", selector("series", series), selector("series_slot", sibling))
	spec.initialFacts = append(spec.initialFacts, initialFact{siblingKey, qty("4", "unit.watt")})
	args := []semreg.TypedField{
		{ID: coord + "curve.slots_present", Value: booleanValue(false)},
		{ID: coord + "key.series", Value: series},
		{ID: coord + "key.series_slot", Value: slot},
	}
	ref := semreg.DefinitionRef{Pack: evse.New().Pack(), ID: vector.Operation, Version: "1.0.0"}
	setting, expected, err := evse.CoordinationEffects(ref, spec.resource, args)
	if err != nil {
		t.Fatal(err)
	}
	wantFact := vehicleFact(spec.resource, coord+"curve.slot_present", selector("series", series), selector("series_slot", slot))
	if !reflect.DeepEqual(setting, *spec.settingKey) || !reflect.DeepEqual(expected.Fact, wantFact) ||
		expected.Operator != semreg.PredicateEqual || !reflect.DeepEqual(expected.Expected, booleanValue(false)) {
		t.Fatalf("slot deletion changed route or effect: %+v %+v", setting, expected)
	}
	for _, test := range []struct {
		name     string
		withdraw []semreg.CandidateID
		outcome  operation.Outcome
	}{
		{"selected slot removed", []semreg.CandidateID{"candidate:initial:0"}, operation.OutcomeApplied},
		{"selected slot still populated", nil, operation.OutcomeAcknowledgedUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			route, before := p.settingRoute(nil), p.snapshot
			request := p.request(args, 20*time.Second)
			later := p.laterFactReplacing(wantFact, booleanValue(false), rig.now.Add(3*time.Second), "candidate:effect", "2", test.withdraw)
			if !slices.ContainsFunc(later.Facts, func(envelope semreg.FactEnvelope) bool {
				return reflect.DeepEqual(envelope.Key, siblingKey)
			}) {
				t.Fatal("the readback did not retain the sibling slot")
			}
			rig.use([]driver.SettingRoute{route}, before)
			rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
			}
			result := rig.invoke(context.Background(), request)
			calls, sends := rig.exec.counts()
			if result.KernelOutcome != test.outcome || calls != 1 || sends != 1 ||
				!reflect.DeepEqual(rig.exec.last.ExpectedEffect, expected) || rig.exec.last.Route != route.Route {
				t.Fatalf("scoped slot deletion returned %+v, calls %d, sends %d", result, calls, sends)
			}
		})
	}
}

func TestVehicleCurveDeletionReadbackCountsSlotPresence(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	series := vector.Input.Route.Selector
	slot := vector.Input.Route.Slot
	for _, test := range []struct {
		name    string
		present bool
	}{{"tombstone", false}, {"present", true}} {
		t.Run(test.name, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			slotKey := vehicleFact(spec.resource, vehicleCurveSlotPresence, selector("series", series), selector("series_slot", slot))
			spec.initialFacts = []initialFact{{slotKey, booleanValue(test.present)}}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			effect := operation.ExpectedEffect{
				Fact:     vehicleFact(spec.resource, coord+"curve.slots_present", selector("series", series)),
				Expected: booleanValue(false),
			}
			if populated := vehicleCurvePopulated(p.snapshot, p.settingRoute(nil).Route, effect); populated != test.present {
				t.Fatalf("population = %t with explicit slot presence %t", populated, test.present)
			}
		})
	}
}
