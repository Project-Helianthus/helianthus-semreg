package call

import (
	"math/big"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// isMaximumPowerLimitOperation names the settings whose value is an upper bound
// on power, so a lower value on the step still honours the caller's limit.
func isMaximumPowerLimitOperation(ref semreg.DefinitionRef) bool {
	switch ref.ID {
	case "pv.operation.set_active_power_limit":
		return ref.Pack.ID == "helianthus.pack.pv"
	case "storage.operation.set_charge_limit", "storage.operation.set_discharge_limit":
		return ref.Pack.ID == "helianthus.pack.storage"
	}
	return false
}

// powerLimitOnStep returns the request and selection with a maximum power limit
// taken down to the greatest value on the route's step that does not exceed the
// caller's value. The step counts from the route's minimum, or from zero without
// one. A value the pack or the route's bounds refuse is returned unchanged, so
// the later checks refuse the caller's own value. The caller's arguments are
// never modified.
func (r *Router) powerLimitOnStep(request driver.OperationRequest, sel Selection, limits *driver.ValueLimits) (driver.OperationRequest, Selection, *routeRefusal) {
	if limits == nil || limits.Step == nil || sel.Release || !isMaximumPowerLimitOperation(sel.Operation.Ref) ||
		!r.packAccepts(sel) || outsideLimit(sel, limits) != nil {
		return request, sel, nil
	}
	asked, step := sel.Value.Quantity, limits.Step
	if step.Validate() != nil || step.Unit != asked.Unit || decimalRat(step.Number).Sign() <= 0 {
		return request, sel, failed(ReasonRouteMismatch)
	}
	start := new(big.Rat)
	if limits.Min != nil {
		if limits.Min.Validate() != nil || limits.Min.Unit != asked.Unit {
			return request, sel, failed(ReasonRouteMismatch)
		}
		start = decimalRat(limits.Min.Number)
	}
	size := decimalRat(step.Number)
	count := new(big.Rat).Sub(decimalRat(asked.Number), start)
	count.Quo(count, size)
	if count.IsInt() {
		return request, sel, nil
	}
	// Div rounds down here because the denominator of a Rat is positive.
	whole := new(big.Int).Div(count.Num(), count.Denom())
	held := new(big.Rat).SetInt(whole)
	number, exact := exactDecimal(held.Add(held.Mul(held, size), start))
	if !exact {
		return request, sel, failed(ReasonRouteMismatch)
	}
	value := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: number, Unit: asked.Unit}}
	request.Arguments = copyFields(request.Arguments)
	for i := range request.Arguments {
		if request.Arguments[i].ID == sel.Operation.Argument.ID {
			request.Arguments[i].Value = value
		}
	}
	sel.Value = value
	return request, sel, nil
}

// packAccepts reports whether the operation's pack accepts the selected value.
func (r *Router) packAccepts(sel Selection) bool {
	argument := sel.Operation.Argument
	for _, validator := range r.validators {
		if validator.Pack() == argument.Pack {
			return validator.ValidateField(argument, semreg.TypedField{ID: argument.ID, Value: sel.Value}) == nil
		}
	}
	return false
}

// exactDecimal returns the canonical Decimal equal to value. It reports false
// when no Decimal holds the value exactly.
func exactDecimal(value *big.Rat) (semreg.Decimal, bool) {
	const finest, coarsest = -18, 18
	scaled := new(big.Rat).Mul(value, new(big.Rat).SetInt(pow10(-finest)))
	if !scaled.IsInt() {
		return semreg.Decimal{}, false
	}
	coefficient := new(big.Int).Set(scaled.Num())
	if coefficient.Sign() == 0 {
		return semreg.Decimal{Coefficient: "0"}, true
	}
	exponent, ten := int32(finest), big.NewInt(10)
	for exponent < coarsest {
		quotient, remainder := new(big.Int).QuoRem(coefficient, ten, new(big.Int))
		if remainder.Sign() != 0 {
			break
		}
		coefficient, exponent = quotient, exponent+1
	}
	number := semreg.Decimal{Coefficient: coefficient.String(), Exponent10: exponent}
	return number, number.Validate() == nil
}
