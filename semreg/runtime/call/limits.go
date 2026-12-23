package call

import (
	"math/big"
	"strconv"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func directRoomLimits(sel Selection, route driver.SettingRoute) *routeRefusal {
	const kelvin = "unit.kelvin"
	limits := route.Limits
	if limits == nil || route.Validate() != nil || limits.Min == nil || limits.Max == nil ||
		limits.Min.Unit != kelvin || limits.Max.Unit != kelvin ||
		compareDecimal(limits.Min.Number, limits.Max.Number) > 0 {
		return failed(ReasonRouteMismatch)
	}
	if refusal := outsideLimit(sel, limits); refusal != nil || limits.Step == nil {
		return refusal
	}
	if limits.Step.Unit != kelvin || compareDecimal(limits.Step.Number, semreg.Decimal{Coefficient: "0"}) <= 0 {
		return failed(ReasonRouteMismatch)
	}
	// A room temperature off the step leaves unchanged: the room rounds it.
	return nil
}

// offStep refuses a zone temperature that is not on the step of a complete
// range. The driver publishes the aligned minimum. Exact decimal arithmetic
// tests the grid without rounding the requested temperature.
func offStep(sel Selection, limits *driver.ValueLimits) *routeRefusal {
	value := decimalRat(sel.Value.Quantity.Number)
	offset := value.Sub(value, decimalRat(limits.Min.Number))
	if !offset.Quo(offset, decimalRat(limits.Step.Number)).IsInt() {
		return failed(limitReason("step", *limits.Step, limits.Origin))
	}
	return nil
}

func decimalRat(number semreg.Decimal) *big.Rat {
	value, _ := new(big.Rat).SetString(number.Coefficient + "e" + strconv.FormatInt(int64(number.Exponent10), 10))
	return value
}

func outsideLimit(sel Selection, limits *driver.ValueLimits) *routeRefusal {
	if sel.Release || limits == nil || sel.Value.Kind != semreg.ValueQuantity || sel.Value.Quantity == nil {
		return nil
	}
	value := sel.Value.Quantity
	if limits.Min != nil && limits.Min.Unit == value.Unit && compareDecimal(value.Number, limits.Min.Number) < 0 {
		return failed(limitReason("min", *limits.Min, limits.Origin))
	}
	if limits.Max != nil && limits.Max.Unit == value.Unit && compareDecimal(value.Number, limits.Max.Number) > 0 {
		return failed(limitReason("max", *limits.Max, limits.Origin))
	}
	return nil
}

func limitReason(bound string, quantity semreg.Quantity, origin driver.LimitOrigin) string {
	return ReasonOutsideLimit + " " + bound + "=" + quantity.Number.Coefficient + "e" + strconv.FormatInt(int64(quantity.Number.Exponent10), 10) + " " + string(quantity.Unit) + " origin=" + string(origin)
}

func compareDecimal(left, right semreg.Decimal) int {
	lv, lok := new(big.Int).SetString(left.Coefficient, 10)
	rv, rok := new(big.Int).SetString(right.Coefficient, 10)
	if !lok || !rok {
		return 0
	}
	switch {
	case left.Exponent10 > right.Exponent10:
		lv.Mul(lv, pow10(left.Exponent10-right.Exponent10))
	case right.Exponent10 > left.Exponent10:
		rv.Mul(rv, pow10(right.Exponent10-left.Exponent10))
	}
	return lv.Cmp(rv)
}

func pow10(exp int32) *big.Int {
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)
}
