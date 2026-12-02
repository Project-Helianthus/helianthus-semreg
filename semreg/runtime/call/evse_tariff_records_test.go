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

func TestVehicleTariffUnnumberedReplacement(t *testing.T) {
	fixture, vector := tariffFixture(t)
	first := tariffIntervalWithAdjacentTiers("", false)
	last := tariffIntervalRecord("2", "4", "5")
	requested := fieldRecords(first, last)
	for _, tc := range []struct {
		name       string
		observed   semreg.Value
		constraint semreg.TypedField
		outcome    operation.Outcome
	}{
		{"qualified effective intervals", fieldRecords(tariffIntervalWithAdjacentTiers("2", true), last), semreg.TypedField{}, operation.OutcomeApplied},
		{"changed incentive", fieldRecords(first, tariffIntervalRecord("2", "4", "6")), semreg.TypedField{}, operation.OutcomeConflict},
		{"missing interval", fieldRecords(tariffIntervalRecord("0", "2", "3")), semreg.TypedField{}, operation.OutcomeConflict},
		{"numbered capability", requested, semreg.TypedField{ID: coord + "tariff.slot_ids_supported", Value: booleanValue(true)}, operation.OutcomeRejected},
		{"limit exceeded", requested, semreg.TypedField{ID: coord + "tariff.slot_count_max", Value: qty("1", "unit.one")}, operation.OutcomeRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			key := vehicleFact(spec.resource, vehicleTariffIntervals, selector("tariff", vector.Input.Route.Selector))
			spec.initialFacts = []initialFact{{key, fieldRecords(tariffIntervalRecord("0", "4", "1"))}}
			if tc.constraint.ID != "" {
				spec.constraints = []semreg.TypedField{tc.constraint}
			}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			before, route := p.snapshot, p.settingRoute(nil)
			args := groupedTariffArguments(vector.Input.Route.Selector, requested)
			request := p.request(args, 20*time.Second)
			later := p.laterFactReplacing(key, tc.observed, rig.now.Add(3*time.Second), "candidate:effect", "2", []semreg.CandidateID{"candidate:initial:0"})
			rig.use([]driver.SettingRoute{route}, before)
			rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
			}
			result := rig.invoke(context.Background(), request)
			if result.KernelOutcome != tc.outcome {
				t.Fatalf("tariff result %+v, want %s", result, tc.outcome)
			}
			if tc.outcome == operation.OutcomeRejected {
				assertIdle(t, rig.exec)
				return
			}
			calls, sent := rig.exec.counts()
			dispatch := rig.exec.last
			if calls != 1 || sent != 1 || dispatch.Route != route.Route || !reflect.DeepEqual(dispatch.Request.Arguments, args) ||
				!reflect.DeepEqual(dispatch.ExpectedEffect.Fact, key) || !reflect.DeepEqual(dispatch.ExpectedEffect.Expected, requested) {
				t.Fatalf("grouped tariff call %d, sends %d, dispatch %+v", calls, sent, dispatch)
			}
		})
	}
}

func tariffFixture(t *testing.T) (vehicleFixture, vehicleVector) {
	t.Helper()
	fixture := loadVehicleFixture(t)
	for _, vector := range fixture.Vectors {
		if vector.ID == "change_vehicle_incentives-patch" {
			return fixture, vector
		}
	}
	t.Fatal("missing tariff fixture")
	return vehicleFixture{}, vehicleVector{}
}

func tariffIntervalRecord(start, end, rate string) semreg.FieldRecord {
	record := semreg.FieldRecord{}
	if end != "" {
		record = append(record, semreg.TypedField{ID: coord + "tariff.slot_end", Value: qty(end, "unit.second")})
	}
	if start != "" {
		record = append(record, semreg.TypedField{ID: coord + "tariff.slot_start", Value: qty(start, "unit.second")})
	}
	return append(record, semreg.TypedField{
		ID: coord + "tariff.tier_records",
		Value: fieldRecords(semreg.FieldRecord{
			{ID: coord + "tariff.boundary_records", Value: fieldRecords(semreg.FieldRecord{
				{ID: coord + "tariff.lower_power", Value: qty("0", "unit.watt")},
			})},
			{ID: coord + "tariff.incentive_records", Value: fieldRecords(semreg.FieldRecord{
				{ID: coord + "tariff.absolute_cost_per_energy", Value: qty(rate, "unit.currency_per_joule")},
			})},
		}),
	})
}

func tariffIntervalWithAdjacentTiers(end string, explicitBoundary bool) semreg.FieldRecord {
	slot := tariffIntervalRecord("0", end, "3")
	tiers := slot[len(slot)-1].Value.Records
	first := (*tiers)[0]
	first = append(semreg.FieldRecord{{ID: coord + "key.tier", Value: qty("1", "unit.one")}}, first...)
	if explicitBoundary {
		bounds := first[1].Value.Records
		(*bounds)[0] = append((*bounds)[0], semreg.TypedField{ID: coord + "tariff.upper_power", Value: qty("5", "unit.watt")})
	}
	second := tariffIntervalRecord("0", "", "4")
	row := (*second[len(second)-1].Value.Records)[0]
	bound := row[0].Value.Records
	(*bound)[0][0].Value = qty("5", "unit.watt")
	row = append(semreg.FieldRecord{{ID: coord + "key.tier", Value: qty("2", "unit.one")}}, row...)
	*tiers = []semreg.FieldRecord{first, row}
	return slot
}

func groupedTariffArguments(tariff, records semreg.Value) []semreg.TypedField {
	return []semreg.TypedField{
		{ID: coord + "key.tariff", Value: tariff},
		{ID: coord + "tariff.interval_records", Value: records},
		{ID: coord + "tariff.values_present", Value: booleanValue(true)},
	}
}

func TestVehicleTariffDeletionRejectsContradictoryAggregate(t *testing.T) {
	fixture, vector := tariffFixture(t)
	spec := vehicleSpec(t, vector, fixture)
	tariff := vector.Input.Route.Selector
	key := vehicleFact(spec.resource, vehicleTariffIntervals, selector("tariff", tariff))
	spec.initialFacts = []initialFact{{key, fieldRecords(tariffIntervalRecord("0", "4", "1"))}}
	rig := newRig(t, spec)
	t.Cleanup(rig.unregister)
	p := rig.plant
	before := p.snapshot
	request := p.request([]semreg.TypedField{
		{ID: coord + "key.tariff", Value: tariff},
		{ID: coord + "tariff.values_present", Value: booleanValue(false)},
	}, 20*time.Second)
	presence := vehicleFact(spec.resource, coord+"tariff.values_present", selector("tariff", tariff))
	later := p.laterFactReplacing(presence, booleanValue(false), rig.now.Add(3*time.Second), "candidate:effect", "2", []semreg.CandidateID{"candidate:primary"})
	rig.use([]driver.SettingRoute{p.settingRoute(nil)}, before)
	rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
		return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
	}
	result := rig.invoke(context.Background(), request)
	calls, sent := rig.exec.counts()
	if result.KernelOutcome != operation.OutcomeAcknowledgedUnverified || calls != 1 || sent != 1 {
		t.Fatalf("contradictory tariff deletion result %+v, calls %d, sends %d", result, calls, sent)
	}
}

func TestVehicleTariffGroupCannotUseDescriptionOwner(t *testing.T) {
	fixture := loadVehicleFixture(t)
	for _, vector := range fixture.Vectors {
		if vector.ID != "change_vehicle_tariff_description-patch" {
			continue
		}
		spec := vehicleSpec(t, vector, fixture)
		rig := newRig(t, spec)
		t.Cleanup(rig.unregister)
		p := rig.plant
		args := groupedTariffArguments(vector.Input.Route.Selector, fieldRecords(tariffIntervalRecord("0", "4", "1")))
		args[2].ID = coord + "tariff.description_present"
		args[1], args[2] = args[2], args[1]
		rig.use([]driver.SettingRoute{p.settingRoute(nil)}, p.snapshot)
		result := rig.invoke(context.Background(), p.request(args, 20*time.Second))
		assertIdle(t, rig.exec)
		if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
			t.Fatalf("description holder admitted interval replacement: %+v", result)
		}
		return
	}
	t.Fatal("missing observed tariff description route")
}
