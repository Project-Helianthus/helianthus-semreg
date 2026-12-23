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

func TestZoneSetpointAdmitsAndConfirmsSelectedValue(t *testing.T) {
	spec := thermalSpec()
	spec.skipRegister = true
	rig := newRig(t, spec)
	route := rig.plant.settingRoute(zoneLimits())
	if _, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec); err != nil {
		t.Fatal(err)
	}
	rig.use([]driver.SettingRoute{route})
	target := qtyExp("29465", -2, "unit.kelvin")
	request := rig.plant.request([]semreg.TypedField{{ID: route.For.Key.FactID, Value: target}}, 20*time.Second)
	rig.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
		want := operation.ExpectedEffect{
			Rule: semreg.DefinitionRef{Pack: request.Operation.Pack, Version: request.Operation.Version, ID: "thermal.effect.set_temperature"},
			Fact: route.For.Key, Operator: semreg.PredicateEqual, Expected: target,
		}
		if dispatch.Route != route.Route || !reflect.DeepEqual(dispatch.ExpectedEffect, want) {
			t.Fatalf("dispatch route or effect differs from selected target: %+v", dispatch)
		}
		later := rig.plant.laterFactReplacing(route.For.Key, target, rig.now.Add(3*time.Second),
			"candidate:zone-readback", "2", []semreg.CandidateID{"candidate:primary"})
		return readbackCompletion(dispatch, later, "candidate:zone-readback", "2", rig.now.Add(4*time.Second), operation.OutcomeApplied), nil
	}
	result := rig.invoke(nil, request)
	calls, sends := rig.exec.counts()
	if result.KernelOutcome != operation.OutcomeApplied || calls != 1 || sends != 1 {
		t.Fatalf("selected zone target: %+v, calls %d, sends %d", result, calls, sends)
	}
}

func zoneLimits() *driver.ValueLimits {
	return &driver.ValueLimits{
		Min: qtyExp("28815", -2, "unit.kelvin").Quantity, Max: qtyExp("29815", -2, "unit.kelvin").Quantity,
		Step: qtyExp("5", -1, "unit.kelvin").Quantity, Origin: driver.LimitDeviceQuery,
		Evidence: []semreg.EvidenceRef{pubEvidence("zone-setting-limits")},
	}
}

// A route without a complete range sends the requested temperature. A published
// minimum or maximum still refuses a value beyond it. The published value of
// the capability is 293.15 K and decides nothing.
func TestZoneSetpointWithoutACompleteRangeSendsTheRequestedValue(t *testing.T) {
	kelvin := func(centi string) *semreg.Quantity { return qtyExp(centi, -2, "unit.kelvin").Quantity }
	limits := func(min, max, step *semreg.Quantity) *driver.ValueLimits {
		return &driver.ValueLimits{Min: min, Max: max, Step: step, Origin: driver.LimitDeviceQuery,
			Evidence: []semreg.EvidenceRef{pubEvidence("zone-setting-limits")}}
	}
	step := qtyExp("5", -1, "unit.kelvin").Quantity
	for _, tc := range []struct {
		name   string
		limits *driver.ValueLimits
		change func(*driver.ValueLimits)
		reason string
	}{
		{name: "no limits"},
		{name: "evidence only", limits: limits(nil, nil, nil)},
		{name: "step without a range", limits: limits(nil, nil, step)},
		{name: "above the minimum", limits: limits(kelvin("28815"), nil, nil)},
		{name: "minimum and step", limits: limits(kelvin("28815"), nil, step)},
		{name: "below the maximum", limits: limits(nil, kelvin("29815"), nil)},
		{name: "maximum and step", limits: limits(nil, kelvin("29815"), step)},
		{name: "at the minimum", limits: limits(kelvin("29465"), nil, nil)},
		{name: "at the maximum", limits: limits(nil, kelvin("29465"), nil)},
		{name: "below the minimum", limits: limits(kelvin("29515"), nil, nil), reason: ReasonOutsideLimit + " min="},
		{name: "above the maximum", limits: limits(nil, kelvin("29415"), nil), reason: ReasonOutsideLimit + " max="},
		{name: "minimum in another unit", limits: limits(kelvin("28815"), nil, nil),
			change: func(l *driver.ValueLimits) { l.Min.Unit = "unit.one" }, reason: ReasonRouteMismatch},
		{name: "maximum in another unit", limits: limits(nil, kelvin("29815"), nil),
			change: func(l *driver.ValueLimits) { l.Max.Unit = "unit.one" }, reason: ReasonRouteMismatch},
		{name: "limits without evidence", limits: limits(nil, kelvin("29815"), nil),
			change: func(l *driver.ValueLimits) { l.Evidence = nil }, reason: ReasonRouteMismatch},
		{name: "limits of unknown origin", limits: limits(kelvin("28815"), nil, nil),
			change: func(l *driver.ValueLimits) { l.Origin = "unknown" }, reason: ReasonRouteMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := thermalSpec()
			spec.skipRegister = true
			rig := newRig(t, spec)
			route := rig.plant.settingRoute(tc.limits)
			if _, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec); err != nil {
				t.Fatal(err)
			}
			if tc.change != nil {
				tc.change(route.Limits)
			}
			rig.use([]driver.SettingRoute{route})
			target := qtyExp("29465", -2, "unit.kelvin")
			arguments := []semreg.TypedField{{ID: route.For.Key.FactID, Value: target}}
			result := rig.invoke(nil, rig.plant.request(arguments, 20*time.Second))
			if tc.reason != "" {
				assertIdle(t, rig.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, tc.reason)
				return
			}
			calls, sends := rig.exec.counts()
			if result.KernelOutcome != operation.OutcomeAcknowledgedUnverified || calls != 1 || sends != 1 ||
				!reflect.DeepEqual(rig.exec.last.Request.Arguments, arguments) ||
				!reflect.DeepEqual(rig.exec.last.ExpectedEffect.Expected, target) {
				t.Fatalf("requested zone target: %+v, calls %d, sends %d, dispatch %+v", result, calls, sends, rig.exec.last)
			}
		})
	}
}

// A complete range keeps its step for a zone, also for the published value.
func TestZoneSetpointWithACompleteRangeKeepsItsStep(t *testing.T) {
	for _, tc := range []struct {
		name   string
		target semreg.Value
	}{
		{"new value", qtyExp("2944", -1, "unit.kelvin")},
		{"published value", zoneTemperature()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := thermalSpec()
			spec.skipRegister = true
			rig := newRig(t, spec)
			limits := zoneLimits()
			limits.Step = qtyExp("3", -1, "unit.kelvin").Quantity
			route := rig.plant.settingRoute(limits)
			if _, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec); err != nil {
				t.Fatal(err)
			}
			rig.use([]driver.SettingRoute{route})
			result := rig.invoke(nil, rig.plant.request([]semreg.TypedField{{ID: route.For.Key.FactID, Value: tc.target}}, 20*time.Second))
			assertIdle(t, rig.exec)
			assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonOutsideLimit+" step=")
		})
	}
}

func TestZoneSetpointRefusesInexactRouteAndUnqualifiedLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*driver.SettingRoute)
		reason string
	}{
		{"wrong subject", func(r *driver.SettingRoute) { r.For.Subject.ID = "resource:zone:other" }, ReasonRouteMismatch},
		{"wrong dimension value", func(r *driver.SettingRoute) {
			r.For.Key.Dimensions = []semreg.Dimension{textDim("thermal.dimension.zone", "resource:zone:other")}
		}, ReasonNoRoute},
		{"wrong dimension ID", func(r *driver.SettingRoute) {
			r.For.Key.Dimensions[0].ID = "thermal.dimension.room"
		}, ReasonNoRoute},
		{"extra dimension", func(r *driver.SettingRoute) {
			r.For.Key.Dimensions = append([]semreg.Dimension{textDim("thermal.dimension.extra", "extra")}, r.For.Key.Dimensions...)
		}, ReasonRouteMismatch},
		{"wrong pack", func(r *driver.SettingRoute) { r.For.Key.PackID = "helianthus.pack.storage" }, ReasonRouteMismatch},
		{"wrong version", func(r *driver.SettingRoute) { r.For.Key.PackVersion = "1.1.0" }, ReasonRouteMismatch},
		{"wrong fact", func(r *driver.SettingRoute) { r.For.Key.FactID = "thermal.setpoint.occupied_heating" }, ReasonNoRoute},
		{"non-temperature bound", func(r *driver.SettingRoute) { r.Limits.Max.Unit = "unit.one" }, ReasonRouteMismatch},
		{"inverted bounds", func(r *driver.SettingRoute) { r.Limits.Min, r.Limits.Max = r.Limits.Max, r.Limits.Min }, ReasonRouteMismatch},
		{"non-temperature step", func(r *driver.SettingRoute) { r.Limits.Step.Unit = "unit.one" }, ReasonRouteMismatch},
		{"nonpositive step", func(r *driver.SettingRoute) { r.Limits.Step.Number.Coefficient = "-5" }, ReasonRouteMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := thermalSpec()
			spec.skipRegister = true
			rig := newRig(t, spec)
			route := rig.plant.settingRoute(zoneLimits())
			route.For.Key.Dimensions = append([]semreg.Dimension(nil), route.For.Key.Dimensions...)
			tc.change(&route)
			route.Owner.For = route.For
			if _, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec); err != nil {
				t.Fatal(err)
			}
			rig.use([]driver.SettingRoute{route})
			request := rig.plant.request([]semreg.TypedField{{ID: rig.plant.operation.Argument.ID, Value: qtyExp("29465", -2, "unit.kelvin")}}, 20*time.Second)
			result := rig.invoke(nil, request)
			assertIdle(t, rig.exec)
			assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, tc.reason)
		})
	}
}
