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
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func textValueOf(text string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueText, Text: &text}
}

func timeValue(seconds int64) semreg.Value {
	at := timePoint(time.Unix(seconds, 0))
	return semreg.Value{Kind: semreg.ValueTime, Time: &at}
}

func symbolValue(namespace semreg.DefinitionID, token string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: namespace, Token: token, Known: true}}
}

func symbolsValue(namespace semreg.DefinitionID, token string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{{Namespace: namespace, Token: token, Known: true}}}
}

func field(id semreg.DefinitionID, value semreg.Value) semreg.TypedField {
	return semreg.TypedField{ID: id, Value: value}
}

type keyedCase struct {
	validator semreg.PackValidator
	operation semreg.DefinitionID
	// kind is the subject kind, where the catalog names only its class.
	kind semreg.DefinitionID
	// qualifiers are the dimensions of the fact beside its subject.
	qualifiers []semreg.Dimension
	// arguments hold every declared argument and parameter in canonical order.
	arguments []semreg.TypedField
}

func quantityDimension(id semreg.DefinitionID, coefficient string) semreg.Dimension {
	return semreg.Dimension{ID: id, Value: qty(coefficient, "unit.one")}
}

func symbolDimension(id semreg.DefinitionID, token string) semreg.Dimension {
	return semreg.Dimension{ID: id, Value: symbolValue(id, token)}
}

// keyedCases are the operations whose fact is qualified beside its subject and
// whose arguments name no qualifier.
func keyedCases() []keyedCase {
	energy, heat, charger := energymanagement.New(), thermal.New(), evse.New()
	sequence := []semreg.Dimension{textDim("energy.dimension.sequence", "sequence-1")}
	control := []semreg.Dimension{textDim("energy.dimension.direct_control_timestamp", "timestamp-1")}
	return []keyedCase{
		{validator: energy, operation: "energy.operation.adjust_start_time", kind: "resource.heat_generator",
			qualifiers: []semreg.Dimension{symbolDimension("energy.dimension.series", "charging_plan")},
			arguments: []semreg.TypedField{
				field("energy.esa.request_cause", symbolValue("energy.esa.request_cause", "local_optimization")),
				field("energy.series.start", timeValue(1_700_003_600)),
			}},
		{validator: energy, operation: "energy.operation.schedule_sequence", kind: "resource.heat_generator", qualifiers: sequence,
			arguments: []semreg.TypedField{field("energy.sequence.scheduled_start", timeValue(1_700_003_600))}},
		{validator: energy, operation: "energy.operation.set_direct_control_activity_state", kind: "resource.heat_generator", qualifiers: control,
			arguments: []semreg.TypedField{field("energy.direct_control.activity_state", symbolValue("energy.direct_control.activity_state", "paused"))}},
		{validator: energy, operation: "energy.operation.set_direct_control_energy", kind: "resource.heat_generator", qualifiers: control,
			arguments: []semreg.TypedField{field("energy.direct_control.energy", qtyExp("36", 2, "unit.joule"))}},
		{validator: energy, operation: "energy.operation.set_direct_control_energy_mode", kind: "resource.heat_generator", qualifiers: control,
			arguments: []semreg.TypedField{field("energy.direct_control.energy_mode", textValueOf("consume"))}},
		{validator: energy, operation: "energy.operation.set_direct_control_power", kind: "resource.heat_generator", qualifiers: control,
			arguments: []semreg.TypedField{field("energy.direct_control.power", wattExp("12", 2))}},
		{validator: energy, operation: "energy.operation.set_sequence_state", kind: "resource.heat_generator", qualifiers: sequence,
			arguments: []semreg.TypedField{field("energy.sequence.state", symbolValue("energy.sequence.state", "paused"))}},
		{validator: energy, operation: "energy.operation.write_incentive_slot", kind: "resource.tariff",
			qualifiers: []semreg.Dimension{quantityDimension("energy.dimension.incentive", "1"),
				quantityDimension("energy.dimension.slot", "2"), quantityDimension("energy.dimension.tier", "3")},
			arguments: []semreg.TypedField{
				field("energy.incentive.boundary_lower", wattExp("1", 3)),
				field("energy.incentive.boundary_upper", wattExp("2", 3)),
				field("energy.incentive.incentive_kind", symbolValue("energy.incentive.incentive_kind", "absolute_cost")),
				field("energy.incentive.incentive_value", qtyExp("5", -8, "unit.currency_per_joule")),
				field("energy.incentive.slot_end", timeValue(1_700_007_200)),
				field("energy.incentive.slot_start", timeValue(1_700_003_600)),
				field("energy.incentive.tier_kind", symbolValue("energy.incentive.tier_kind", "fixed_cost")),
			}},
		{validator: charger, operation: "evse.operation.set_target",
			qualifiers: []semreg.Dimension{quantityDimension("evse.dimension.target", "1"),
				quantityDimension("evse.dimension.target_schedule", "2")},
			arguments: []semreg.TypedField{
				field("evse.target.added_energy", qtyExp("36", 6, "unit.joule")),
				field("evse.target.days", symbolsValue("evse.target.days", "monday")),
				field("evse.target.state_of_charge", qtyExp("8", -1, "unit.ratio")),
				field("evse.target.time_of_day", qtyExp("252", 2, "unit.second")),
			}},
		{validator: heat, operation: "thermal.operation.set_preset",
			qualifiers: []semreg.Dimension{textDim("thermal.dimension.preset", "preset-1")},
			arguments: []semreg.TypedField{
				field("thermal.preset.cooling_setpoint", qtyExp("29815", -2, "unit.kelvin")),
				field("thermal.preset.heating_setpoint", qtyExp("29315", -2, "unit.kelvin")),
				field("thermal.preset.name", textValueOf("Evening")),
				field("thermal.preset.scenario", symbolValue("thermal.preset.scenario", "occupied")),
			}},
		{validator: heat, operation: "thermal.operation.set_program_entry", kind: "resource.zone",
			qualifiers: []semreg.Dimension{quantityDimension("thermal.dimension.program_entry", "1"),
				textDim("thermal.dimension.time_program", "program-1")},
			arguments: []semreg.TypedField{
				field("thermal.program.entry_cooling_setpoint", qtyExp("29815", -2, "unit.kelvin")),
				field("thermal.program.entry_days", symbolsValue("thermal.program.entry_days", "monday")),
				field("thermal.program.entry_end", qtyExp("288", 2, "unit.second")),
				field("thermal.program.entry_heating_setpoint", qtyExp("29315", -2, "unit.kelvin")),
				field("thermal.program.entry_preset", textValueOf("preset-1")),
				field("thermal.program.entry_start", qtyExp("216", 2, "unit.second")),
				field("thermal.program.entry_state", symbolValue("thermal.program.entry_state", "on")),
				field("thermal.program.entry_system_mode", symbolValue("thermal.program.entry_system_mode", "heat")),
			}},
		{validator: heat, operation: "thermal.operation.set_suggestion",
			qualifiers: []semreg.Dimension{quantityDimension("thermal.dimension.suggestion", "1")},
			arguments: []semreg.TypedField{
				field("thermal.suggestion.active", booleanValue(true)),
				field("thermal.suggestion.effective_time", timeValue(1_700_003_600)),
				field("thermal.suggestion.expiration", timeValue(1_700_007_200)),
				field("thermal.suggestion.preset", textValueOf("preset-1")),
			}},
	}
}

// newKeyedRig publishes the setting of one case and registers its executor.
func newKeyedRig(t *testing.T, tc keyedCase) (*rig, driver.SettingRoute, semreg.Value) {
	t.Helper()
	pack := tc.validator.Pack()
	op, ok := findOperation(semreg.DefinitionRef{Pack: pack, ID: tc.operation, Version: pack.Version})
	if !ok {
		t.Fatalf("operation %s is not composed", tc.operation)
	}
	requested := indexArgs(tc.arguments)[op.Argument.ID].Value
	const resource semreg.ResourceID = "resource:keyed:1"
	dimensions := append([]semreg.Dimension{textDim(fieldDimension(pack, op.Argument.ID), string(resource))}, tc.qualifiers...)
	slices.SortFunc(dimensions, func(a, b semreg.Dimension) int { return cmp.Compare(a.ID, b.ID) })
	key := semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: op.Argument.ID, Dimensions: dimensions}
	// An Energy Management capability declares no constraint. The capability of
	// another pack here publishes the observed value of its argument.
	var constraints []semreg.TypedField
	if pack == energymanagement.New().Pack() {
		constraints = []semreg.TypedField{}
	}
	r := newRig(t, publishSpec{
		name: "keyed", validator: tc.validator, operation: tc.operation, resource: resource, resourceKind: tc.kind,
		asset: "asset:keyed", constraints: constraints, value: requested, settingKey: &key, skipRegister: true,
	})
	route := r.plant.settingRoute(&driver.ValueLimits{Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{pubEvidence("keyed-limits")}})
	if _, err := r.router.ScopeOf(r.scope).RegisterExecutor(route, r.exec); err != nil {
		t.Fatal(err)
	}
	r.use([]driver.SettingRoute{route})
	return r, route, requested
}

// confirmWithReadback makes the executor publish the requested value on the fact
// and return it as the readback.
func confirmWithReadback(r *rig, fact semreg.FactKey, value semreg.Value) {
	later := r.plant.laterFactReplacing(fact, value, r.now.Add(3*time.Second),
		"candidate:keyed-readback", "2", []semreg.CandidateID{"candidate:primary"})
	r.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
		return readbackCompletion(dispatch, later, "candidate:keyed-readback", "2", r.now.Add(4*time.Second), operation.OutcomeApplied), nil
	}
}

func TestQualifiedSettingOperationsReachTheirExecutor(t *testing.T) {
	cases := keyedCases()
	if len(cases) != 12 {
		t.Fatalf("%d cases", len(cases))
	}
	for _, tc := range cases {
		t.Run(string(tc.operation), func(t *testing.T) {
			r, route, requested := newKeyedRig(t, tc)
			op := r.plant.operation
			declared := []semreg.DefinitionID{op.Argument.ID}
			for _, parameter := range op.Parameters {
				declared = append(declared, parameter.ID)
			}
			slices.Sort(declared)
			sent := []semreg.DefinitionID{}
			for _, argument := range tc.arguments {
				sent = append(sent, argument.ID)
			}
			if !slices.Equal(sent, declared) {
				t.Fatalf("arguments %v, declared %v", sent, declared)
			}

			request := r.plant.request(tc.arguments, 20*time.Second)
			confirmWithReadback(r, route.For.Key, requested)
			result := r.invoke(nil, request)
			calls, sends := r.exec.counts()
			if calls != 1 || sends != 1 || result.Status != StatusReadbackConfirmed {
				t.Fatalf("calls %d sends %d result %+v", calls, sends, result)
			}
			want := operation.ExpectedEffect{Rule: op.Effect, Fact: route.For.Key, Operator: semreg.PredicateEqual, Expected: requested}
			if !reflect.DeepEqual(r.exec.last.ExpectedEffect, want) || !reflect.DeepEqual(r.exec.last.Request.Arguments, tc.arguments) {
				t.Fatalf("dispatch %+v, want effect %+v", r.exec.last, want)
			}
		})
	}
}

// The executor of a qualified setting is registered by binding, capability
// instance and fact key. Each field is varied below. Mutations caught: a
// registry key without the capability instance refuses the second capability;
// one without the fact key, or without one of its dimensions, refuses the
// setting that differs in that dimension; one without the binding refuses the
// second binding.
func TestQualifiedSettingsKeepTheirOwnExecutor(t *testing.T) {
	for _, tc := range keyedCases() {
		t.Run(string(tc.operation), func(t *testing.T) {
			r, route, _ := newKeyedRig(t, tc)
			others := map[string]driver.SettingRoute{}
			for i, dimension := range route.For.Key.Dimensions {
				other := route
				other.For.Key.Dimensions = slices.Clone(route.For.Key.Dimensions)
				value := &other.For.Key.Dimensions[i].Value
				switch value.Kind {
				case semreg.ValueText:
					*value = textValueOf(*value.Text + "-other")
				case semreg.ValueQuantity:
					*value = qty("9", "unit.one")
				case semreg.ValueSymbol:
					*value = symbolValue(value.Symbol.Namespace, "forecast")
				default:
					t.Fatalf("qualifier kind %s", value.Kind)
				}
				other.Owner.For = other.For
				others[string(dimension.ID)] = other
			}
			capability, binding := route, route
			capability.Route.CapabilityInstance = "cap:other"
			binding.Route.BindingID = "binding:other"
			others["capability instance"], others["binding"] = capability, binding
			for name, other := range others {
				if _, err := r.router.ScopeOf(r.scope).RegisterExecutor(other, &scriptExec{}); err != nil {
					t.Fatalf("second setting by %s: %v", name, err)
				}
			}
			if _, err := r.router.ScopeOf(r.scope).RegisterExecutor(route, &scriptExec{}); err == nil {
				t.Fatal("second owner of one setting")
			}
			if result := r.invoke(nil, r.plant.request(tc.arguments, 20*time.Second)); result.Status != StatusProtocolAck {
				t.Fatalf("result %+v", result)
			}
			if calls, sends := r.exec.counts(); calls != 1 || sends != 1 {
				t.Fatalf("the setting's own executor: calls %d sends %d", calls, sends)
			}
		})
	}
}

// A route that does not state the fact of the request, with exactly its
// dimensions, on its subject, sends nothing. Each change names the production
// mutation it catches by its reason.
func TestQualifiedSettingRefusesAnotherKey(t *testing.T) {
	const incomplete = "semantic.operation.reason.admission:invalid_value"
	for _, tc := range keyedCases() {
		t.Run(string(tc.operation), func(t *testing.T) {
			r, route, _ := newKeyedRig(t, tc)
			subject := fieldDimension(tc.validator.Pack(), r.plant.operation.Argument.ID)
			isSubject := func(d semreg.Dimension) bool { return d.ID == subject }
			for _, change := range []struct {
				name, reason string
				edit         func(*driver.SettingRoute)
			}{
				{"missing qualifiers", incomplete, func(route *driver.SettingRoute) {
					route.For.Key.Dimensions = slices.DeleteFunc(route.For.Key.Dimensions, func(d semreg.Dimension) bool { return !isSubject(d) })
				}},
				{"extra dimension", incomplete, func(route *driver.SettingRoute) {
					route.For.Key.Dimensions = append([]semreg.Dimension{textDim("a.dimension.extra", "extra")}, route.For.Key.Dimensions...)
				}},
				{"other subject", ReasonNoRoute, func(route *driver.SettingRoute) { route.For.Subject.ID = "resource:keyed:2" }},
				{"other subject dimension", ReasonNoRoute, func(route *driver.SettingRoute) {
					route.For.Key.Dimensions[slices.IndexFunc(route.For.Key.Dimensions, isSubject)].Value = textValueOf("resource:keyed:2")
				}},
				{"other pack", ReasonNoRoute, func(route *driver.SettingRoute) { route.For.Key.PackID = "helianthus.pack.storage" }},
				{"other pack version", ReasonNoRoute, func(route *driver.SettingRoute) { route.For.Key.PackVersion = "1.1.0" }},
				{"other fact", ReasonNoRoute, func(route *driver.SettingRoute) { route.For.Key.FactID = "thermal.status.maintenance" }},
				{"limits without evidence", ReasonNoRoute, func(route *driver.SettingRoute) {
					limits := *route.Limits
					limits.Evidence = nil
					route.Limits = &limits
				}},
			} {
				changed := route
				changed.For.Key.Dimensions = slices.Clone(route.For.Key.Dimensions)
				change.edit(&changed)
				changed.Owner.For = changed.For
				r.use([]driver.SettingRoute{changed})
				result := r.invoke(nil, r.plant.request(tc.arguments, 20*time.Second))
				assertIdle(t, r.exec)
				if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent || result.Reason != change.reason {
					t.Fatalf("%s: %+v", change.name, result)
				}
			}
		})
	}
}

// The router holds a qualified setting to the key of its route: an intent owner
// cannot replace it, a route that changes before dispatch stops the request, and
// the service must be the one of the operation. Mutations caught: the keyed
// operations left out of the owner check, of the dispatch recheck or of the
// service check.
func TestQualifiedSettingIsHeldToItsRoute(t *testing.T) {
	for _, tc := range keyedCases() {
		t.Run(string(tc.operation), func(t *testing.T) {
			t.Run("owner replaces the key", func(t *testing.T) {
				r, _, _ := newKeyedRig(t, tc)
				r.owner.inner = shortKeyOwner{inner: r.owner.inner}
				result := r.invoke(nil, r.plant.request(tc.arguments, 20*time.Second))
				assertIdle(t, r.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonOwnerAltered)
			})
			t.Run("route changes before dispatch", func(t *testing.T) {
				r, route, _ := newKeyedRig(t, tc)
				later := route
				later.Limits = &driver.ValueLimits{Origin: driver.LimitSpecification, Evidence: route.Limits.Evidence}
				r.capture.reset([]driver.SemanticCut{
					r.plant.cut([]driver.SettingRoute{route}, r.plant.snapshot),
					r.plant.cut([]driver.SettingRoute{later}, r.plant.snapshot),
				})
				result := r.invoke(nil, r.plant.request(tc.arguments, 20*time.Second))
				assertIdle(t, r.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonGuardChanged)
			})
			t.Run("another service", func(t *testing.T) {
				r, route, _ := newKeyedRig(t, tc)
				snapshot := r.plant.snapshot
				snapshot.Services = slices.Clone(snapshot.Services)
				snapshot.Services[0].Definition.ID = "thermal.service.other"
				r.use([]driver.SettingRoute{route}, snapshot)
				result := r.invoke(nil, r.plant.request(tc.arguments, 20*time.Second))
				assertIdle(t, r.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonRouteMismatch)
			})
		})
	}
}

// shortKeyOwner drops the last dimension of the expected fact.
type shortKeyOwner struct{ inner IntentOwner }

func (o shortKeyOwner) Complete(ctx context.Context, draft Draft) (operation.Intent, error) {
	intent, err := o.inner.Complete(ctx, draft)
	intent.ExpectedEffect.Fact.Dimensions = slices.Clone(intent.ExpectedEffect.Fact.Dimensions[:len(intent.ExpectedEffect.Fact.Dimensions)-1])
	return intent, err
}

func setLabelSpec() publishSpec {
	return publishSpec{
		name: "label", validator: equipment.New(), operation: "equipment.operation.set_label",
		resource: "resource:equipment:1", resourceKind: "resource.equipment", asset: "asset:equipment",
		constraints: []semreg.TypedField{}, value: textValueOf("Hall"),
	}
}

func setLabelArguments() []semreg.TypedField {
	return []semreg.TypedField{
		field("equipment.label.description", textValueOf("Ground floor")),
		field("equipment.label.name", textValueOf("Kitchen")),
	}
}

func TestSetLabelReachesItsExecutor(t *testing.T) {
	r := newRig(t, setLabelSpec())
	result := r.invoke(nil, r.plant.request(setLabelArguments(), 20*time.Second))
	calls, sends := r.exec.counts()
	if calls != 1 || sends != 1 || result.Status != StatusProtocolAck || !reflect.DeepEqual(r.exec.last.Request.Arguments, setLabelArguments()) {
		t.Fatalf("calls %d sends %d result %+v dispatch %+v", calls, sends, result, r.exec.last)
	}
}

// A call-bound request has no absolute deadline. Admission and the readback of
// Energy Management and equipment accept it, as those of the other packs do.
func TestCallBoundOperationsOfEveryPackReachTheirExecutor(t *testing.T) {
	for _, tc := range []struct {
		name      string
		spec      publishSpec
		arguments []semreg.TypedField
	}{
		{"energy management", heatPumpLimitSpec(), heatPumpLimitArguments(true, watt("3219"))},
		{"equipment", setLabelSpec(), setLabelArguments()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, tc.spec)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			request := r.plant.request(tc.arguments, 0)
			argument := indexArgs(tc.arguments)[r.plant.operation.Argument.ID]
			confirmWithReadback(r, r.plant.argumentFact, argument.Value)
			result, err := r.router.InvokeCallBound(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			calls, sends := r.exec.counts()
			if calls != 1 || sends != 1 || result.Status != StatusReadbackConfirmed {
				t.Fatalf("calls %d sends %d result %+v", calls, sends, result)
			}
			if intent := r.owner.intent(); intent.Deadline != (semreg.TimePoint{}) {
				t.Fatalf("invented deadline %+v", intent.Deadline)
			}
		})
	}
}

// The efficiency field is in metre per joule, so the operation takes a new
// value as every other setting does.
func TestSetVehicleEfficiencyReachesItsExecutor(t *testing.T) {
	efficiency := func(coefficient string) semreg.Value { return qtyExp(coefficient, -7, "unit.metre_per_joule") }
	r := newRig(t, publishSpec{
		name: "efficiency", validator: evse.New(), operation: "evse.operation.set_vehicle_efficiency",
		resource: "resource:vehicle:1", asset: "asset:vehicle", value: efficiency("15"),
	})
	arguments := []semreg.TypedField{field("evse.vehicle.approximate_efficiency", efficiency("17"))}
	request := r.plant.request(arguments, 20*time.Second)
	confirmWithReadback(r, r.plant.argumentFact, efficiency("17"))
	result := r.invoke(nil, request)
	calls, sends := r.exec.counts()
	if calls != 1 || sends != 1 || result.Status != StatusReadbackConfirmed || !reflect.DeepEqual(r.exec.last.Request.Arguments, arguments) {
		t.Fatalf("calls %d sends %d result %+v dispatch %+v", calls, sends, result, r.exec.last)
	}
}
