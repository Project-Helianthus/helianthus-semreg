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

func TestZoneSetpointCurrentTargetRespectsAvailableLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits *driver.ValueLimits
		reason string
	}{
		{name: "no limits"},
		{name: "one-sided bounds include current target", limits: &driver.ValueLimits{
			Min: qtyExp("28815", -2, "unit.kelvin").Quantity, Origin: driver.LimitSpecification,
			Evidence: []semreg.EvidenceRef{pubEvidence("zone-minimum")},
		}},
		{name: "one-sided bound excludes current target", limits: &driver.ValueLimits{
			Max: qtyExp("29215", -2, "unit.kelvin").Quantity, Origin: driver.LimitSpecification,
			Evidence: []semreg.EvidenceRef{pubEvidence("zone-maximum")},
		}, reason: ReasonOutsideLimit},
		{name: "current target does not bypass observed step", limits: &driver.ValueLimits{
			Min: qtyExp("28815", -2, "unit.kelvin").Quantity, Max: qtyExp("29815", -2, "unit.kelvin").Quantity,
			Step: qtyExp("3", -1, "unit.kelvin").Quantity, Origin: driver.LimitDeviceQuery,
			Evidence: []semreg.EvidenceRef{pubEvidence("zone-setting-limits")},
		}, reason: ReasonOutsideLimit + " step="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := thermalSpec()
			spec.skipRegister = true
			rig := newRig(t, spec)
			route := rig.plant.settingRoute(tc.limits)
			if _, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec); err != nil {
				t.Fatal(err)
			}
			rig.use([]driver.SettingRoute{route})
			current := zoneTemperature()
			request := rig.plant.request([]semreg.TypedField{{ID: route.For.Key.FactID, Value: current}}, 20*time.Second)
			result := rig.invoke(nil, request)
			if tc.reason != "" {
				assertIdle(t, rig.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, tc.reason)
				return
			}
			calls, sends := rig.exec.counts()
			if result.KernelOutcome != operation.OutcomeAcknowledgedUnverified || calls != 1 || sends != 1 {
				t.Fatalf("current zone target: %+v, calls %d, sends %d", result, calls, sends)
			}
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
		{"absent limits", func(r *driver.SettingRoute) { r.Limits = nil }, ReasonRouteMismatch},
		{"absent minimum", func(r *driver.SettingRoute) { r.Limits.Min = nil }, ReasonRouteMismatch},
		{"absent maximum", func(r *driver.SettingRoute) { r.Limits.Max = nil }, ReasonRouteMismatch},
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
