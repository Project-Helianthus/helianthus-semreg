package call

import (
	"cmp"
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func setpointFixtureScope(direction string) (subject, qualifier, kind string) {
	if direction == "temperature" {
		return "dhw", "dhw_setpoint", "resource.domestic_hot_water"
	}
	return "room", direction + "_setpoint", "resource.room"
}

func addressedFixtureKey(direction string, room semreg.ResourceID, id semreg.Value) semreg.FactKey {
	subject, qualifier, _ := setpointFixtureScope(direction)
	key := semreg.FactKey{
		PackID: "helianthus.pack.thermal", PackVersion: "1.0.0", FactID: semreg.DefinitionID("thermal." + subject + ".setpoint_" + direction + "_value"),
		Dimensions: []semreg.Dimension{
			{ID: semreg.DefinitionID("thermal.dimension." + qualifier), Value: id},
			textDim(semreg.DefinitionID("thermal.dimension."+subject), string(room)),
		},
	}
	slices.SortFunc(key.Dimensions, func(a, b semreg.Dimension) int { return cmp.Compare(a.ID, b.ID) })
	return key
}

func addressedFixtureObservation(direction string, key semreg.FactKey, field string, value semreg.Value) initialFact {
	subject, _, _ := setpointFixtureScope(direction)
	key.FactID = semreg.DefinitionID("thermal." + subject + ".setpoint_" + direction + "_" + field)
	if field == "relation_complete" {
		key.Dimensions = slices.DeleteFunc(slices.Clone(key.Dimensions), func(dimension semreg.Dimension) bool {
			return dimension.ID != semreg.DefinitionID("thermal.dimension."+subject)
		})
	}
	return initialFact{key: key, value: value}
}

func addressedFixtureSpec(direction string, includeRelation bool) (publishSpec, driver.ValueLimits, []semreg.TypedField) {
	subject, _, kind := setpointFixtureScope(direction)
	room := semreg.ResourceID("resource:" + subject + "-1")
	id := qtyExp("2", 0, "unit.one")
	key := addressedFixtureKey(direction, room, id)
	minimum := qtyExp("28315", -2, "unit.kelvin")
	maximum := qtyExp("30315", -2, "unit.kelvin")
	step := qtyExp("5", -1, "unit.kelvin")
	modeFact := semreg.DefinitionID("thermal." + subject + ".setpoint_" + direction + "_modes")
	modes := semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
		{Namespace: modeFact, Token: "auto", Known: true},
		{Namespace: modeFact, Token: "on", Known: true},
	}}
	observations := []initialFact{
		addressedFixtureObservation(direction, key, "modes", modes),
		addressedFixtureObservation(direction, key, "minimum", minimum),
		addressedFixtureObservation(direction, key, "maximum", maximum),
		addressedFixtureObservation(direction, key, "step", step),
	}
	if includeRelation {
		observations = append(observations, addressedFixtureObservation(direction, key, "relation_complete", booleanValue(true)))
	}
	spec := publishSpec{
		name: "room-" + direction, validator: thermal.New(), operation: semreg.DefinitionID("thermal." + subject + ".operation_set_" + direction + "_setpoint"),
		resource: room, resourceKind: semreg.DefinitionID(kind), asset: "asset:room", settingKey: &key,
		initialFacts: observations, value: qtyExp("29", 1, "unit.kelvin"), skipRegister: true,
	}
	limits := driver.ValueLimits{Min: minimum.Quantity, Max: maximum.Quantity, Step: step.Quantity,
		Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{pubEvidence("observed room setpoint limits")}}
	args := []semreg.TypedField{
		{ID: semreg.DefinitionID("thermal." + subject + ".key_" + direction + "_setpoint"), Value: id},
		{ID: key.FactID, Value: qtyExp("29415", -2, "unit.kelvin")},
	}
	return spec, limits, args
}

func TestAddressedSetpointChecksExactRecordAndCurrentQualification(t *testing.T) {
	tests := []struct {
		name      string
		relation  bool
		noModes   bool
		mutate    func(*driver.OperationRequest)
		recheck   func(*driver.SettingRoute)
		wantCalls int
		want      operation.Outcome
	}{
		{name: "addressed record with same numeric ID elsewhere", relation: true, wantCalls: 1, want: operation.OutcomeAcknowledgedUnverified},
		{name: "incomplete relationship", want: operation.OutcomeRejected},
		{name: "empty list of modes", relation: true, noModes: true, want: operation.OutcomeRejected},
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
	for _, direction := range []string{"heating", "cooling", "temperature"} {
		for _, test := range tests {
			t.Run(direction+"/"+test.name, func(t *testing.T) {
				spec, limits, args := addressedFixtureSpec(direction, test.relation)
				if test.noModes {
					// The first observation is the list of modes.
					spec.initialFacts[0].value.Symbols = []semreg.Symbol{}
				}
				rig := newRig(t, spec)
				plant := rig.plant
				route := plant.settingRoute(&limits)
				wrong := route
				subject, _, _ := setpointFixtureScope(direction)
				wrong.For.Subject.ID = semreg.ResourceID("resource:" + subject + "-2")
				wrong.For.Key = addressedFixtureKey(direction, wrong.For.Subject.ID, args[0].Value)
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
}

func TestAddressedSetpointReadbackConfirmsOnlyTheSelectedRecord(t *testing.T) {
	tests := []struct {
		name          string
		id            string
		otherFunction bool
		value         semreg.Value
		expected      operation.Outcome
		withdraw      []semreg.CandidateID
	}{
		{"same record", "2", false, qtyExp("29415", -2, "unit.kelvin"), operation.OutcomeApplied, []semreg.CandidateID{"candidate:primary"}},
		{"another record with the requested value", "4", false, qtyExp("29415", -2, "unit.kelvin"), operation.OutcomeAcknowledgedUnverified, nil},
		{"opposite room function with the requested value", "2", true, qtyExp("29415", -2, "unit.kelvin"), operation.OutcomeAcknowledgedUnverified, nil},
		{"same record rounded by owner", "2", false, qtyExp("294", 0, "unit.kelvin"), operation.OutcomeConflict, []semreg.CandidateID{"candidate:primary"}},
	}
	for _, direction := range []string{"heating", "cooling", "temperature"} {
		for _, test := range tests {
			if direction == "temperature" && test.otherFunction {
				continue
			}
			t.Run(direction+"/"+test.name, func(t *testing.T) {
				spec, limits, args := addressedFixtureSpec(direction, true)
				rig := newRig(t, spec)
				plant := rig.plant
				route := plant.settingRoute(&limits)
				before := plant.snapshot
				req := plant.request(args, 20*time.Second)
				observedDirection := direction
				if test.otherFunction {
					observedDirection = map[string]string{"heating": "cooling", "cooling": "heating"}[direction]
				}
				key := addressedFixtureKey(observedDirection, plant.resource, qtyExp(test.id, 0, "unit.one"))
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
}
