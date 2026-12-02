package call

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
)

type storageSettingField struct {
	ID     semreg.DefinitionID
	Unit   semreg.DefinitionID
	Number semreg.Decimal
}

func (f storageSettingField) quantity() semreg.Quantity {
	return semreg.Quantity{Number: f.Number, Unit: f.Unit}
}

func (f storageSettingField) argument() semreg.TypedField {
	quantity := f.quantity()
	return semreg.TypedField{ID: f.ID, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &quantity}}
}

func TestStorageSettingOwnerVectors(t *testing.T) {
	raw, err := os.ReadFile("../../../fixtures/v1/storage-bms-pack-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []struct {
			Case         string
			Operation    semreg.DefinitionID
			Constraints  []storageSettingField
			Argument     storageSettingField
			RouteMaximum storageSettingField `json:"route_maximum"`
			Expected     string
		} `json:"setting_owner_vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Vectors) != 6 {
		t.Fatalf("got %d setting-owner vectors", len(fixture.Vectors))
	}
	for _, vector := range fixture.Vectors {
		t.Run(string(vector.Operation)+"/"+vector.Case, func(t *testing.T) {
			argument := vector.Argument.argument()
			constraints := make([]semreg.TypedField, 0, len(vector.Constraints))
			for _, constraint := range vector.Constraints {
				constraints = append(constraints, constraint.argument())
			}
			rig := newRig(t, publishSpec{
				name: vector.Case, validator: storage.New(), operation: vector.Operation,
				resource: "resource:interface:01", asset: "asset:storage", value: argument.Value, constraints: constraints, skipRegister: true,
			})
			if vector.RouteMaximum.ID != argument.ID {
				t.Fatalf("route limit %s does not constrain argument %s", vector.RouteMaximum.ID, argument.ID)
			}
			maximum := vector.RouteMaximum.quantity()
			route := rig.plant.settingRoute(&driver.ValueLimits{Max: &maximum, Origin: driver.LimitDeviceQuery})
			unregister, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unregister)
			rig.use([]driver.SettingRoute{route}, rig.plant.snapshot)
			arguments := []semreg.TypedField{argument}
			result := rig.invoke(nil, rig.plant.request(arguments, 20*time.Second))
			switch vector.Expected {
			case "admitted_for_dispatch":
				calls, sends := rig.exec.counts()
				if calls != 1 || sends != 1 || result.Status != StatusProtocolAck ||
					rig.exec.last.Route != route.Route || !reflect.DeepEqual(rig.exec.last.Request.Arguments, arguments) {
					t.Fatalf("calls %d, sends %d, result %+v, dispatch %+v", calls, sends, result, rig.exec.last)
				}
			case "rejected":
				assertIdle(t, rig.exec)
				if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
					t.Fatalf("expected refusal before dispatch, got %+v", result)
				}
			default:
				t.Fatalf("unknown expectation %q", vector.Expected)
			}
		})
	}
}
