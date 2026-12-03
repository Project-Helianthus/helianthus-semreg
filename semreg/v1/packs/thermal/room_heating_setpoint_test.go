package thermal

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestRoomHeatingSetpointRequiresAnIntegralObservedKey(t *testing.T) {
	owner := validator{}
	const settingValue = "thermal.room.setpoint_heating_value"
	const selector = "thermal.room.key_heating_setpoint"
	temperature := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: "29315", Exponent10: -2}, Unit: "unit.kelvin",
	}}
	room := "resource:room-1"
	key := semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: settingValue}
	for _, test := range []struct {
		name        string
		coefficient string
		exponent    int32
		unit        semreg.DefinitionID
		want        bool
	}{
		{name: "present ID", coefficient: "2", unit: "unit.one", want: true},
		{name: "canonical scaled integer", coefficient: "1", exponent: 1, unit: "unit.one", want: true},
		{name: "fractional", coefficient: "2", exponent: -1, unit: "unit.one"},
		{name: "negative", coefficient: "-2", unit: "unit.one"},
		{name: "wrong unit", coefficient: "2", unit: "unit.kelvin"},
	} {
		t.Run(test.name, func(t *testing.T) {
			id := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
				Number: semreg.Decimal{Coefficient: test.coefficient, Exponent10: test.exponent}, Unit: test.unit,
			}}
			key.Dimensions = []semreg.Dimension{
				{ID: "thermal.dimension.heating_setpoint", Value: id},
				{ID: "thermal.dimension.room", Value: semreg.Value{Kind: semreg.ValueText, Text: &room}},
			}
			factErr := owner.ValidateFact(key, &temperature)
			argErr := owner.ValidateField(definition(selector), semreg.TypedField{ID: selector, Value: id})
			if (factErr == nil) != test.want || (argErr == nil) != test.want {
				t.Fatalf("unexpected qualification: fact %v, argument %v", factErr, argErr)
			}
		})
	}
	key.Dimensions = key.Dimensions[1:]
	if err := owner.ValidateFact(key, &temperature); err == nil {
		t.Fatal("addressed heating setpoint accepted without an ID")
	}
}
