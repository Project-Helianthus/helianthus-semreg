package call

import (
	"context"
	"slices"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func TestDHWOverrunCommandsUseIndependentCircuitRoutes(t *testing.T) {
	for _, tc := range []struct {
		action, request, wantReadback string
		want                          operation.Outcome
	}{
		{"start", "active", "running", operation.OutcomeAcknowledgedUnverified},
		{"start", dhwOverrunState + ".active", "running", operation.OutcomeAcknowledgedUnverified},
		{"stop", "inactive", "inactive", operation.OutcomeAcknowledgedUnverified},
		{"start", "running", "", operation.OutcomeRejected},
		{"stop", "finished", "", operation.OutcomeRejected},
	} {
		t.Run(tc.action+"/"+tc.request, func(t *testing.T) {
			const resource = "resource:dhw-1"
			rig := dhwOverrunRig(t, tc.action, resource)
			route := rig.plant.settingRoute(nil)
			rig.use([]driver.SettingRoute{route})
			req := rig.plant.request([]semreg.TypedField{{ID: dhwOverrunState, Value: dhwOverrunValue(tc.request)}}, 20*time.Second)
			result := rig.invoke(nil, req)
			calls, sends := rig.exec.counts()
			if result.KernelOutcome != tc.want {
				t.Fatalf("outcome %s, calls %d, sends %d: %+v", result.KernelOutcome, calls, sends, result)
			}
			if tc.wantReadback == "" {
				assertIdle(t, rig.exec)
				return
			}
			effect := rig.exec.last.ExpectedEffect
			if calls != 1 || sends != 1 || effect.Expected.Symbol == nil ||
				effect.Expected.Symbol.Token != tc.wantReadback ||
				effect.Fact.FactID != dhwOverrunState || !dimensionText(effect.Fact, "thermal.dimension.dhw", resource) {
				t.Fatalf("wrong DHW effect: %+v, calls %d, sends %d", effect, calls, sends)
			}
		})
	}
}

const dhwOverrunState = "thermal.dhw.one_time_overrun"

func dhwOverrunValue(token string) semreg.Value {
	return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: dhwOverrunState, Token: token, Known: true}}
}

func dhwOverrunRig(t *testing.T, action string, resource semreg.ResourceID) *rig {
	t.Helper()
	token := "active"
	if action == "stop" {
		token = "inactive"
	}
	return newRig(t, publishSpec{
		name: "dhw", asset: "asset:dhw", resource: resource, resourceKind: "resource.domestic_hot_water",
		validator: thermal.New(), operation: semreg.DefinitionID("thermal.dhw.operation_" + action + "_one_time_overrun"),
		value: dhwOverrunValue("active"), constraints: []semreg.TypedField{{ID: dhwOverrunState, Value: dhwOverrunValue(token)}},
	})
}

func TestDHWOverrunStopRequiresFreshInactiveStateFromExactOwner(t *testing.T) {
	for _, tc := range []struct {
		name, state     string
		receiptOffset   time.Duration
		sibling         bool
		wrongGeneration bool
		want            operation.Outcome
	}{
		{"fresh inactive state", "inactive", 3 * time.Second, false, false, operation.OutcomeApplied},
		{"qualified inactive state", dhwOverrunState + ".inactive", 3 * time.Second, false, false, operation.OutcomeApplied},
		{"natural completion", "finished", 3 * time.Second, false, false, operation.OutcomeAcknowledgedUnverified},
		{"retained receipt", "inactive", 0, false, false, operation.OutcomeAcknowledgedUnverified},
		{"other circuit", "inactive", 3 * time.Second, true, false, operation.OutcomeAcknowledgedUnverified},
		{"other generation", "inactive", 3 * time.Second, false, true, operation.OutcomeAcknowledgedUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := dhwOverrunRig(t, "stop", "resource:dhw-1")
			observer := start
			if tc.sibling {
				observer = dhwOverrunRig(t, "stop", "resource:dhw-2")
			}
			plant := start.plant
			before := plant.snapshot
			args := []semreg.TypedField{{ID: dhwOverrunState, Value: dhwOverrunValue("inactive")}}
			request := plant.request(args, 20*time.Second)
			route := plant.settingRoute(nil)
			readKey := observer.plant.settingRoute(nil).For.Key
			later := observer.plant.laterFactReplacing(readKey, dhwOverrunValue(tc.state), start.now.Add(tc.receiptOffset),
				"candidate:effect", "2", []semreg.CandidateID{"candidate:primary"})
			start.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
				completion := readbackCompletion(dispatch, later, "candidate:effect", "2", start.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified)
				if tc.wrongGeneration {
					completion.Readback.DriverGeneration = "2"
				}
				return completion, nil
			}
			start.use([]driver.SettingRoute{route}, before)
			result := start.invoke(nil, request)
			if result.KernelOutcome != tc.want {
				t.Fatalf("outcome %s, want %s: %+v", result.KernelOutcome, tc.want, result)
			}
		})
	}
}

func TestDHWOverrunRejectsACapabilityAttachedToTheSystemService(t *testing.T) {
	rig := dhwOverrunRig(t, "start", "resource:dhw-1")
	route := rig.plant.settingRoute(nil)
	cut := rig.plant.snapshot
	cut.Services = slices.Clone(cut.Services)
	cut.Services[0].Definition.ID = "thermal.service.system"
	rig.use([]driver.SettingRoute{route}, cut)
	args := []semreg.TypedField{{ID: dhwOverrunState, Value: dhwOverrunValue("active")}}
	result := rig.invoke(nil, rig.plant.request(args, 20*time.Second))
	if result.KernelOutcome != operation.OutcomeRejected || result.Reason != ReasonRouteMismatch {
		t.Fatalf("wrong service reached circuit admission: %+v", result)
	}
	assertIdle(t, rig.exec)
}
