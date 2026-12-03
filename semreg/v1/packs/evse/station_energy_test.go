package evse

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestStationLifetimeEnergyKeepsMeterAndConnectorScopesSeparate(t *testing.T) {
	station := "resource:charging-station"
	meter := "resource:external-meter"
	v := New()
	check := func(fact, dimension semreg.DefinitionID, subject, coefficient string) error {
		key := semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: fact,
			Dimensions: []semreg.Dimension{{ID: dimension, Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}}}}
		value := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
			Number: semreg.Decimal{Coefficient: coefficient}, Unit: "unit.joule",
		}}
		return v.ValidateFact(key, &value)
	}
	for _, row := range []struct {
		fact        semreg.DefinitionID
		coefficient string
	}{
		{"evse.energy.station_lifetime_charged", "9"},
		{"evse.energy.station_lifetime_discharged", "0"},
	} {
		if err := check(row.fact, "evse.dimension.asset", station, row.coefficient); err != nil {
			t.Fatal(err)
		}
		require(t, check(row.fact, "evse.dimension.meter", meter, row.coefficient), semreg.InvalidValue)
		require(t, check(row.fact, "evse.dimension.connector", "resource:charging-connector", row.coefficient), semreg.InvalidValue)
	}
	if err := check("evse.energy.lifetime", "evse.dimension.meter", meter, "12"); err != nil {
		t.Fatal(err)
	}
	require(t, check("evse.energy.lifetime", "evse.dimension.asset", station, "12"), semreg.InvalidValue)
}
