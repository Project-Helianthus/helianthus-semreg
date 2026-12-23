package thermal

import (
	"math/big"
	"reflect"
	"sort"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	operation "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

// New returns the immutable thermal/HVAC v1 validator.
func New() semreg.PackValidator { return validator{} }

// NewPackValidator is an explicit constructor name for registry composition.
func NewPackValidator() semreg.PackValidator { return New() }

type validator struct{}

var _ operation.OperationPackValidator = validator{}
var _ semreg.PackMetadataProvider = validator{}
var _ semreg.GraphFactValidator = validator{}

func (validator) Pack() semreg.PackRef                { return pack }
func (validator) Definitions() semreg.DefinitionIndex { return index() }
func (validator) Metadata() semreg.PackMetadata       { return Metadata() }

func (validator) ValidateFact(key semreg.FactKey, value *semreg.Value) error {
	return validateFact(key, value, func(values []semreg.Dimension, spec fieldSpec) error {
		return validateDimensions(values, spec)
	})
}

// ValidateGraphFact validates a fact under graph enforcement. The key carries
// the resource dimension and the declared qualifiers. A resolved subject
// names a kind or anchor classes.
func (validator) ValidateGraphFact(key semreg.FactKey, value *semreg.Value, subject semreg.GraphFactSubject) error {
	return validateFact(key, value, func(values []semreg.Dimension, spec fieldSpec) error {
		return graphDimensionsOK(values, spec, subject)
	})
}
func validateFact(key semreg.FactKey, value *semreg.Value, dimensionsCheck func([]semreg.Dimension, fieldSpec) error) error {
	if err := key.Validate(); err != nil {
		return err
	}
	if value == nil {
		return failure(semreg.MissingMember, "fact value")
	}
	if err := value.Validate(); err != nil {
		return err
	}
	if key.PackID != pack.ID || key.PackVersion != pack.Version {
		return failure(semreg.DefinitionOwnerMissing, "thermal pack")
	}
	spec, ok := findField(key.FactID)
	if !ok {
		return failure(semreg.DefinitionOwnerMissing, "thermal fact")
	}
	if err := dimensionsCheck(key.Dimensions, spec); err != nil {
		return err
	}
	return validateValue(spec, *value)
}
func (validator) ValidateService(service semreg.ServiceInstance) error {
	if err := service.Validate(); err != nil {
		return err
	}
	if service.Definition.Pack != pack || service.Definition.Version != packVersion {
		return failure(semreg.DefinitionOwnerMissing, "thermal service pack")
	}
	if _, ok := services[service.Definition.ID]; !ok {
		return failure(semreg.DefinitionOwnerMissing, "thermal service")
	}
	return nil
}
func (v validator) ValidateCapability(capability semreg.CapabilityInstance) error {
	if err := capability.Validate(); err != nil {
		return err
	}
	if capability.Definition.Pack != pack || capability.Definition.Version != packVersion {
		return failure(semreg.DefinitionOwnerMissing, "thermal capability pack")
	}
	spec, ok := capabilities[capability.Definition.ID]
	if !ok {
		return failure(semreg.DefinitionOwnerMissing, "thermal capability")
	}
	if capability.Qualification != semreg.QualificationQualified {
		return failure(semreg.CapabilityNotQualified, "qualified current binding")
	}
	if capability.Availability != semreg.AvailabilityAvailable {
		return failure(semreg.CapabilityUnavailable, "current binding")
	}
	if err := v.validateConstraints(capability.Constraints, spec.constraints); err != nil {
		return err
	}
	for _, control := range dhwOverrunControls {
		if capability.Definition.ID == control.capability && dhwOverrunToken(capability.Constraints[0].Value.Symbol) != control.command {
			return failure(semreg.InvalidValue, "DHW overrun capability command")
		}
	}
	return nil
}
func (validator) ValidateField(ref semreg.DefinitionRef, field semreg.TypedField) error {
	if err := ref.Validate(); err != nil {
		return err
	}
	if err := field.Validate(); err != nil {
		return err
	}
	if ref.Pack != pack || ref.Version != packVersion || ref.ID != field.ID {
		return failure(semreg.DefinitionOwnerMissing, "thermal field")
	}
	spec, ok := findField(ref.ID)
	if !ok {
		return failure(semreg.DefinitionOwnerMissing, "thermal field")
	}
	return validateValue(spec, field.Value)
}
func (v validator) MatchConstraints(capability semreg.CapabilityInstance, fields []semreg.TypedField) error {
	if err := v.ValidateCapability(capability); err != nil {
		return err
	}
	if fields == nil {
		return failure(semreg.MissingMember, "constraints")
	}
	switch capability.Definition.ID {
	case heatingSetpointCapability:
		return matchAddressedSetpointConstraints(v, heatingSetpointSelector, heatingSetpointOperation, heatingSetpointValue, fields)
	case coolingSetpointCapability:
		return matchAddressedSetpointConstraints(v, coolingSetpointSelector, coolingSetpointOperation, coolingSetpointValue, fields)
	case dhwSetpointCapability:
		return matchAddressedSetpointConstraints(v, dhwSetpointSelector, dhwSetpointOperation, dhwSetpointValue, fields)
	}
	if mode, ok := modeChoices[capability.Definition.ID]; ok {
		return matchModeChoice(v, mode.argument, capability.Constraints[0].Value.Symbols, fields)
	}
	// A constraint on a value that the operation sets records an observation.
	// The request is checked against the operation's declaration, and the
	// setting route supplies the limits of the requested value.
	if operationID, argument, ok := observingOperation(capability.Definition.ID); ok {
		return argumentsOK(v, operationID, argument, fields)
	}
	spec := capabilities[capability.Definition.ID]
	if len(fields) != len(spec.constraints) {
		return failure(semreg.InvalidValue, "thermal capability constraints")
	}
	for i, field := range fields {
		if field.ID != spec.constraints[i] {
			return failure(semreg.InvalidValue, "thermal capability constraint")
		}
		if err := v.ValidateField(definition(field.ID), field); err != nil {
			return err
		}
		if field.ID == dhwOverrunFact && dhwOverrunToken(field.Value.Symbol) == dhwOverrunToken(capability.Constraints[i].Value.Symbol) {
			continue
		}
		if !equalValue(field.Value, capability.Constraints[i].Value) {
			return failure(semreg.InvalidValue, "thermal capability constraint value")
		}
	}
	return nil
}

// observingOperation returns the operation of a capability whose constraints
// are all values that the operation sets. A DHW overrun constraint is the
// command that the capability performs, so it stays a condition.
func observingOperation(capability semreg.DefinitionID) (semreg.DefinitionID, semreg.DefinitionID, bool) {
	for operationID, spec := range operations {
		if spec.capability != capability {
			continue
		}
		if _, command := dhwOverrunControls[operationID]; command {
			return "", "", false
		}
		for _, constraint := range capabilities[capability].constraints {
			if constraint != spec.argument && !containsID(operationParameters[operationID], constraint) {
				return "", "", false
			}
		}
		return operationID, spec.argument, true
	}
	return "", "", false
}

func (v validator) EvaluatePredicate(candidate semreg.FactCandidate, predicate semreg.PredicateOp, expected semreg.Value) (bool, error) {
	if err := candidate.Validate(); err != nil {
		return false, err
	}
	if err := expected.Validate(); err != nil {
		return false, err
	}
	if err := v.ValidateFact(candidate.Key, candidate.Value); err != nil {
		return false, err
	}
	if err := v.ValidateFact(candidate.Key, &expected); err != nil {
		return false, err
	}
	if predicate == semreg.PredicateEqual {
		return equalValue(*candidate.Value, expected), nil
	}
	if predicate == semreg.PredicateNotEqual {
		return !equalValue(*candidate.Value, expected), nil
	}
	if candidate.Value.Kind != semreg.ValueQuantity || expected.Kind != semreg.ValueQuantity {
		return false, failure(semreg.InvalidValue, "thermal predicate")
	}
	comparison := compareDecimal(candidate.Value.Quantity.Number, expected.Quantity.Number)
	switch predicate {
	case semreg.PredicateLess:
		return comparison < 0, nil
	case semreg.PredicateLessEqual:
		return comparison <= 0, nil
	case semreg.PredicateGreater:
		return comparison > 0, nil
	case semreg.PredicateGreaterEqual:
		return comparison >= 0, nil
	}
	return false, failure(semreg.InvalidEnum, "thermal predicate")
}
func (v validator) ValidateIntent(intent operation.Intent) error {
	if err := intent.ValidateWithoutLifetime(); err != nil {
		return err
	}
	if intent.Kind.Pack != pack || intent.Kind.Version != packVersion {
		return failure(semreg.DefinitionOwnerMissing, "thermal operation pack")
	}
	spec, ok := operations[intent.Kind.ID]
	if !ok {
		return failure(semreg.DefinitionOwnerMissing, "thermal operation")
	}
	if intent.RequiredCapability.Pack != pack || intent.RequiredCapability.DefinitionID != spec.capability || intent.RequiredCapability.Versions.Minimum != packVersion || intent.RequiredCapability.Versions.MaximumExclusive != "2.0.0" {
		return failure(semreg.InvalidValue, "thermal required capability")
	}
	if err := argumentsOK(v, intent.Kind.ID, spec.argument, intent.Arguments); err != nil {
		return err
	}
	argument, ok := argumentField(spec.argument, intent.Arguments)
	if !ok {
		return failure(semreg.InvalidValue, "thermal operation arguments")
	}
	effect := intent.ExpectedEffect
	if effect.Rule != definition(spec.effect) || effect.Fact.PackID != pack.ID || effect.Fact.PackVersion != packVersion || effect.Fact.FactID != spec.argument || effect.Operator != semreg.PredicateEqual {
		return failure(semreg.InvalidValue, "thermal expected effect")
	}
	field, _ := findField(spec.argument)
	if err := validateDimensions(effect.Fact.Dimensions, field); err != nil {
		return err
	}
	switch intent.Kind.ID {
	case heatingSetpointOperation, coolingSetpointOperation, dhwSetpointOperation:
		parameters := operationParameters[intent.Kind.ID]
		selector, found := argumentField(parameters[0], intent.Arguments)
		qualifier := fieldQualifiers[spec.argument][0]
		var selected semreg.Value
		for _, dimension := range effect.Fact.Dimensions {
			if dimension.ID == qualifier {
				selected = dimension.Value
				break
			}
		}
		if !found || !equalValue(selector.Value, selected) {
			return failure(semreg.InvalidValue, "thermal expected effect setpoint selector")
		}
	}
	if err := validateValue(field, effect.Expected); err != nil {
		return err
	}
	if control, ok := dhwOverrunControls[intent.Kind.ID]; ok {
		if dhwOverrunToken(argument.Value.Symbol) != control.command || dhwOverrunToken(effect.Expected.Symbol) != control.readback {
			return failure(semreg.InvalidValue, "DHW overrun command or expected state")
		}
		return nil
	}
	if !equalValue(argument.Value, effect.Expected) {
		return failure(semreg.InvalidValue, "thermal expected effect value")
	}
	return nil
}
func (v validator) EvaluateReadback(intent operation.Intent, candidate semreg.FactCandidate) (operation.ReadbackRelation, error) {
	if err := v.ValidateIntent(intent); err != nil {
		return "", err
	}
	if candidate.Value == nil || !reflect.DeepEqual(candidate.Key, intent.ExpectedEffect.Fact) {
		return operation.ReadbackInconclusive, nil
	}
	if err := v.ValidateFact(candidate.Key, candidate.Value); err != nil {
		return operation.ReadbackInconclusive, nil
	}
	if control, ok := dhwOverrunControls[intent.Kind.ID]; ok {
		token := dhwOverrunToken(candidate.Value.Symbol)
		if token == "finished" {
			return operation.ReadbackInconclusive, nil
		}
		if token == control.readback {
			return operation.ReadbackConfirms, nil
		}
		return operation.ReadbackContradicts, nil
	}
	if _, mode := modeChoices[intent.RequiredCapability.DefinitionID]; mode {
		if localModeToken(*candidate.Value.Symbol) == localModeToken(*intent.ExpectedEffect.Expected.Symbol) {
			return operation.ReadbackConfirms, nil
		}
	} else if equalValue(*candidate.Value, intent.ExpectedEffect.Expected) {
		return operation.ReadbackConfirms, nil
	}
	return operation.ReadbackContradicts, nil
}
func findField(id semreg.DefinitionID) (fieldSpec, bool) {
	for _, field := range fields {
		if field.id == id {
			return field, true
		}
	}
	return fieldSpec{}, false
}
func argumentsOK(v validator, operationID, argument semreg.DefinitionID, arguments []semreg.TypedField) error {
	seen := map[semreg.DefinitionID]int{}
	found := false
	for _, field := range arguments {
		seen[field.ID]++
		if seen[field.ID] > 1 {
			return failure(semreg.InvalidValue, "thermal repeated field")
		}
		if field.ID == argument {
			found = true
		} else if !containsID(operationParameters[operationID], field.ID) {
			return failure(semreg.InvalidValue, "thermal undeclared field")
		}
		if err := v.ValidateField(definition(field.ID), field); err != nil {
			return err
		}
	}
	if !found {
		return failure(semreg.InvalidValue, "thermal missing argument")
	}
	return nil
}

func argumentField(argument semreg.DefinitionID, arguments []semreg.TypedField) (semreg.TypedField, bool) {
	for _, field := range arguments {
		if field.ID == argument {
			return field, true
		}
	}
	return semreg.TypedField{}, false
}

func containsID(values []semreg.DefinitionID, id semreg.DefinitionID) bool {
	for _, value := range values {
		if value == id {
			return true
		}
	}
	return false
}

func validateDimensions(values []semreg.Dimension, spec fieldSpec) error {
	want := append([]semreg.DefinitionID{}, fieldQualifiers[spec.id]...)
	want = append(want, spec.dimension)
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	if len(values) != len(want) {
		return failure(semreg.InvalidValue, "thermal fact dimensions")
	}
	for i, value := range values {
		if value.ID != want[i] || !dimensionShapeOK(value) {
			return failure(semreg.InvalidValue, "thermal fact dimension")
		}
	}
	return nil
}

func dimensionShapeOK(value semreg.Dimension) bool {
	if value.ID == heatingSetpointDimension || value.ID == coolingSetpointDimension || value.ID == dhwSetpointDimension {
		return validAddressedSetpointID(value.Value)
	}
	if kind, ok := qualifierKinds[value.ID]; ok {
		if kind == semreg.ValueSymbol {
			symbols := qualifierSymbols[value.ID]
			return value.Value.Kind == semreg.ValueSymbol && symbolListed(value.ID, symbols, value.Value.Symbol)
		}
		if kind == semreg.ValueQuantity {
			return value.Value.Kind == semreg.ValueQuantity && value.Value.Quantity != nil && value.Value.Quantity.Unit == "unit.one"
		}
		return value.Value.Kind == semreg.ValueText && value.Value.Text != nil
	}
	return dimensions[value.ID] == value.Value.Kind && value.Value.Text != nil
}
func (v validator) validateConstraints(values []semreg.TypedField, expected []semreg.DefinitionID) error {
	if values == nil {
		return failure(semreg.MissingMember, "constraints")
	}
	if len(values) != len(expected) {
		return failure(semreg.InvalidValue, "thermal capability constraints")
	}
	for i, value := range values {
		if value.ID != expected[i] {
			return failure(semreg.InvalidValue, "thermal capability constraint")
		}
		if err := v.ValidateField(definition(value.ID), value); err != nil {
			return err
		}
	}
	return nil
}
func matchAddressedSetpointConstraints(v validator, selector, operation, value semreg.DefinitionID, fields []semreg.TypedField) error {
	if _, found := argumentField(selector, fields); !found {
		return failure(semreg.InvalidValue, "thermal missing setpoint selector")
	}
	return argumentsOK(v, operation, value, fields)
}

func validAddressedSetpointID(value semreg.Value) bool {
	return value.Kind == semreg.ValueQuantity && value.Quantity != nil && value.Quantity.Unit == "unit.one" &&
		value.Quantity.Number.Exponent10 >= 0 && !strings.HasPrefix(value.Quantity.Number.Coefficient, "-")
}

func addressedSetpointSelector(id semreg.DefinitionID) bool {
	return id == heatingSetpointSelector || id == coolingSetpointSelector || id == dhwSetpointSelector
}

func validateValue(spec fieldSpec, value semreg.Value) error {
	if addressedSetpointSelector(spec.id) && !validAddressedSetpointID(value) {
		return failure(semreg.InvalidValue, "thermal addressed setpoint selector")
	}
	if value.Kind != spec.kind {
		return failure(semreg.InvalidValue, "thermal value kind")
	}
	switch spec.kind {
	case semreg.ValueQuantity:
		if value.Quantity == nil || value.Quantity.Unit != spec.unit {
			return failure(semreg.InvalidValue, "thermal quantity unit")
		}
		if spec.minimum != nil && compareDecimal(value.Quantity.Number, spec.minimum.decimal()) < 0 {
			return failure(semreg.BoundsExceeded, "thermal quantity bounds")
		}
		if spec.maximum != nil && compareDecimal(value.Quantity.Number, spec.maximum.decimal()) > 0 {
			return failure(semreg.BoundsExceeded, "thermal quantity bounds")
		}
	case semreg.ValueBoolean:
		if value.Boolean == nil {
			return failure(semreg.InvalidValue, "thermal boolean")
		}
	case semreg.ValueText:
		if value.Text == nil {
			return failure(semreg.InvalidValue, "thermal text")
		}
	case semreg.ValueTime:
		if value.Time == nil {
			return failure(semreg.InvalidValue, "thermal time")
		}
	case semreg.ValueSymbol:
		if !symbolListed(spec.id, spec.symbols, value.Symbol) {
			return failure(semreg.InvalidValue, "thermal symbol")
		}
	case semreg.ValueSymbols:
		if len(value.Symbols) == 0 {
			return failure(semreg.InvalidValue, "thermal symbols")
		}
		for i := range value.Symbols {
			if !symbolListed(spec.id, spec.symbols, &value.Symbols[i]) {
				return failure(semreg.InvalidValue, "thermal symbols")
			}
		}
	default:
		return failure(semreg.InvalidValue, "thermal value kind")
	}
	return nil
}

func symbolListed(namespace semreg.DefinitionID, symbols []string, symbol *semreg.Symbol) bool {
	if symbol == nil || !symbol.Known || symbol.Namespace != namespace {
		return false
	}
	return contains(symbols, string(symbol.Namespace)+"."+symbol.Token) || contains(symbols, symbol.Token)
}
func compareDecimal(a, b semreg.Decimal) int { return decimalRat(a).Cmp(decimalRat(b)) }
func decimalRat(value semreg.Decimal) *big.Rat {
	ratio := new(big.Rat)
	ratio.SetString(value.Coefficient)
	if value.Exponent10 >= 0 {
		return ratio.Mul(ratio, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(value.Exponent10)), nil)))
	}
	return ratio.Quo(ratio, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-value.Exponent10)), nil)))
}
func equalValue(a, b semreg.Value) bool {
	if a.Kind == semreg.ValueQuantity && b.Kind == semreg.ValueQuantity && a.Quantity != nil && b.Quantity != nil {
		return a.Quantity.Unit == b.Quantity.Unit && compareDecimal(a.Quantity.Number, b.Quantity.Number) == 0
	}
	return reflect.DeepEqual(a, b)
}
func contains(values []string, expected string) bool {
	for _, value := range values {
		if strings.Compare(value, expected) == 0 {
			return true
		}
	}
	return false
}
func failure(id semreg.ErrorID, detail string) error { return &semreg.Error{ID: id, Detail: detail} }

// graphDimensionsOK keeps the single dimension of a field under graph
// enforcement: it is the field's resource dimension, the catalog declares it as
// the field's resolved subject without a qualifier dimension, and its value
// names a resource.
func graphDimensionsOK(values []semreg.Dimension, spec fieldSpec, subject semreg.GraphFactSubject) error {
	if err := validateDimensions(values, spec); err != nil {
		return err
	}
	if !subject.Resolved || subject.Dimension != spec.dimension || !sameIDs(subject.Qualifiers, fieldQualifiers[spec.id]) {
		return failure(semreg.InvalidValue, "thermal fact subject")
	}
	if subject.Kind == "" && len(subject.Classes) == 0 {
		return failure(semreg.InvalidValue, "thermal fact subject class")
	}
	for _, value := range values {
		if value.ID == spec.dimension {
			if value.Value.Text == nil || semreg.ResourceID(*value.Value.Text).Validate() != nil {
				return failure(semreg.InvalidValue, "thermal fact resource dimension")
			}
		}
	}
	return nil
}

func sameIDs(got, want []semreg.DefinitionID) bool {
	if len(got) != len(want) {
		return false
	}
	left := append([]semreg.DefinitionID(nil), got...)
	right := append([]semreg.DefinitionID(nil), want...)
	sort.Slice(left, func(i, j int) bool { return left[i] < left[j] })
	sort.Slice(right, func(i, j int) bool { return right[i] < right[j] })
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
