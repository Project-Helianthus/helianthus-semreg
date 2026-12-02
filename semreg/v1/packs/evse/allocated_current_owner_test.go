package evse

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestConnectorAllocationAcceptsAnOwnerValidatedSetting(t *testing.T) {
	v := New().(validator)
	op := operations[limitReleaseOperation]
	capability := testCapability(op.capability)
	capability.Constraints = []semreg.TypedField{}
	if err := v.ValidateCapability(capability); err != nil {
		t.Fatalf("qualified connector setter: %v", err)
	}
	for _, amps := range []semreg.Decimal{{Coefficient: "0"}, {Coefficient: "8"}, {Coefficient: "24"}} {
		field := semreg.TypedField{ID: op.argument, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: amps, Unit: "unit.ampere"}}}
		if err := v.MatchConstraints(capability, []semreg.TypedField{field}); err != nil {
			t.Fatalf("valid semantic allocation %+v did not reach its owner: %v", amps, err)
		}
		field.Value.Quantity.Unit = "unit.watt"
		require(t, v.MatchConstraints(capability, []semreg.TypedField{field}), semreg.InvalidValue)
	}
	phase := testCapability("evse.capability.set_allocated_current_phase")
	phase.Constraints = []semreg.TypedField{}
	require(t, v.ValidateCapability(phase), semreg.InvalidValue)
}
