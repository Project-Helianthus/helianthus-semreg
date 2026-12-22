package call

import (
	"context"
	"encoding/json"
	"math/big"
	"reflect"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
)

func powerLimitSpecs() []publishSpec {
	open := []semreg.TypedField{}
	return []publishSpec{
		{name: "inverter", validator: pv.New(), operation: "pv.operation.set_active_power_limit",
			resource: "resource:inverter:01", asset: "asset:pv", value: wattExp("5", 3), constraints: open, skipRegister: true},
		{name: "charge", validator: storage.New(), operation: "storage.operation.set_charge_limit",
			resource: "resource:interface:01", asset: "asset:storage", value: wattExp("5", 3), constraints: open, skipRegister: true},
		{name: "discharge", validator: storage.New(), operation: "storage.operation.set_discharge_limit",
			resource: "resource:interface:01", asset: "asset:storage", value: wattExp("5", 3), constraints: open, skipRegister: true},
	}
}

func stepLimits(min, max, step *semreg.Quantity) *driver.ValueLimits {
	return &driver.ValueLimits{Min: min, Max: max, Step: step, Origin: driver.LimitDeviceQuery,
		Evidence: []semreg.EvidenceRef{pubEvidence("power-limit-step")}}
}

// limitRig publishes one setting whose only route carries the given limits.
func limitRig(t *testing.T, spec publishSpec, limits *driver.ValueLimits) *rig {
	t.Helper()
	spec.skipRegister = true
	rig := newRig(t, spec)
	route := rig.plant.settingRoute(limits)
	unregister, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unregister)
	rig.use([]driver.SettingRoute{route})
	return rig
}

func (r *rig) limitRequest(value semreg.Value) driver.OperationRequest {
	return r.plant.request([]semreg.TypedField{{ID: r.plant.operation.Argument.ID, Value: value}}, 20*time.Second)
}

// confirmWith makes the executor read back value after its write.
func (r *rig) confirmWith(value semreg.Value) {
	later := r.plant.laterFactReplacing(r.plant.argumentFact, value, r.now.Add(3*time.Second), "candidate:effect", "2",
		[]semreg.CandidateID{"candidate:primary"})
	r.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
		return readbackCompletion(dispatch, later, "candidate:effect", "2", r.now.Add(4*time.Second), operation.OutcomeApplied), nil
	}
}

func assertDispatched(t *testing.T, rig *rig, want semreg.Value) {
	t.Helper()
	calls, sends := rig.exec.counts()
	if calls != 1 || sends != 1 {
		t.Fatalf("executor calls %d sends %d", calls, sends)
	}
	dispatch, intent := rig.exec.last, rig.owner.intent()
	arguments := []semreg.TypedField{{ID: rig.plant.operation.Argument.ID, Value: want}}
	if !reflect.DeepEqual(intent.Arguments, arguments) || !reflect.DeepEqual(intent.ExpectedEffect.Expected, want) {
		t.Fatalf("operation arguments %+v effect %+v, want %+v", intent.Arguments, intent.ExpectedEffect.Expected, want)
	}
	if !reflect.DeepEqual(dispatch.Request.Arguments, arguments) || !reflect.DeepEqual(dispatch.ExpectedEffect.Expected, want) {
		t.Fatalf("dispatch arguments %+v effect %+v, want %+v", dispatch.Request.Arguments, dispatch.ExpectedEffect.Expected, want)
	}
}

func TestPowerLimitBetweenStepsIsAppliedAndConfirmed(t *testing.T) {
	t.Parallel()
	for _, spec := range powerLimitSpecs() {
		for _, callBound := range []bool{false, true} {
			name := spec.name + "/finite"
			if callBound {
				name = spec.name + "/call bound"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := limitRig(t, spec, stepLimits(nil, wattExp("8", 3).Quantity, watt("8").Quantity))
				request := rig.limitRequest(watt("3333"))
				before, err := json.Marshal(request)
				if err != nil {
					t.Fatal(err)
				}
				rig.confirmWith(watt("3328"))
				var result driver.OperationResult
				if callBound {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					bound := request
					bound.Timeout = 0
					if result, err = rig.router.InvokeCallBound(ctx, bound); err != nil {
						t.Fatal(err)
					}
				} else {
					result = rig.invoke(nil, request)
				}
				assertDispatched(t, rig, watt("3328"))
				if result.Status != StatusReadbackConfirmed || result.KernelOutcome != operation.OutcomeApplied ||
					result.ReadbackRelation != operation.ReadbackConfirms {
					t.Fatalf("result %+v", result)
				}
				if after, err := json.Marshal(request); err != nil || string(after) != string(before) {
					t.Fatalf("the caller's request changed to %s", after)
				}
			})
		}
	}
}

func TestPowerLimitReadbackOfTheCallersValueIsNotConfirmed(t *testing.T) {
	t.Parallel()
	rig := limitRig(t, powerLimitSpecs()[0], stepLimits(nil, nil, watt("8").Quantity))
	request := rig.limitRequest(watt("3333"))
	rig.confirmWith(watt("3333"))
	if result := rig.invoke(nil, request); result.Status != StatusFailed || result.KernelOutcome != operation.OutcomeConflict {
		t.Fatalf("result %+v", result)
	}
}

func TestPowerLimitBoundsApplyToTheCallersValue(t *testing.T) {
	t.Parallel()
	for _, spec := range powerLimitSpecs() {
		for _, tc := range []struct {
			name, watts string
			min, max    *semreg.Quantity
			reason      string
		}{
			{"above maximum", "8004", nil, wattExp("8", 3).Quantity, "max=8e3 unit.watt origin=device_query"},
			{"below minimum", "99", wattExp("1", 2).Quantity, nil, "min=1e2 unit.watt origin=device_query"},
			{"far below minimum", "1", wattExp("1", 2).Quantity, nil, "min=1e2 unit.watt origin=device_query"},
		} {
			t.Run(spec.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := limitRig(t, spec, stepLimits(tc.min, tc.max, watt("8").Quantity))
				result := rig.invoke(nil, rig.limitRequest(watt(tc.watts)))
				assertIdle(t, rig.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, tc.reason)
			})
		}
	}
}

func TestPowerLimitThePackRefusesStaysRefused(t *testing.T) {
	t.Parallel()
	inverter := powerLimitSpecs()[0]
	for _, tc := range []struct {
		name   string
		value  semreg.Value
		reason semreg.ErrorID
	}{
		{"above the pack maximum", watt("10000004"), semreg.BoundsExceeded},
		{"wrong unit", qty("3333", "unit.ampere"), semreg.InvalidValue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := limitRig(t, inverter, stepLimits(nil, nil, watt("8").Quantity))
			result := rig.invoke(nil, rig.limitRequest(tc.value))
			assertIdle(t, rig.exec)
			assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, string(tc.reason))
		})
	}
}

func TestRepeatedPowerLimitReturnsTheStoredResult(t *testing.T) {
	t.Parallel()
	rig := limitRig(t, powerLimitSpecs()[0], stepLimits(nil, nil, watt("8").Quantity))
	request := rig.limitRequest(watt("3333"))
	rig.confirmWith(watt("3328"))
	first := rig.invoke(nil, request)
	repeat := rig.invoke(WithDispatchMode(context.Background(), ModeReplay), request)
	assertDispatched(t, rig, watt("3328"))
	if first.Status != StatusReadbackConfirmed || !reflect.DeepEqual(repeat, first) {
		t.Fatalf("first %+v repeat %+v", first, repeat)
	}
}

func TestPowerLimitDispatchedValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		asked          semreg.Value
		min, max, step *semreg.Quantity
		want           semreg.Value
	}{
		{name: "on the step", asked: watt("3328"), step: watt("8").Quantity, want: watt("3328")},
		{name: "route without a step", asked: watt("3333"), max: wattExp("8", 3).Quantity, want: watt("3333")},
		{name: "step counts from the minimum", asked: wattExp("334", 1), min: watt("5").Quantity, step: watt("8").Quantity, want: watt("3333")},
		{name: "on the step from the minimum", asked: watt("3333"), min: watt("5").Quantity, step: watt("8").Quantity, want: watt("3333")},
		{name: "at the minimum", asked: watt("5"), min: watt("5").Quantity, step: watt("8").Quantity, want: watt("5")},
		{name: "maximum off the step", asked: watt("8004"), max: watt("8004").Quantity, step: watt("8").Quantity, want: wattExp("8", 3)},
		{name: "below the first step", asked: watt("7"), step: watt("8").Quantity, want: watt("0")},
		{name: "fractional step", asked: wattExp("333339", -2), step: wattExp("1", -1).Quantity, want: wattExp("33333", -1)},
		{name: "canonical exponent", asked: watt("3333"), step: wattExp("1", 2).Quantity, want: wattExp("33", 2)},
	} {
		for _, spec := range powerLimitSpecs() {
			t.Run(spec.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := limitRig(t, spec, stepLimits(tc.min, tc.max, tc.step))
				if result := rig.invoke(nil, rig.limitRequest(tc.asked)); result.Status != StatusProtocolAck {
					t.Fatalf("result %+v", result)
				}
				assertDispatched(t, rig, tc.want)
			})
		}
	}
	t.Run("route without limits", func(t *testing.T) {
		t.Parallel()
		rig := limitRig(t, powerLimitSpecs()[0], nil)
		if result := rig.invoke(nil, rig.limitRequest(watt("3333"))); result.Status != StatusProtocolAck {
			t.Fatalf("result %+v", result)
		}
		assertDispatched(t, rig, watt("3333"))
	})
}

func TestPowerLimitStepLeavesOtherRequestsUnchanged(t *testing.T) {
	t.Parallel()
	t.Run("release", func(t *testing.T) {
		t.Parallel()
		rig := limitRig(t, powerLimitSpecs()[0], stepLimits(nil, nil, watt("8").Quantity))
		request := rig.limitRequest(booleanValue(false))
		if result := rig.invoke(nil, request); result.Status != StatusProtocolAck {
			t.Fatalf("result %+v", result)
		}
		calls, _ := rig.exec.counts()
		if calls != 1 || !reflect.DeepEqual(rig.exec.last.Request, request) {
			t.Fatalf("calls %d request %+v", calls, rig.exec.last.Request)
		}
	})
	export := powerLimitSpecs()[0]
	export.name, export.operation, export.resource = "export", "pv.operation.set_export_limit", "resource:system:01"
	for _, tc := range []struct {
		name  string
		spec  publishSpec
		value semreg.Value
		step  *semreg.Quantity
	}{
		{"export limit", export, watt("3333"), watt("8").Quantity},
		{"allocated current", evseSpec(ampere("15")), ampere("15"), ampere("2").Quantity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := limitRig(t, tc.spec, stepLimits(nil, nil, tc.step))
			if result := rig.invoke(nil, rig.limitRequest(tc.value)); result.Status != StatusProtocolAck {
				t.Fatalf("result %+v", result)
			}
			assertDispatched(t, rig, tc.value)
		})
	}
}

func TestPowerLimitRouteWithoutAUsableStepSendsNothing(t *testing.T) {
	t.Parallel()
	charge := powerLimitSpecs()[1]
	for _, tc := range []struct {
		name      string
		asked     semreg.Value
		min, step *semreg.Quantity
	}{
		{"zero step", watt("3333"), nil, watt("0").Quantity},
		{"negative step", watt("3333"), nil, watt("-8").Quantity},
		{"malformed step", watt("3333"), nil, watt("08").Quantity},
		{"step in another unit", watt("3333"), nil, qty("8", "unit.ampere").Quantity},
		{"minimum in another unit", watt("3333"), qty("5", "unit.ampere").Quantity, watt("8").Quantity},
		{"malformed minimum", watt("3333"), watt("x").Quantity, watt("8").Quantity},
		// The greatest value on the step is 10^37, beyond the exponent range.
		{"grid value no decimal holds", wattExp("10000000000000000001", 18), nil, wattExp("5", 18).Quantity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := limitRig(t, charge, stepLimits(tc.min, nil, tc.step))
			result := rig.invoke(nil, rig.limitRequest(tc.asked))
			assertIdle(t, rig.exec)
			assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonRouteMismatch)
		})
	}
}

func TestExactDecimalNeverRounds(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value *big.Rat
		want  semreg.Decimal
		exact bool
	}{
		{"zero", new(big.Rat), semreg.Decimal{Coefficient: "0"}, true},
		{"trailing zeros", big.NewRat(3300, 1), semreg.Decimal{Coefficient: "33", Exponent10: 2}, true},
		{"negative fraction", big.NewRat(-5, 4), semreg.Decimal{Coefficient: "-125", Exponent10: -2}, true},
		{"finest", decimalRat(semreg.Decimal{Coefficient: "1", Exponent10: -18}), semreg.Decimal{Coefficient: "1", Exponent10: -18}, true},
		{"coarsest", decimalRat(semreg.Decimal{Coefficient: "1", Exponent10: 18}), semreg.Decimal{Coefficient: "1", Exponent10: 18}, true},
		{"one third", big.NewRat(1, 3), semreg.Decimal{}, false},
		{"finer than the type", decimalRat(semreg.Decimal{Coefficient: "1", Exponent10: -19}), semreg.Decimal{}, false},
		{"coarser than the type", decimalRat(semreg.Decimal{Coefficient: "1", Exponent10: 19}), semreg.Decimal{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, exact := exactDecimal(tc.value)
			if exact != tc.exact || exact && got != tc.want {
				t.Fatalf("got %+v exact %t", got, exact)
			}
		})
	}
}
