package evse

import (
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	operation "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"math/big"
	"reflect"
	"sort"
	"strings"
)

// New returns the stateless, immutable validator of the EVSE pack
// helianthus.pack.evse. The value also implements operation.OperationPackValidator
// and semreg.PackMetadataProvider, so the same value can be passed to
// operation.NewKernel.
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
func (v validator) ValidateFact(k semreg.FactKey, value *semreg.Value) error {
	return validateFact(k, value, func(values []semreg.Dimension, _ semreg.DefinitionID) error {
		spec, ok := findField(k.FactID)
		if !ok {
			return fail(semreg.DefinitionOwnerMissing, "evse fact")
		}
		return dimensionsOK(values, spec)
	})
}

// ValidateGraphFact validates a fact under graph enforcement: the dimensions
// are exactly the ones the catalog declares for the field, the resource
// dimension carries an opaque resource identifier and every qualifier
// dimension keeps the shape it has without the catalog.
func (v validator) ValidateGraphFact(k semreg.FactKey, value *semreg.Value, subject semreg.GraphFactSubject) error {
	return validateFact(k, value, func(values []semreg.Dimension, expected semreg.DefinitionID) error {
		return graphDimensionsOK(values, expected, subject)
	})
}
func validateFact(k semreg.FactKey, value *semreg.Value, dimensionsCheck func([]semreg.Dimension, semreg.DefinitionID) error) error {
	if err := k.Validate(); err != nil {
		return err
	}
	if value == nil {
		return fail(semreg.MissingMember, "fact value")
	}
	if err := value.Validate(); err != nil {
		return err
	}
	if k.PackID != pack.ID || k.PackVersion != pack.Version {
		return fail(semreg.DefinitionOwnerMissing, "evse pack")
	}
	s, ok := findField(k.FactID)
	if !ok {
		return fail(semreg.DefinitionOwnerMissing, "evse fact")
	}
	if err := dimensionsCheck(k.Dimensions, s.dimension); err != nil {
		return err
	}
	if err := valueOK(s, *value); err != nil {
		return err
	}
	if s.id == coordinationPrefix+"peer.timeout" {
		for _, d := range k.Dimensions {
			if d.ID == coordinationDimension("peer_role") && d.Value.Symbol.Token == "cem" &&
				compare(value.Quantity.Number, semreg.Decimal{Coefficient: "4"}) > 0 {
				return fail(semreg.BoundsExceeded, "evse quantity bounds")
			}
		}
	}
	return nil
}
func (v validator) ValidateService(s semreg.ServiceInstance) error {
	if err := s.Validate(); err != nil {
		return err
	}
	if s.Definition.Pack != pack || s.Definition.Version != packVersion {
		return fail(semreg.DefinitionOwnerMissing, "evse service pack")
	}
	if _, ok := services[s.Definition.ID]; !ok {
		return fail(semreg.DefinitionOwnerMissing, "evse service")
	}
	return nil
}
func (v validator) ValidateCapability(c semreg.CapabilityInstance) error {
	if err := c.Validate(); err != nil {
		return err
	}
	if c.Definition.Pack != pack || c.Definition.Version != packVersion {
		return fail(semreg.DefinitionOwnerMissing, "evse capability pack")
	}
	s, ok := capabilities[c.Definition.ID]
	if !ok {
		return fail(semreg.DefinitionOwnerMissing, "evse capability")
	}
	if c.Qualification != semreg.QualificationQualified {
		return fail(semreg.CapabilityNotQualified, "qualified current binding")
	}
	if c.Availability != semreg.AvailabilityAvailable {
		return fail(semreg.CapabilityUnavailable, "current binding")
	}
	if validatesAllocatedCurrentAtOwner(c) {
		return nil
	}
	if c.Definition.ID == curveCapability && len(c.Constraints) != 0 {
		return v.constraintsOK(c.Constraints, []semreg.DefinitionID{curveSlotCountMax})
	}
	if c.Definition.ID == tariffCapability {
		return validateTariffConstraints(v, c.Constraints)
	}
	return v.constraintsOK(c.Constraints, s.constraints)
}
func (v validator) ValidateField(r semreg.DefinitionRef, f semreg.TypedField) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if err := f.Validate(); err != nil {
		return err
	}
	if r.Pack != pack || r.Version != packVersion || r.ID != f.ID {
		return fail(semreg.DefinitionOwnerMissing, "evse field")
	}
	s, ok := findField(r.ID)
	if !ok {
		return fail(semreg.DefinitionOwnerMissing, "evse field")
	}
	return valueOK(s, f.Value)
}
func (v validator) MatchConstraints(c semreg.CapabilityInstance, fs []semreg.TypedField) error {
	if err := v.ValidateCapability(c); err != nil {
		return err
	}
	if fs == nil {
		return fail(semreg.MissingMember, "constraints")
	}
	// The kernel passes a non-nil empty list for a validated rule-only release.
	if len(fs) == 0 && c.Definition.ID == operations[limitReleaseOperation].capability {
		return nil
	}
	for id, coordination := range coordinationOperations {
		op := operations[id]
		if op.capability == c.Definition.ID {
			if err := coordination.validateArguments(v, id, fs); err != nil {
				return err
			}
			if id == curveOperation {
				return withinCurveSlotCount(c, fs)
			}
			if id == tariffOperation {
				return withinTariffLimits(c, fs)
			}
			return nil
		}
	}
	// A constraint on a value that the operation sets records an observation.
	// The request is checked against the operation's declaration, and the
	// setting route supplies the limits of the requested value.
	if operationID, argument, ok := observingOperation(c.Definition.ID); ok {
		return argumentsOK(v, operationID, argument, fs)
	}
	s := capabilities[c.Definition.ID]
	if len(fs) != len(s.constraints) {
		return fail(semreg.InvalidValue, "evse capability constraints")
	}
	for i, f := range fs {
		if f.ID != s.constraints[i] {
			return fail(semreg.InvalidValue, "evse capability constraint")
		}
		if err := v.ValidateField(definition(f.ID), f); err != nil {
			return err
		}
		if !equal(f.Value, c.Constraints[i].Value) {
			return fail(semreg.InvalidValue, "evse capability constraint value")
		}
	}
	return nil
}

// observingOperation returns the operation of a capability whose constraints
// are all values that the operation sets.
func observingOperation(capability semreg.DefinitionID) (semreg.DefinitionID, semreg.DefinitionID, bool) {
	for operationID, spec := range operations {
		if spec.capability != capability {
			continue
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

// A connector can delegate its device-dependent current range to its exact
// setting owner and publish no observed current.
func validatesAllocatedCurrentAtOwner(c semreg.CapabilityInstance) bool {
	return c.Definition.ID == operations[limitReleaseOperation].capability && len(c.Constraints) == 0
}

func (v validator) EvaluatePredicate(c semreg.FactCandidate, p semreg.PredicateOp, e semreg.Value) (bool, error) {
	if err := c.Validate(); err != nil {
		return false, err
	}
	if err := e.Validate(); err != nil {
		return false, err
	}
	if err := v.ValidateFact(c.Key, c.Value); err != nil {
		return false, err
	}
	if err := v.ValidateFact(c.Key, &e); err != nil {
		return false, err
	}
	if p == semreg.PredicateEqual {
		return equal(*c.Value, e), nil
	}
	if p == semreg.PredicateNotEqual {
		return !equal(*c.Value, e), nil
	}
	if c.Value.Kind != semreg.ValueQuantity || e.Kind != semreg.ValueQuantity {
		return false, fail(semreg.InvalidValue, "evse predicate")
	}
	n := compare(c.Value.Quantity.Number, e.Quantity.Number)
	switch p {
	case semreg.PredicateLess:
		return n < 0, nil
	case semreg.PredicateLessEqual:
		return n <= 0, nil
	case semreg.PredicateGreater:
		return n > 0, nil
	case semreg.PredicateGreaterEqual:
		return n >= 0, nil
	}
	return false, fail(semreg.InvalidEnum, "evse predicate")
}
func (v validator) ValidateIntent(i operation.Intent) error {
	if err := i.ValidateWithoutLifetime(); err != nil {
		return err
	}
	spec, ok := operations[i.Kind.ID]
	if !ok || i.Kind != definition(i.Kind.ID) {
		return fail(semreg.DefinitionOwnerMissing, "evse operation")
	}
	if i.RequiredCapability.Pack != pack || i.RequiredCapability.DefinitionID != spec.capability || i.RequiredCapability.Versions.Minimum != packVersion || i.RequiredCapability.Versions.MaximumExclusive != "2.0.0" {
		return fail(semreg.InvalidValue, "evse required capability")
	}
	if _, ok := coordinationOperations[i.Kind.ID]; ok {
		for _, d := range i.ExpectedEffect.Fact.Dimensions {
			if d.ID == vehicleDimension && d.Value.Text != nil {
				_, effect, err := CoordinationEffects(i.Kind, semreg.ResourceID(*d.Value.Text), i.Arguments)
				if err == nil && reflect.DeepEqual(effect, i.ExpectedEffect) {
					return nil
				}
			}
		}
		return fail(semreg.InvalidValue, "evse vehicle expected effect")
	}
	if i.ExpectedEffect.Unconfirmed() {
		release := releaseMetadata(i.Kind.ID)
		// Structural validation has already required exactly one argument.
		if release == nil || i.ExpectedEffect.Rule != definition(spec.effect) ||
			i.Arguments[0].ID != spec.argument || !reflect.DeepEqual(i.Arguments[0].Value, release.Argument) {
			return fail(semreg.InvalidValue, "evse release rule or argument")
		}
		return nil
	}
	if err := argumentsOK(v, i.Kind.ID, spec.argument, i.Arguments); err != nil {
		return err
	}
	argument, found := argumentField(spec.argument, i.Arguments)
	if !found {
		return fail(semreg.InvalidValue, "evse operation arguments")
	}
	e := i.ExpectedEffect
	if e.Rule != definition(spec.effect) || e.Fact.PackID != pack.ID || e.Fact.PackVersion != packVersion || e.Fact.FactID != spec.argument || e.Operator != semreg.PredicateEqual {
		return fail(semreg.InvalidValue, "evse expected effect")
	}
	s, _ := findField(e.Fact.FactID)
	if err := dimensionsOK(e.Fact.Dimensions, s); err != nil {
		return err
	}
	if err := valueOK(s, e.Expected); err != nil {
		return err
	}
	if !equal(argument.Value, e.Expected) {
		return fail(semreg.InvalidValue, "evse expected effect value")
	}
	return nil
}

func argumentsOK(v validator, operationID, argument semreg.DefinitionID, arguments []semreg.TypedField) error {
	seen := map[semreg.DefinitionID]int{}
	found := false
	for _, field := range arguments {
		seen[field.ID]++
		if seen[field.ID] > 1 {
			return fail(semreg.InvalidValue, "evse repeated field")
		}
		if field.ID == argument {
			found = true
		} else if !containsID(operationParameters[operationID], field.ID) {
			return fail(semreg.InvalidValue, "evse undeclared field")
		}
		if err := v.ValidateField(definition(field.ID), field); err != nil {
			return err
		}
	}
	if !found {
		return fail(semreg.InvalidValue, "evse missing argument")
	}
	if phaseID, phase := phaseOperation(operations[operationID].capability); phase {
		state, _ := argumentField(argument, arguments)
		current, present := argumentField(operationParameters[phaseID][0], arguments)
		if *state.Value.Boolean && !present {
			return fail(semreg.InvalidValue, "evse active phase current required")
		}
		if present && compare(current.Value.Quantity.Number, semreg.Decimal{Coefficient: "0"}) < 0 {
			return fail(semreg.BoundsExceeded, "evse phase current")
		}
	}
	return nil
}

func phaseOperation(capability semreg.DefinitionID) (semreg.DefinitionID, bool) {
	switch capability {
	case "evse.capability.set_allocated_current_phase":
		return "evse.operation.set_allocated_current_phase", true
	case "evse.capability.set_recommended_current_phase":
		return "evse.operation.set_recommended_current_phase", true
	default:
		return "", false
	}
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
func (v validator) EvaluateReadback(i operation.Intent, c semreg.FactCandidate) (operation.ReadbackRelation, error) {
	if err := v.ValidateIntent(i); err != nil {
		return "", err
	}
	if c.Value == nil || !reflect.DeepEqual(c.Key, i.ExpectedEffect.Fact) {
		return operation.ReadbackInconclusive, nil
	}
	if err := v.ValidateFact(c.Key, c.Value); err != nil {
		return operation.ReadbackInconclusive, nil
	}
	if i.ExpectedEffect.Fact.FactID == tariffIntervalsField {
		return compareTariffIntervals(*c.Value.Records, *i.ExpectedEffect.Expected.Records), nil
	}
	if i.ExpectedEffect.Fact.FactID == curveRecordsField && i.ExpectedEffect.Operator == semreg.PredicateContains {
		return compareCurveRecords(*c.Value.Records, *i.ExpectedEffect.Expected.Records), nil
	}
	if i.ExpectedEffect.Operator == semreg.PredicateContains {
		return compareRecord(c.Value, i.ExpectedEffect.Expected), nil
	}
	if equal(*c.Value, i.ExpectedEffect.Expected) {
		return operation.ReadbackConfirms, nil
	}
	return operation.ReadbackContradicts, nil
}
func findField(id semreg.DefinitionID) (fieldSpec, bool) {
	for _, f := range fields {
		if f.id == id {
			return f, true
		}
	}
	return fieldSpec{}, false
}
func dimensionsOK(ds []semreg.Dimension, spec fieldSpec) error {
	want := append([]semreg.DefinitionID{}, fieldQualifiers[spec.id]...)
	want = append(want, spec.dimension)
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	if len(ds) != len(want) {
		return fail(semreg.InvalidValue, "evse dimensions")
	}
	for i, d := range ds {
		if d.ID != want[i] || !dimensionShapeOK(d) {
			return fail(semreg.InvalidValue, "evse dimension")
		}
	}
	return nil
}

func dimensionShapeOK(d semreg.Dimension) bool {
	if kind, ok := qualifierKinds[d.ID]; ok {
		if kind == semreg.ValueSymbol {
			return d.Value.Kind == semreg.ValueSymbol && symbolListed(d.ID, qualifierSymbols[d.ID], d.Value.Symbol)
		}
		if kind == semreg.ValueQuantity {
			if strings.HasPrefix(string(d.ID), coordinationDimensionPrefix) && !nonnegativeInteger(d.Value) {
				return false
			}
			return d.Value.Kind == semreg.ValueQuantity && d.Value.Quantity != nil && d.Value.Quantity.Unit == "unit.one"
		}
		return d.Value.Kind == semreg.ValueText && d.Value.Text != nil
	}
	return dimensions[d.ID] == d.Value.Kind && d.Value.Text != nil
}
func (v validator) constraintsOK(values []semreg.TypedField, want []semreg.DefinitionID) error {
	if values == nil {
		return fail(semreg.MissingMember, "constraints")
	}
	if len(values) != len(want) {
		return fail(semreg.InvalidValue, "evse capability constraints")
	}
	for i, value := range values {
		if value.ID != want[i] {
			return fail(semreg.InvalidValue, "evse capability constraint")
		}
		if err := v.ValidateField(definition(value.ID), value); err != nil {
			return err
		}
	}
	return nil
}

const (
	curveDurationField   = coordinationPrefix + "curve.duration"
	curveDurationMinimum = "0"
)

func coordinationKeyField(id semreg.DefinitionID) bool {
	return strings.HasPrefix(string(id), coordinationPrefix+"key.")
}

func coordinationCountField(id semreg.DefinitionID) bool {
	return id == coordinationPrefix+"peer.counter" || id == curveSlotCountMax || tariffCountField(id)
}

func valueOK(s fieldSpec, v semreg.Value) error {
	if v.Kind != s.kind {
		return fail(semreg.InvalidValue, "evse value kind")
	}
	if s.kind == semreg.ValueQuantity {
		if v.Quantity == nil || v.Quantity.Unit != s.unit {
			return fail(semreg.InvalidValue, "evse quantity unit")
		}
		if coordinationKeyField(s.id) && !nonnegativeInteger(v) {
			return fail(semreg.InvalidValue, "evse coordination identifier")
		}
		if coordinationCountField(s.id) && !nonnegativeInteger(v) {
			return fail(semreg.InvalidValue, "evse coordination count")
		}
		if s.id == curveDurationField && compare(v.Quantity.Number, semreg.Decimal{Coefficient: curveDurationMinimum}) <= 0 {
			return fail(semreg.BoundsExceeded, "evse curve duration")
		}
		if s.minimum != nil && compare(v.Quantity.Number, s.minimum.decimal()) < 0 {
			return fail(semreg.BoundsExceeded, "evse quantity bounds")
		}
		if s.maximum != nil && compare(v.Quantity.Number, s.maximum.decimal()) > 0 {
			return fail(semreg.BoundsExceeded, "evse quantity bounds")
		}
		return nil
	}
	if s.kind == semreg.ValueBoolean {
		if v.Boolean == nil {
			return fail(semreg.InvalidValue, "evse boolean")
		}
		return nil
	}
	if s.id == tariffIntervalsField {
		_, err := parseTariffIntervals(*v.Records)
		return err
	}
	switch s.id {
	case tariffTiersField:
		_, err := parseTariffTiers(*v.Records)
		return err
	case tariffBoundariesField:
		_, err := parseTariffBoundaries(*v.Records)
		return err
	case tariffIncentivesField:
		_, err := parseTariffIncentives(*v.Records)
		return err
	}
	if s.id == curveRemovedSlotsField {
		return validateCurveRemovals(*v.Records)
	}
	if s.id == curveRecordsField {
		return validateCurveRecords(*v.Records)
	}
	if s.kind == semreg.ValueText {
		if v.Text == nil {
			return fail(semreg.InvalidValue, "evse text")
		}
		for _, spec := range coordinationOperations {
			if s.id == coordinationPrefix+semreg.DefinitionID(spec.record) {
				_, err := spec.decodeRecord(v)
				return err
			}
		}
		return nil
	}
	if s.kind == semreg.ValueTime {
		if v.Time == nil {
			return fail(semreg.InvalidValue, "evse time")
		}
		return nil
	}
	if s.kind == semreg.ValueSymbol {
		if !symbolListed(s.id, s.symbols, v.Symbol) {
			return fail(semreg.InvalidValue, "evse symbol")
		}
		return nil
	}
	if s.kind == semreg.ValueSymbols {
		if len(v.Symbols) == 0 {
			return fail(semreg.InvalidValue, "evse symbols")
		}
		for i := range v.Symbols {
			if !symbolListed(s.id, s.symbols, &v.Symbols[i]) {
				return fail(semreg.InvalidValue, "evse symbols")
			}
		}
		return nil
	}
	return fail(semreg.InvalidValue, "evse value kind")
}

func symbolListed(namespace semreg.DefinitionID, symbols []string, symbol *semreg.Symbol) bool {
	if symbol == nil || !symbol.Known || symbol.Namespace != namespace {
		return false
	}
	return contains(symbols, string(symbol.Namespace)+"."+symbol.Token) || contains(symbols, symbol.Token)
}
func compare(a, b semreg.Decimal) int { return rat(a).Cmp(rat(b)) }
func rat(v semreg.Decimal) *big.Rat {
	r := new(big.Rat)
	r.SetString(v.Coefficient)
	if v.Exponent10 >= 0 {
		return r.Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(v.Exponent10)), nil)))
	}
	return r.Quo(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-v.Exponent10)), nil)))
}
func equal(a, b semreg.Value) bool {
	if a.Kind == semreg.ValueQuantity && b.Kind == semreg.ValueQuantity && a.Quantity != nil && b.Quantity != nil {
		return a.Quantity.Unit == b.Quantity.Unit && compare(a.Quantity.Number, b.Quantity.Number) == 0
	}
	return reflect.DeepEqual(a, b)
}
func contains(vs []string, w string) bool {
	for _, v := range vs {
		if strings.Compare(v, w) == 0 {
			return true
		}
	}
	return false
}
func fail(id semreg.ErrorID, d string) error { return &semreg.Error{ID: id, Detail: d} }

// graphDimensionsOK replaces the single text dimension of a field under graph
// enforcement: exactly the declared resource dimension, whose value is an
// opaque identifier, plus the declared qualifier dimensions. The field's own
// dimension is one of them.
func graphDimensionsOK(values []semreg.Dimension, expected semreg.DefinitionID, subject semreg.GraphFactSubject) error {
	declared := append([]semreg.DefinitionID{}, subject.Qualifiers...)
	if subject.Resolved {
		declared = append(declared, subject.Dimension)
	}
	sort.Slice(declared, func(i, j int) bool { return declared[i] < declared[j] })
	if len(values) != len(declared) {
		return fail(semreg.InvalidValue, "evse dimensions")
	}
	if subject.Resolved && subject.Kind == "" && len(subject.Classes) == 0 {
		return fail(semreg.InvalidValue, "evse fact subject class")
	}
	own := false
	for i, d := range values {
		if d.ID != declared[i] || !dimensionShapeOK(d) {
			return fail(semreg.InvalidValue, "evse dimension")
		}
		if subject.Resolved && d.ID == subject.Dimension {
			if d.Value.Text == nil || semreg.ResourceID(*d.Value.Text).Validate() != nil {
				return fail(semreg.InvalidValue, "evse resource dimension")
			}
		}
		own = own || d.ID == expected
	}
	if !own {
		return fail(semreg.InvalidValue, "evse dimension")
	}
	return nil
}
