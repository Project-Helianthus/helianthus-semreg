package call

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func TestDirectRoomSetpointUsesQualifiedOwnerLimits(t *testing.T) {
	quantity := func(coefficient string, exponent int32) *semreg.Quantity {
		return &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: "unit.kelvin"}
	}
	for _, tc := range []struct {
		name, requested string
		want            operation.Outcome
	}{
		{"changed and confirmed", "29465", operation.OutcomeApplied},
		{"lower bound", "28815", operation.OutcomeAcknowledgedUnverified},
		{"upper bound", "29815", operation.OutcomeAcknowledgedUnverified},
		{"below minimum", "28765", operation.OutcomeRejected},
		{"above maximum", "29865", operation.OutcomeRejected},
		{"off step", "2944", operation.OutcomeAcknowledgedUnverified},
		{"missing owner", "29465", operation.OutcomeRejected},
		{"stale owner", "29465", operation.OutcomeRejected},
		{"unqualified owner", "29465", operation.OutcomeRejected},
		{"ambiguous owner", "29465", operation.OutcomeRejected},
		{"missing limits", "29465", operation.OutcomeRejected},
		{"missing lower bound", "29465", operation.OutcomeRejected},
		{"missing upper bound", "29465", operation.OutcomeRejected},
		{"wrong bound unit", "29465", operation.OutcomeRejected},
		{"inverted bounds", "29465", operation.OutcomeRejected},
		{"missing limit evidence", "29465", operation.OutcomeRejected},
		{"invalid limit origin", "29465", operation.OutcomeRejected},
		{"wrong step unit", "29465", operation.OutcomeRejected},
		{"invalid step", "29465", operation.OutcomeRejected},
		{"no applicable step", "2944", operation.OutcomeAcknowledgedUnverified},
		{"wrong subject", "29465", operation.OutcomeRejected},
		{"wrong pack", "29465", operation.OutcomeRejected},
		{"wrong pack version", "29465", operation.OutcomeRejected},
		{"wrong fact", "29465", operation.OutcomeRejected},
		{"wrong room dimension", "29465", operation.OutcomeRejected},
		{"wrong room value", "29465", operation.OutcomeRejected},
		{"extra dimension", "29465", operation.OutcomeRejected},
		{"owner loses qualification before dispatch", "29465", operation.OutcomeRejected},
		{"limits disappear before dispatch", "29465", operation.OutcomeRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const field = "thermal.room.setpoint_temperature_setpoint"
			observed := semreg.Value{Kind: semreg.ValueQuantity, Quantity: quantity("29315", -2)}
			rig := newRig(t, publishSpec{
				name: "room", asset: "asset:room", resource: "resource:room-1", resourceKind: "resource.room",
				validator: thermal.New(), operation: "thermal.room.operation_set_temperature", value: observed,
				constraints: []semreg.TypedField{{ID: field, Value: observed}}, skipRegister: true,
			})
			limits := &driver.ValueLimits{
				Min: quantity("28815", -2), Max: quantity("29815", -2), Step: quantity("5", -1),
				Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{pubEvidence("room-setting-limits")},
			}
			route := rig.plant.settingRoute(limits)
			switch tc.name {
			case "missing limits":
				route.Limits = nil
			case "missing lower bound":
				limits.Min = nil
			case "missing upper bound":
				limits.Max = nil
			case "wrong bound unit":
				limits.Min.Unit = "unit.one"
			case "inverted bounds":
				limits.Min, limits.Max = limits.Max, limits.Min
			case "missing limit evidence":
				limits.Evidence = nil
			case "invalid limit origin":
				limits.Origin = "unknown"
			case "wrong step unit":
				limits.Step.Unit = "unit.one"
			case "invalid step":
				limits.Step = quantity("-5", -1)
			case "no applicable step":
				limits.Step = nil
			case "wrong subject":
				route.For.Subject.ID = "resource:room-2"
			case "wrong pack":
				route.For.Key.PackID = "helianthus.pack.storage"
			case "wrong pack version":
				route.For.Key.PackVersion = "1.1.0"
			case "wrong fact":
				route.For.Key.FactID = "thermal.room.setpoint_heating_value"
			case "wrong room dimension":
				route.For.Key.Dimensions = []semreg.Dimension{textDim("thermal.dimension.zone", "resource:room-1")}
			case "wrong room value":
				route.For.Key.Dimensions = []semreg.Dimension{textDim("thermal.dimension.room", "resource:room-2")}
			case "extra dimension":
				route.For.Key.Dimensions = append([]semreg.Dimension{textDim("thermal.dimension.extra", "extra")}, route.For.Key.Dimensions...)
			}
			route.Owner.For = route.For
			if _, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec); err != nil {
				t.Fatal(err)
			}
			routes := []driver.SettingRoute{route}
			snapshot := rig.plant.snapshot
			switch tc.name {
			case "missing owner":
				routes = nil
			case "stale owner":
				routes[0].Route.SourceEpochID = "epoch:stale"
			case "unqualified owner":
				snapshot.Capabilities[0].Qualification = semreg.QualificationCandidate
			case "ambiguous owner":
				other := route
				other.Owner.PathKey = "other-configuration"
				routes = append(routes, other)
			}
			rig.use(routes, snapshot)
			if tc.name == "limits disappear before dispatch" {
				later := route
				later.Limits = nil
				rig.capture.reset([]driver.SemanticCut{
					rig.plant.cut(routes, snapshot),
					rig.plant.cut([]driver.SettingRoute{later}, snapshot),
				})
			}
			if tc.name == "owner loses qualification before dispatch" {
				later := snapshot
				later.Services = append([]semreg.ServiceInstance{}, snapshot.Services...)
				later.Services[0].Qualification = semreg.QualificationCandidate
				rig.use(routes, snapshot, later)
			}
			exponent := int32(-2)
			if tc.requested == "2944" {
				exponent = -1
			}
			requested := semreg.Value{Kind: semreg.ValueQuantity, Quantity: quantity(tc.requested, exponent)}
			request := rig.plant.request([]semreg.TypedField{{ID: field, Value: requested}}, 20*time.Second)
			if tc.want == operation.OutcomeApplied {
				later := rig.plant.laterFactReplacing(rig.plant.argumentFact, requested, rig.now.Add(3*time.Second),
					"candidate:room-readback", "2", []semreg.CandidateID{"candidate:primary"})
				rig.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
					return readbackCompletion(dispatch, later, "candidate:room-readback", "2", rig.now.Add(4*time.Second), operation.OutcomeApplied), nil
				}
			}
			result := rig.invoke(nil, request)
			switch tc.name {
			case "below minimum", "above maximum":
				bound := map[string]string{"below minimum": "min", "above maximum": "max"}[tc.name]
				if !strings.HasPrefix(result.Reason, ReasonOutsideLimit+" "+bound+"=") {
					t.Fatalf("expected %s refusal, got %s", bound, result.Reason)
				}
			}
			calls, sends := rig.exec.counts()
			wantCalls := 0
			if tc.want != operation.OutcomeRejected {
				wantCalls = 1
			}
			if result.KernelOutcome != tc.want || calls != wantCalls || sends != wantCalls {
				t.Fatalf("outcome %s, calls %d, sends %d: %+v", result.KernelOutcome, calls, sends, result)
			}
			// What leaves is the caller's own value, on the step or not.
			if wantCalls == 1 && (!reflect.DeepEqual(rig.exec.last.Request.Arguments, request.Arguments) ||
				!reflect.DeepEqual(rig.exec.last.ExpectedEffect.Expected, requested)) {
				t.Fatalf("dispatch differs from the requested temperature: %+v", rig.exec.last)
			}
		})
	}
}
