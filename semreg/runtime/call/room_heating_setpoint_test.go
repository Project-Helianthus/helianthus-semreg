package call

import (
	"context"
	"reflect"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func roomHeatingKey(room semreg.ResourceID, id semreg.Value) semreg.FactKey {
	return semreg.FactKey{
		PackID: "helianthus.pack.thermal", PackVersion: "1.0.0", FactID: "thermal.room.setpoint_heating_value",
		Dimensions: []semreg.Dimension{
			{ID: "thermal.dimension.heating_setpoint", Value: id},
			textDim("thermal.dimension.room", string(room)),
		},
	}
}

func roomHeatingObservation(key semreg.FactKey, fact semreg.DefinitionID, value semreg.Value) initialFact {
	key.FactID = fact
	if fact == "thermal.room.setpoint_heating_relation_complete" {
		key.Dimensions = key.Dimensions[1:]
	}
	return initialFact{key: key, value: value}
}

func roomHeatingSetpointSpec(includeRelation bool) (publishSpec, driver.ValueLimits, []semreg.TypedField) {
	room := semreg.ResourceID("resource:room-1")
	id := qtyExp("2", 0, "unit.one")
	key := roomHeatingKey(room, id)
	minimum := qtyExp("28315", -2, "unit.kelvin")
	maximum := qtyExp("30315", -2, "unit.kelvin")
	step := qtyExp("5", -1, "unit.kelvin")
	modeFact := semreg.DefinitionID("thermal.room.setpoint_heating_modes")
	modes := semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
		{Namespace: modeFact, Token: "auto", Known: true},
		{Namespace: modeFact, Token: "on", Known: true},
	}}
	observations := []initialFact{
		roomHeatingObservation(key, modeFact, modes),
		roomHeatingObservation(key, "thermal.room.setpoint_heating_minimum", minimum),
		roomHeatingObservation(key, "thermal.room.setpoint_heating_maximum", maximum),
		roomHeatingObservation(key, "thermal.room.setpoint_heating_step", step),
	}
	if includeRelation {
		observations = append(observations, roomHeatingObservation(key, "thermal.room.setpoint_heating_relation_complete", booleanValue(true)))
	}
	spec := publishSpec{
		name: "room-heating", validator: thermal.New(), operation: "thermal.room.operation_set_heating_setpoint",
		resource: room, resourceKind: "resource.room", asset: "asset:room", settingKey: &key,
		initialFacts: observations, value: qtyExp("29", 1, "unit.kelvin"), skipRegister: true,
	}
	limits := driver.ValueLimits{Min: minimum.Quantity, Max: maximum.Quantity, Step: step.Quantity,
		Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{pubEvidence("observed heating setpoint limits")}}
	args := []semreg.TypedField{
		{ID: heatingSetpointSelector, Value: id},
		{ID: key.FactID, Value: qtyExp("29415", -2, "unit.kelvin")},
	}
	return spec, limits, args
}

func TestRoomHeatingSetpointChecksExactRoomRecordAndCurrentQualification(t *testing.T) {
	tests := []struct {
		name      string
		relation  bool
		mutate    func(*driver.OperationRequest)
		recheck   func(*driver.SettingRoute)
		wantCalls int
		want      operation.Outcome
	}{
		{name: "addressed record with same numeric ID elsewhere", relation: true, wantCalls: 1, want: operation.OutcomeAcknowledgedUnverified},
		{name: "incomplete relationship", want: operation.OutcomeRejected},
		{name: "missing selector", relation: true, want: operation.OutcomeRejected, mutate: func(req *driver.OperationRequest) {
			req.Arguments = req.Arguments[1:]
		}},
		{name: "fractional selector", relation: true, want: operation.OutcomeRejected, mutate: func(req *driver.OperationRequest) {
			req.Arguments[0].Value = qtyExp("2", -1, "unit.one")
		}},
		{name: "another setting ID", relation: true, want: operation.OutcomeRejected, mutate: func(req *driver.OperationRequest) {
			req.Arguments[0].Value = qtyExp("4", 0, "unit.one")
		}},
		{name: "outside observed limit", relation: true, want: operation.OutcomeRejected, mutate: func(req *driver.OperationRequest) {
			req.Arguments[1].Value = qtyExp("31", 1, "unit.kelvin")
		}},
		{name: "route generation changes before send", relation: true, want: operation.OutcomeRejected, recheck: func(route *driver.SettingRoute) {
			route.Route.DriverGeneration = "2"
		}},
		{name: "qualified limits change before send", relation: true, want: operation.OutcomeRejected, recheck: func(route *driver.SettingRoute) {
			limits := *route.Limits
			limits.Step = nil
			route.Limits = &limits
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec, limits, args := roomHeatingSetpointSpec(test.relation)
			rig := newRig(t, spec)
			plant := rig.plant
			route := plant.settingRoute(&limits)
			wrong := route
			wrong.For.Subject.ID = "resource:room-2"
			wrong.For.Key = roomHeatingKey(wrong.For.Subject.ID, args[0].Value)
			wrong.Owner.For = wrong.For
			otherExec := &scriptExec{}
			for _, candidate := range []struct {
				route driver.SettingRoute
				exec  *scriptExec
			}{{route, rig.exec}, {wrong, otherExec}} {
				unregister, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(candidate.route, candidate.exec)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(unregister)
			}
			routes := []driver.SettingRoute{wrong, route}
			req := plant.request(args, 20*time.Second)
			if test.mutate != nil {
				test.mutate(&req)
			}
			rig.use(routes)
			if test.recheck != nil {
				replacement := route
				test.recheck(&replacement)
				rig.capture.reset([]driver.SemanticCut{
					plant.cut(routes, plant.snapshot),
					plant.cut([]driver.SettingRoute{wrong, replacement}, plant.snapshot),
				})
			}
			got := rig.invoke(nil, req)
			calls, sends := rig.exec.counts()
			assertIdle(t, otherExec)
			if calls != test.wantCalls || sends != test.wantCalls || got.KernelOutcome != test.want {
				t.Fatalf("calls %d, sends %d, result %+v", calls, sends, got)
			}
			if calls == 1 && !reflect.DeepEqual(rig.exec.last.ExpectedEffect.Fact, route.For.Key) {
				t.Fatalf("wrong expected effect: %+v", rig.exec.last.ExpectedEffect)
			}
		})
	}
}

func TestRoomHeatingSetpointReadbackConfirmsOnlyTheSelectedRecord(t *testing.T) {
	tests := []struct {
		name     string
		id       string
		value    semreg.Value
		expected operation.Outcome
		withdraw []semreg.CandidateID
	}{
		{"same record", "2", qtyExp("29415", -2, "unit.kelvin"), operation.OutcomeApplied, []semreg.CandidateID{"candidate:primary"}},
		{"another record with the requested value", "4", qtyExp("29415", -2, "unit.kelvin"), operation.OutcomeAcknowledgedUnverified, nil},
		{"same record rounded by owner", "2", qtyExp("294", 0, "unit.kelvin"), operation.OutcomeConflict, []semreg.CandidateID{"candidate:primary"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec, limits, args := roomHeatingSetpointSpec(true)
			rig := newRig(t, spec)
			plant := rig.plant
			route := plant.settingRoute(&limits)
			before := plant.snapshot
			req := plant.request(args, 20*time.Second)
			key := roomHeatingKey(plant.resource, qtyExp(test.id, 0, "unit.one"))
			later := plant.laterFactReplacing(key, test.value, rig.now.Add(3*time.Second), "candidate:effect", "2", test.withdraw)
			rig.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(dispatch, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
			}
			unregister, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unregister)
			rig.use([]driver.SettingRoute{route}, before)
			got := rig.invoke(nil, req)
			calls, sends := rig.exec.counts()
			if calls != 1 || sends != 1 || got.KernelOutcome != test.expected {
				t.Fatalf("calls %d, sends %d, result %+v", calls, sends, got)
			}
		})
	}
}
