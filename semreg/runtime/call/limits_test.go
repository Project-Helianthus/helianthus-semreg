package call

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestSettingBoundsCompareValuesAcrossDecimalExponents(t *testing.T) {
	watts := func(coefficient string, exponent int32) *semreg.Quantity {
		return &semreg.Quantity{Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: "unit.watt"}
	}
	for _, tc := range []struct {
		name     string
		request  *semreg.Quantity
		min, max *semreg.Quantity
		refused  bool
	}{
		{name: "4500 W below 6000 W", request: watts("45", 2), max: watts("6", 3)},
		{name: "7000 W above 6000 W", request: watts("7", 3), max: watts("6", 3), refused: true},
		{name: "6500 W above 6000 W", request: watts("65", 2), max: watts("6", 3), refused: true},
		{name: "10000 W above 6500 W", request: watts("1", 4), max: watts("65", 2), refused: true},
		{name: "4500 W below 6000 W minimum", request: watts("45", 2), min: watts("6", 3), refused: true},
		{name: "negative within signed range", request: watts("-45", 2), min: watts("-6", 3)},
		{name: "negative below signed minimum", request: watts("-7", 3), min: watts("-65", 2), refused: true},
		{name: "zero equals lower bound", request: watts("0", 0), min: watts("0", 0)},
		{name: "fractional watts above 1 W", request: watts("12", -1), max: watts("1", 0), refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selection := Selection{Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: tc.request}}
			limits := &driver.ValueLimits{Min: tc.min, Max: tc.max, Origin: driver.LimitDeviceQuery}
			if got := outsideLimit(selection, limits); (got != nil) != tc.refused {
				t.Fatalf("refusal = %+v, want refused %t", got, tc.refused)
			}
		})
	}
}
