package call

import (
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestManagedPVSettingAppliesTheOwnersWattBounds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		watts    string
		unit     semreg.DefinitionID
		admitted bool
		fenced   bool
		refusal  string
	}{
		{name: "different native value", watts: "4", unit: "unit.watt", admitted: true},
		{name: "above documented bound", watts: "6", unit: "unit.watt", refusal: ReasonOutsideLimit},
		{name: "wrong unit", watts: "4", unit: "unit.ampere", refusal: string(semreg.InvalidValue)},
		{name: "fenced owner", watts: "4", unit: "unit.watt", fenced: true, refusal: ReasonNoContact},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := pvSpec(wattExp("3", 3))
			spec.constraints = []semreg.TypedField{}
			spec.skipRegister = true
			rig := newRig(t, spec)
			max := wattExp("5", 3)
			route := rig.plant.settingRoute(&driver.ValueLimits{
				Max: max.Quantity, Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{pubEvidence("documented-inverter-maximum")},
			})
			unregister, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unregister)
			snapshot := rig.plant.snapshot
			if tc.fenced {
				snapshot.Bindings = append([]semreg.NativeBinding(nil), snapshot.Bindings...)
				snapshot.Bindings[0].State = semreg.BindingFenced
			}
			rig.use([]driver.SettingRoute{route}, snapshot)
			fields := []semreg.TypedField{{ID: "pv.limit.active_power", Value: qtyExp(tc.watts, 3, string(tc.unit))}}
			result := rig.invoke(nil, rig.plant.request(fields, 20*time.Second))
			if tc.admitted {
				calls, sends := rig.exec.counts()
				if calls != 1 || sends != 1 || result.Delivery != operation.DeliverySent || rig.exec.last.Request.Arguments[0].Value.Quantity.Number.Coefficient != tc.watts {
					t.Fatalf("native owner received %d calls/%d sends, result %+v", calls, sends, result)
				}
				return
			}
			assertIdle(t, rig.exec)
			outcome := operation.OutcomeRejected
			if tc.fenced {
				outcome = operation.OutcomeFailedNoContact
			}
			assertRefusal(t, result, StatusFailed, outcome, operation.DeliveryNotSent, tc.refusal)
		})
	}
}
