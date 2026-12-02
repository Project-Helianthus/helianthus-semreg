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

func TestVehicleCurveGroupedPatchReachesOneOwner(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	requested := []semreg.FieldRecord{curveSlotRecord("1", "3"), curveSlotRecord("2", "4")}
	for _, tc := range []struct {
		name     string
		observed []semreg.FieldRecord
		foreign  bool
		outcome  operation.Outcome
	}{
		{"complete with sibling", []semreg.FieldRecord{requested[0], requested[1], curveSlotRecord("3", "6")}, false, operation.OutcomeApplied},
		{"missing member", []semreg.FieldRecord{requested[0], curveSlotRecord("3", "6")}, false, operation.OutcomeAcknowledgedUnverified},
		{"conflicting power", []semreg.FieldRecord{requested[0], curveSlotRecord("2", "6")}, false, operation.OutcomeConflict},
		{"foreign owner", requested, true, operation.OutcomeAcknowledgedUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			key := vehicleFact(spec.resource, coord+"curve.records", selector("series", vector.Input.Route.Selector))
			spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "1"), curveSlotRecord("3", "6"))}}
			spec.constraints = []semreg.TypedField{{ID: coord + "curve.slot_count_max", Value: qty("3", "unit.one")}}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			args := groupedCurveArguments(vector.Input.Route.Selector, fieldRecords(requested...))
			request := p.request(args, 20*time.Second)
			before, route := p.snapshot, p.settingRoute(nil)
			later := p.laterFactReplacing(key, fieldRecords(tc.observed...), rig.now.Add(3*time.Second), "candidate:effect", "2", []semreg.CandidateID{"candidate:initial:0"})
			if tc.foreign {
				for i := range later.Facts {
					for j := range later.Facts[i].Candidates {
						candidate := &later.Facts[i].Candidates[j]
						if candidate.CandidateID == "candidate:effect" {
							foreign := semreg.SourceID("source:other")
							candidate.Origin.SourceID = &foreign
						}
					}
				}
			}
			rig.use([]driver.SettingRoute{route}, before)
			rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
			}
			result := rig.invoke(context.Background(), request)
			calls, sent := rig.exec.counts()
			dispatch := rig.exec.last
			if calls != 1 || sent != 1 || dispatch.Route != route.Route || !reflect.DeepEqual(dispatch.Request.Arguments, args) ||
				!reflect.DeepEqual(dispatch.ExpectedEffect.Fact, key) || !reflect.DeepEqual(dispatch.ExpectedEffect.Expected, fieldRecords(requested...)) ||
				result.KernelOutcome != tc.outcome {
				t.Fatalf("grouped curve result %+v, calls %d, sends %d, dispatch %+v", result, calls, sent, dispatch)
			}
		})
	}
}

func TestVehicleCurveGroupedPatchRefusesInvalidMemberAndUnobservedOwner(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	for _, tc := range []struct {
		name                             string
		observed, invalid, limited, full bool
	}{
		{name: "no aggregate at setting owner"},
		{name: "one malformed member", observed: true, invalid: true},
		{name: "advertised count exceeded", observed: true, limited: true},
		{name: "selected group would exceed retained slot count", observed: true, full: true},
	} {
		last := curveSlotRecord("2", "4")
		if tc.invalid {
			last = last[1:]
		}
		t.Run(tc.name, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			if tc.observed {
				key := vehicleFact(spec.resource, coord+"curve.records", selector("series", vector.Input.Route.Selector))
				spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "1"))}}
			}
			if tc.limited {
				spec.constraints = []semreg.TypedField{{ID: coord + "curve.slot_count_max", Value: qty("1", "unit.one")}}
			}
			if tc.full {
				spec.initialFacts[0].value = fieldRecords(curveSlotRecord("1", "1"), curveSlotRecord("3", "6"))
				spec.constraints = []semreg.TypedField{{ID: coord + "curve.slot_count_max", Value: qty("2", "unit.one")}}
			}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			args := groupedCurveArguments(vector.Input.Route.Selector, fieldRecords(curveSlotRecord("1", "3"), last))
			rig.use([]driver.SettingRoute{p.settingRoute(nil)}, p.snapshot)
			result := rig.invoke(context.Background(), p.request(args, 20*time.Second))
			assertIdle(t, rig.exec)
			if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
				t.Fatalf("grouped curve rejection %+v", result)
			}
		})
	}
}

func fieldRecords(records ...semreg.FieldRecord) semreg.Value {
	return semreg.Value{Kind: semreg.ValueRecords, Records: &records}
}

func curveSlotRecord(slot, power string) semreg.FieldRecord {
	return semreg.FieldRecord{
		{ID: coord + "curve.duration", Value: qty("1", "unit.second")},
		{ID: coord + "curve.maximum_power", Value: qty(power, "unit.watt")},
		{ID: coord + "key.series_slot", Value: qty(slot, "unit.one")},
	}
}

func groupedCurveArguments(series, records semreg.Value) []semreg.TypedField {
	return []semreg.TypedField{
		{ID: coord + "curve.records", Value: records},
		{ID: coord + "curve.slots_present", Value: booleanValue(true)},
		{ID: coord + "key.series", Value: series},
	}
}

func TestVehicleCurveDeletionReadbackCountsAggregateSlots(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	spec := vehicleSpec(t, vector, fixture)
	series := vector.Input.Route.Selector
	key := vehicleFact(spec.resource, vehicleCurveRecords, selector("series", series))
	spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "3"))}}
	rig := newRig(t, spec)
	t.Cleanup(rig.unregister)
	for _, tc := range []struct {
		key       semreg.FactKey
		populated bool
	}{
		{vehicleFact(spec.resource, coord+"curve.slots_present", selector("series", series)), true},
		{vehicleFact(spec.resource, vehicleCurveSlotPresence, selector("series", series), selector("series_slot", qty("1", "unit.one"))), true},
		{vehicleFact(spec.resource, vehicleCurveSlotPresence, selector("series", series), selector("series_slot", qty("2", "unit.one"))), false},
	} {
		effect := operation.ExpectedEffect{Fact: tc.key, Expected: booleanValue(false)}
		if populated := vehicleCurvePopulated(rig.plant.snapshot, rig.plant.settingRoute(nil).Route, effect); populated != tc.populated {
			t.Fatalf("aggregate population = %t for %v, want %t", populated, tc.key, tc.populated)
		}
	}
}

func TestVehicleCurveGroupedPatchRequiresExplicitSelectorsAndTruePresence(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	spec := vehicleSpec(t, vector, fixture)
	key := vehicleFact(spec.resource, vehicleCurveRecords, selector("series", vector.Input.Route.Selector))
	spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "1"))}}
	spec.constraints = []semreg.TypedField{{ID: coord + "curve.slot_count_max", Value: qty("1", "unit.one")}}
	base := groupedCurveArguments(vector.Input.Route.Selector, fieldRecords(curveSlotRecord("1", "3")))
	for _, tc := range []struct {
		name string
		args []semreg.TypedField
	}{
		{"missing presence flag", []semreg.TypedField{base[0], base[2]}},
		{"missing series selector", base[:2]},
		{"aggregate in a deletion", []semreg.TypedField{base[0], {ID: base[1].ID, Value: booleanValue(false)}, base[2]}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			rig.use([]driver.SettingRoute{p.settingRoute(nil)}, p.snapshot)
			result := rig.invoke(context.Background(), p.request(tc.args, 20*time.Second))
			assertIdle(t, rig.exec)
			if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
				t.Fatalf("grouped curve selector result %+v", result)
			}
		})
	}
}

func TestVehicleCurveGroupedPatchAcceptsAdvertisedLargeGroup(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	spec := vehicleSpec(t, vector, fixture)
	series := vector.Input.Route.Selector
	key := vehicleFact(spec.resource, vehicleCurveRecords, selector("series", series))
	spec.initialFacts = []initialFact{{key, fieldRecords(curveSlotRecord("1", "1"))}}
	spec.constraints = []semreg.TypedField{{ID: coord + "curve.slot_count_max", Value: qty("1024", "unit.one")}}
	const count = 1024
	records := make([]semreg.FieldRecord, count)
	for i := range records {
		coefficient, exponent := i, int32(0)
		for coefficient > 0 && coefficient%10 == 0 {
			coefficient /= 10
			exponent++
		}
		row := curveSlotRecord("1", "3")
		row[2].Value = qtyExp(itoa(coefficient), exponent, "unit.one")
		records[i] = row
	}
	rig := newRig(t, spec)
	t.Cleanup(rig.unregister)
	p := rig.plant
	args := groupedCurveArguments(series, fieldRecords(records...))
	rig.use([]driver.SettingRoute{p.settingRoute(nil)}, p.snapshot)
	rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
		return acknowledged(d), nil
	}
	result := rig.invoke(context.Background(), p.request(args, 20*time.Second))
	calls, sent := rig.exec.counts()
	if result.KernelOutcome != operation.OutcomeAcknowledgedUnverified || calls != 1 || sent != 1 ||
		!reflect.DeepEqual(rig.exec.last.Request.Arguments, args) {
		t.Fatalf("large group outcome %+v, calls %d, sends %d", result, calls, sent)
	}
}
