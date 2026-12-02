package call

import (
	"context"
	"reflect"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestVehicleCompoundCurveRequiresObservedRemoval(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	update := curveSlotRecord("2", "4")
	sibling := curveSlotRecord("3", "6")
	tombstone := curveAbsentRecord("1")
	for _, tc := range []struct {
		name     string
		observed []semreg.FieldRecord
		expected []semreg.FieldRecord
		update   semreg.FieldRecord
		outcome  operation.Outcome
	}{
		{"explicit removal and complete update", []semreg.FieldRecord{tombstone, update, sibling}, []semreg.FieldRecord{tombstone, update}, update, operation.OutcomeApplied},
		{"missing deletion observation", []semreg.FieldRecord{update, sibling}, []semreg.FieldRecord{tombstone, update}, update, operation.OutcomeAcknowledgedUnverified},
		{"retained deleted slot", []semreg.FieldRecord{curveSlotRecord("1", "2"), update, sibling}, []semreg.FieldRecord{tombstone, update}, update, operation.OutcomeAcknowledgedUnverified},
		{"contradictory scoped slot", []semreg.FieldRecord{tombstone, update, sibling}, []semreg.FieldRecord{tombstone, update}, update, operation.OutcomeAcknowledgedUnverified},
		{"remove and recreate", []semreg.FieldRecord{curveSlotRecord("1", "5"), sibling}, []semreg.FieldRecord{curveSlotRecord("1", "5")}, curveSlotRecord("1", "5"), operation.OutcomeApplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			key := vehicleFact(spec.resource, vehicleCurveRecords, selector("series", vector.Input.Route.Selector))
			spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "2"), sibling)}}
			if tc.name == "contradictory scoped slot" {
				slotKey := vehicleFact(spec.resource, vehicleCurveSlotPresence,
					selector("series", vector.Input.Route.Selector), selector("series_slot", qty("1", "unit.one")))
				spec.initialFacts = append(spec.initialFacts, initialFact{slotKey, booleanValue(true)})
			}
			spec.constraints = []semreg.TypedField{{ID: coord + "curve.slot_count_max", Value: qty("2", "unit.one")}}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			args := compoundCurveArgs(vector.Input.Route.Selector, tc.update, curveRemovedSlot("1"))
			request := p.request(args, 20*time.Second)
			before, route := p.snapshot, p.settingRoute(nil)
			later := p.laterFactReplacing(key, fieldRecords(tc.observed...), rig.now.Add(3*time.Second), "candidate:effect", "2", []semreg.CandidateID{"candidate:initial:0"})
			rig.use([]driver.SettingRoute{route}, before)
			rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
			}
			result := rig.invoke(context.Background(), request)
			calls, sent := rig.exec.counts()
			dispatch := rig.exec.last
			if calls != 1 || sent != 1 || dispatch.Route != route.Route || !reflect.DeepEqual(dispatch.Request.Arguments, args) ||
				!reflect.DeepEqual(dispatch.ExpectedEffect.Fact, key) || !reflect.DeepEqual(dispatch.ExpectedEffect.Expected, fieldRecords(tc.expected...)) ||
				result.KernelOutcome != tc.outcome {
				t.Fatalf("compound curve result %+v, calls %d, sends %d, dispatch %+v", result, calls, sent, dispatch)
			}
		})
	}
}

func TestVehicleCompoundCurveRejectsUnresolvedOrDuplicateRemoval(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	for _, tc := range []struct {
		name    string
		removed []semreg.FieldRecord
		update  semreg.FieldRecord
	}{
		{"unknown target", []semreg.FieldRecord{curveRemovedSlot("5")}, curveSlotRecord("2", "4")},
		{"duplicate target", []semreg.FieldRecord{curveRemovedSlot("1"), curveRemovedSlot("1")}, curveSlotRecord("2", "4")},
		{"absence embedded in grouped patch", []semreg.FieldRecord{curveRemovedSlot("1")}, curveAbsentRecord("5")},
		{"invalid replacement", []semreg.FieldRecord{curveRemovedSlot("1")}, curveSlotRecord("2", "4")[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			key := vehicleFact(spec.resource, vehicleCurveRecords, selector("series", vector.Input.Route.Selector))
			spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "2"))}}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			rig.use([]driver.SettingRoute{p.settingRoute(nil)}, p.snapshot)
			result := rig.invoke(context.Background(), p.request(compoundCurveArgs(vector.Input.Route.Selector, tc.update, tc.removed...), 20*time.Second))
			assertIdle(t, rig.exec)
			if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
				t.Fatalf("compound curve rejection %+v", result)
			}
		})
	}
}

func compoundCurveArgs(series semreg.Value, update semreg.FieldRecord, removed ...semreg.FieldRecord) []semreg.TypedField {
	return []semreg.TypedField{
		{ID: coord + "curve.records", Value: fieldRecords(update)},
		{ID: coord + "curve.removed_slots", Value: fieldRecords(removed...)},
		{ID: coord + "curve.slots_present", Value: booleanValue(true)},
		{ID: coord + "key.series", Value: series},
	}
}

func curveRemovedSlot(slot string) semreg.FieldRecord {
	return semreg.FieldRecord{{ID: coord + "key.series_slot", Value: qty(slot, "unit.one")}}
}

func curveAbsentRecord(slot string) semreg.FieldRecord {
	return append(semreg.FieldRecord{{ID: vehicleCurveSlotPresence, Value: booleanValue(false)}}, curveRemovedSlot(slot)...)
}
