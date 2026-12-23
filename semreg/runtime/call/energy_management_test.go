package call

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
)

const heatPumpResource semreg.ResourceID = "resource:heat-pump"

func heatPumpLimitSpec() publishSpec {
	return publishSpec{
		name: "heat-pump", validator: energymanagement.New(),
		operation: "energy.operation.set_consumption_limit", resource: heatPumpResource,
		resourceKind: "resource.heat_generator", asset: "asset:heat-pump",
		constraints: []semreg.TypedField{}, value: wattExp("2", 3),
	}
}

func heatPumpLimitArguments(active bool, power semreg.Value) []semreg.TypedField {
	return []semreg.TypedField{
		{ID: "energy.limit.consumption_active", Value: booleanValue(active)},
		{ID: "energy.limit.consumption_active_power", Value: power},
	}
}

func TestEnergyManagementConsumptionLimitReachesScopedOwner(t *testing.T) {
	activePower := wattExp("24735", -1)
	inactivePower := watt("3219")
	tests := []struct {
		name      string
		arguments []semreg.TypedField
		power     semreg.Value
	}{
		{"active with duration", append(heatPumpLimitArguments(true, activePower),
			semreg.TypedField{ID: "energy.limit.consumption_duration", Value: qtyExp("12", 1, "unit.second")}), activePower},
		{"inactive with explicit power", heatPumpLimitArguments(false, inactivePower), inactivePower},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t, heatPumpLimitSpec())
			t.Cleanup(rig.unregister)
			var scoped driver.ScopedOperations = rig.router.ScopeOf(rig.scope)
			const timeout = 20 * time.Second
			request := rig.plant.request(tc.arguments, timeout)
			wantArguments, err := json.Marshal(tc.arguments)
			if err != nil {
				t.Fatal(err)
			}
			result, err := scoped.Invoke(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			calls, sends := rig.exec.counts()
			if calls != 1 || sends != 1 || result.Status != StatusProtocolAck ||
				result.KernelOutcome != operation.OutcomeAcknowledgedUnverified ||
				result.Delivery != operation.DeliverySent || result.ReadbackRelation != "" {
				t.Fatalf("calls %d sends %d result %#v", calls, sends, result)
			}

			pack := semreg.PackRef{ID: "helianthus.pack.energy_management", Version: "1.0.0"}
			dispatch := rig.exec.last
			wantOperation := semreg.DefinitionRef{Pack: pack, ID: "energy.operation.set_consumption_limit", Version: "1.0.0"}
			gotArguments, err := json.Marshal(dispatch.Request.Arguments)
			if err != nil || dispatch.Request.Operation != wantOperation || !bytes.Equal(gotArguments, wantArguments) {
				t.Fatalf("owner request %#v", dispatch.Request)
			}
			service := rig.plant.snapshot.Services[0]
			wantService := semreg.DefinitionRef{Pack: pack, ID: "energy.service.subject", Version: "1.0.0"}
			if service.Definition != wantService || service.Resource == nil || *service.Resource != heatPumpResource ||
				dispatch.Route != rig.plant.settingRoute(nil).Route {
				t.Fatalf("owner route %#v service %#v", dispatch.Route, service)
			}
			wantEffect := operation.ExpectedEffect{
				Rule: semreg.DefinitionRef{Pack: pack, ID: "energy.effect.set_consumption_limit", Version: "1.0.0"},
				Fact: semreg.FactKey{
					PackID: pack.ID, PackVersion: pack.Version, FactID: "energy.limit.consumption_active_power",
					Dimensions: []semreg.Dimension{textDim("energy.dimension.subject", string(heatPumpResource))},
				},
				Operator: semreg.PredicateEqual, Expected: tc.power,
			}
			if !reflect.DeepEqual(dispatch.ExpectedEffect, wantEffect) {
				t.Fatalf("owner effect %#v, want %#v", dispatch.ExpectedEffect, wantEffect)
			}
			deadline := timePoint(rig.now.Add(timeout))
			intent := rig.owner.intent()
			if intent.Deadline != deadline || intent.Causal.ExpiresAt != deadline {
				t.Fatalf("intent deadline %#v and causal expiry %#v, want %#v", intent.Deadline, intent.Causal.ExpiresAt, deadline)
			}
		})
	}
}

func TestEnergyManagementConsumptionLimitRefusalsSendNothing(t *testing.T) {
	tests := []struct {
		name   string
		change func(*testing.T, *rig, *driver.OperationRequest)
		status driver.OperationStatus
		reason string
	}{
		{"missing capability", func(_ *testing.T, _ *rig, req *driver.OperationRequest) {
			req.CapabilityInstanceID = "cap:missing"
		}, StatusUnavailable, ReasonCapabilityMissing},
		{"capability and binding left the snapshot", func(_ *testing.T, _ *rig, req *driver.OperationRequest) {
			req.CapabilityInstanceID, req.BindingID = "cap:left", "binding:left"
		}, StatusFailed, ReasonNoRoute},
		{"wrong target", func(_ *testing.T, rig *rig, _ *driver.OperationRequest) {
			route := rig.plant.settingRoute(nil)
			route.For.Subject.ID = "resource:other-heat-pump"
			route.For.Key.Dimensions = []semreg.Dimension{textDim("energy.dimension.subject", "resource:other-heat-pump")}
			route.Owner.For = route.For
			rig.use([]driver.SettingRoute{route})
		}, StatusFailed, ReasonNoRoute},
		{"wrong scope", func(t *testing.T, rig *rig, _ *driver.OperationRequest) {
			rig.unregister()
			foreign := rig.scope
			foreign.Producer.ID = "resource:other-heat-pump"
			if _, err := rig.router.ScopeOf(foreign).RegisterExecutor(rig.plant.settingRoute(nil), rig.exec); err == nil {
				t.Fatal("foreign scope registered the setting owner")
			}
		}, StatusFailed, ReasonExecutorMissing},
		{"wrong power unit", func(_ *testing.T, _ *rig, req *driver.OperationRequest) {
			req.Arguments[1].Value = ampere("16")
		}, StatusFailed, "semantic.operation.reason.admission:invalid_value"},
		{"duplicate flag", func(_ *testing.T, _ *rig, req *driver.OperationRequest) {
			req.Arguments = append([]semreg.TypedField{req.Arguments[0]}, req.Arguments...)
		}, StatusFailed, ReasonDuplicateArgument},
		{"inactive without required power", func(_ *testing.T, _ *rig, req *driver.OperationRequest) {
			req.Arguments = []semreg.TypedField{{ID: "energy.limit.consumption_active", Value: booleanValue(false)}}
		}, StatusFailed, ReasonMissingPrimary},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t, heatPumpLimitSpec())
			t.Cleanup(rig.unregister)
			request := rig.plant.request(heatPumpLimitArguments(true, watt("3219")), 20*time.Second)
			tc.change(t, rig, &request)
			var scoped driver.ScopedOperations = rig.router.ScopeOf(rig.scope)
			result, err := scoped.Invoke(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			assertIdle(t, rig.exec)
			assertRefusal(t, result, tc.status, operation.OutcomeRejected, operation.DeliveryNotSent, tc.reason)
		})
	}
}

func TestEnergyManagementConsumptionLimitReadback(t *testing.T) {
	power := wattExp("3", 3)
	tests := []struct {
		name     string
		readback semreg.Value
		status   driver.OperationStatus
		outcome  operation.Outcome
		relation operation.ReadbackRelation
	}{
		{"confirms power", power, StatusReadbackConfirmed, operation.OutcomeApplied, operation.ReadbackConfirms},
		{"contradicts power", wattExp("4", 3), StatusFailed, operation.OutcomeConflict, operation.ReadbackContradicts},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t, heatPumpLimitSpec())
			t.Cleanup(rig.unregister)
			request := rig.plant.request(heatPumpLimitArguments(true, power), 20*time.Second)
			later := rig.plant.laterFactReplacing(rig.plant.argumentFact, tc.readback, rig.now.Add(3*time.Second),
				"candidate:power-readback", "2", []semreg.CandidateID{"candidate:primary"})
			rig.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(dispatch, later, "candidate:power-readback", "2", rig.now.Add(4*time.Second), tc.outcome), nil
			}
			var scoped driver.ScopedOperations = rig.router.ScopeOf(rig.scope)
			result, err := scoped.Invoke(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != tc.status || result.KernelOutcome != tc.outcome ||
				result.Delivery != operation.DeliverySent || result.ReadbackRelation != tc.relation {
				t.Fatalf("result %#v, want status %s outcome %s and relation %s", result, tc.status, tc.outcome, tc.relation)
			}
		})
	}
}
