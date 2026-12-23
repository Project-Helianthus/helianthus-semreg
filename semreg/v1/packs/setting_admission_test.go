package packs_test

import (
	"errors"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/infrastructure"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

type settingPack interface {
	operation.OperationPackValidator
	MatchConstraints(semreg.CapabilityInstance, []semreg.TypedField) error
}

// How the capability of an operation is published decides what admission owes
// a value that differs from the published one.
const (
	observesArgument  = "the observed value of the argument"
	observesParameter = "the observed value of a parameter"
	noConstraint      = "no constraint"
	listsChoices      = "a list of choices"
	needsRecords      = "owner checked records"
	realCondition     = "a condition"
	noUnit            = "a quantity without a unit"
)

// The operations that are not plain observations are listed here, so that a new
// one cannot join them without this test changing.
var settingExceptions = map[semreg.DefinitionID]string{
	"thermal.dhw.operation_start_one_time_overrun":     realCondition,
	"thermal.dhw.operation_stop_one_time_overrun":      realCondition,
	"storage.operation.set_charge_limit":               realCondition,
	"storage.operation.set_discharge_limit":            realCondition,
	"thermal.room.operation_set_zone_mode":             listsChoices,
	"thermal.room.operation_set_zone_cooling_mode":     listsChoices,
	"thermal.operation.set_dhw_mode":                   listsChoices,
	"evse.operation.set_vehicle_efficiency":            noUnit,
	"evse.operation.change_vehicle_incentives":         needsRecords,
	"evse.operation.change_vehicle_power_curve":        needsRecords,
	"evse.operation.change_vehicle_tariff_description": needsRecords,
}

var addressedSetpoints = map[semreg.DefinitionID]bool{
	"thermal.room.operation_set_heating_setpoint":    true,
	"thermal.room.operation_set_cooling_setpoint":    true,
	"thermal.dhw.operation_set_temperature_setpoint": true,
}

func TestEverySettingOperationAdmitsANewValue(t *testing.T) {
	registry, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	seen := map[semreg.DefinitionID]bool{}
	// Admission derives the operation from its capability, so a capability
	// serves one operation.
	served := map[semreg.DefinitionRef]semreg.DefinitionID{}
	for _, source := range []struct {
		validator semreg.PackValidator
		metadata  semreg.PackMetadata
	}{
		{thermal.New(), thermal.Metadata()},
		{pv.New(), pv.Metadata()},
		{storage.New(), storage.Metadata()},
		{energymanagement.New(), energymanagement.Metadata()},
		{equipment.New(), equipment.Metadata()},
		{evse.New(), evse.Metadata()},
		{infrastructure.New(), infrastructure.Metadata()},
	} {
		if len(source.metadata.Operations) == 0 {
			continue
		}
		validator, ok := source.validator.(settingPack)
		if !ok {
			t.Fatalf("%s declares operations without admission", source.metadata.Pack.ID)
		}
		for _, op := range source.metadata.Operations {
			seen[op.Ref.ID] = true
			if other, ok := served[op.Capability]; ok {
				t.Errorf("%s serves %s and %s", op.Capability.ID, other, op.Ref.ID)
			}
			served[op.Capability] = op.Ref.ID
			if settingExceptions[op.Ref.ID] == noUnit {
				counts[noUnit]++
				requireNoPublishableUnit(t, validator, op, registry)
				continue
			}
			if settingExceptions[op.Ref.ID] == needsRecords {
				counts[needsRecords]++
				continue
			}
			t.Run(string(op.Ref.ID), func(t *testing.T) {
				c := newSettingCase(t, registry, catalog, validator, op, source.metadata.Fields)
				counts[c.class]++
				c.check(t)
			})
		}
	}
	for id := range settingExceptions {
		if !seen[id] {
			t.Errorf("%s is listed as an exception and is not in the registry", id)
		}
	}
	for _, class := range []string{observesArgument, observesParameter, noConstraint, listsChoices, needsRecords, realCondition, noUnit} {
		if counts[class] == 0 {
			t.Errorf("no operation has %s", class)
		}
	}
	t.Logf("operations by capability: %v", counts)
}

// requireNoPublishableUnit records an operation that no admission rule can
// reach: its field is a quantity that names no unit, and a quantity without a
// unit is not a value. A unit added to the field fails this check.
func requireNoPublishableUnit(t *testing.T, validator settingPack, op semreg.OperationMetadata, registry *semreg.PackMetadataRegistry) {
	t.Helper()
	field, ok := registry.Field(op.Argument)
	if !ok || field.ValueKind != semreg.ValueQuantity || field.CanonicalUnit != nil {
		t.Fatalf("%s is no longer a quantity without a unit: %#v", op.Argument.ID, field)
	}
	for _, unit := range []semreg.DefinitionID{"", "unit.one", "unit.ratio"} {
		value := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "1"}, Unit: unit}}
		if err := validator.ValidateField(op.Argument, semreg.TypedField{ID: op.Argument.ID, Value: value}); err == nil {
			t.Fatalf("%s accepts unit %q", op.Argument.ID, unit)
		}
	}
}

type settingCase struct {
	registry  *semreg.PackMetadataRegistry
	catalog   *graph.Catalog
	validator settingPack
	op        semreg.OperationMetadata
	fields    []semreg.FieldMetadata

	class      string
	capability semreg.CapabilityInstance
	// request holds a value that differs from the published one.
	request []semreg.TypedField
	// published holds the published value, where the capability has one.
	published []semreg.TypedField
}

func newSettingCase(t *testing.T, registry *semreg.PackMetadataRegistry, catalog *graph.Catalog, validator settingPack, op semreg.OperationMetadata, fields []semreg.FieldMetadata) settingCase {
	t.Helper()
	c := settingCase{registry: registry, catalog: catalog, validator: validator, op: op, fields: fields}
	capability := func(constraints ...semreg.TypedField) semreg.CapabilityInstance {
		return semreg.CapabilityInstance{
			InstanceID: "cap:1", AssetID: "asset:1", ServiceInstance: "service:1", Definition: op.Capability, BindingID: "binding:1",
			SourceEpochID: "epoch:1", DriverGeneration: "1", Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable,
			Constraints: append([]semreg.TypedField{}, constraints...), ActivationEvidence: []semreg.EvidenceRef{settingEvidence()}, Revision: "1",
		}
	}
	accepted := func(constraints ...semreg.TypedField) bool {
		c.capability = capability(constraints...)
		return validator.ValidateCapability(c.capability) == nil
	}

	if settingExceptions[op.Ref.ID] == listsChoices {
		c.class = listsChoices
		c.choiceCase(t, accepted)
		return c
	}
	values := c.values(t, op.Argument)
	observed, requested := values[0], values[len(values)-1]
	switch {
	case settingExceptions[op.Ref.ID] == realCondition:
		c.class = realCondition
		// A DHW overrun capability publishes the one command it performs.
		for _, value := range values {
			if accepted(semreg.TypedField{ID: op.Argument.ID, Value: value}) {
				observed = value
				break
			}
		}
		for _, value := range values {
			if !reflect.DeepEqual(value, observed) {
				requested = value
			}
		}
		if !accepted(semreg.TypedField{ID: op.Argument.ID, Value: observed}) {
			t.Fatal("no condition is publishable")
		}
		c.published = []semreg.TypedField{{ID: op.Argument.ID, Value: observed}}
		c.request = []semreg.TypedField{{ID: op.Argument.ID, Value: requested}}
	case accepted(semreg.TypedField{ID: op.Argument.ID, Value: observed}):
		c.class = observesArgument
		c.published = []semreg.TypedField{{ID: op.Argument.ID, Value: observed}}
		c.request = []semreg.TypedField{{ID: op.Argument.ID, Value: requested}}
	default:
		for _, parameter := range op.Parameters {
			parameterValues := c.values(t, parameter)
			if accepted(semreg.TypedField{ID: parameter.ID, Value: parameterValues[0]}) {
				c.class = observesParameter
				c.published = []semreg.TypedField{{ID: parameter.ID, Value: parameterValues[0]}}
				c.request = []semreg.TypedField{{ID: op.Argument.ID, Value: requested}, {ID: parameter.ID, Value: parameterValues[len(parameterValues)-1]}}
				break
			}
		}
		if c.class == "" {
			if !accepted() {
				t.Fatalf("capability %s cannot be published", op.Capability.ID)
			}
			c.class = noConstraint
			c.request = []semreg.TypedField{{ID: op.Argument.ID, Value: requested}}
		}
	}
	if addressedSetpoints[op.Ref.ID] {
		c.request = append(c.request, semreg.TypedField{ID: op.Parameters[0].ID, Value: oneValue()})
	}
	sortFields(c.request)
	return c
}

// choiceCase publishes two of the argument's tokens as the supported choices,
// requests the second one, and keeps a third one as the value outside them.
func (c *settingCase) choiceCase(t *testing.T, accepted func(...semreg.TypedField) bool) {
	t.Helper()
	values := c.values(t, c.op.Argument)
	if len(values) < 3 {
		t.Fatal("the mode vocabulary has no value outside two choices")
	}
	for _, field := range c.fields {
		if field.ValueKind != semreg.ValueSymbols {
			continue
		}
		choices := []semreg.Symbol{}
		for _, value := range values[:2] {
			choices = append(choices, semreg.Symbol{Namespace: field.Ref.ID, Token: value.Symbol.Token, Known: true})
		}
		constraint := semreg.TypedField{ID: field.Ref.ID, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: choices}}
		if !accepted(constraint) {
			continue
		}
		c.published = []semreg.TypedField{{ID: c.op.Argument.ID, Value: values[0]}}
		c.request = []semreg.TypedField{{ID: c.op.Argument.ID, Value: values[1]}}
		outside := []semreg.TypedField{{ID: c.op.Argument.ID, Value: values[len(values)-1]}}
		refused(t, "value outside the choices", c.validator.MatchConstraints(c.capability, outside), "outside the supported choices")
		return
	}
	t.Fatalf("capability %s accepts no list of choices", c.op.Capability.ID)
}

func (c settingCase) check(t *testing.T) {
	t.Helper()
	if c.class == realCondition {
		refused(t, "value other than the condition", c.validator.MatchConstraints(c.capability, c.request), "")
		if err := c.validator.MatchConstraints(c.capability, c.published); err != nil {
			t.Fatalf("the condition itself: %v", err)
		}
		if !strings.HasPrefix(string(c.op.Capability.ID), "storage.") {
			return
		}
		// Without a published value the limit is left to the setting route.
		c.capability.Constraints = []semreg.TypedField{}
		if err := c.validator.MatchConstraints(c.capability, c.request); err != nil {
			t.Fatalf("new value without a fixed limit: %v", err)
		}
		c.admit(t, c.request, "")
		return
	}
	if c.published != nil && reflect.DeepEqual(c.published[0].Value, argumentValue(c.request, c.published[0].ID)) {
		t.Fatalf("the request %#v does not differ from the published value", c.request)
	}
	if err := c.validator.MatchConstraints(c.capability, c.request); err != nil {
		t.Fatalf("new value: %v", err)
	}
	c.admit(t, c.request, "")

	primary := -1
	for i, field := range c.request {
		if field.ID == c.op.Argument.ID {
			primary = i
		}
	}
	mutate := func(edit func([]semreg.TypedField) []semreg.TypedField) []semreg.TypedField {
		return edit(append([]semreg.TypedField{}, c.request...))
	}
	wrongType := mutate(func(fields []semreg.TypedField) []semreg.TypedField {
		if fields[primary].Value.Kind == semreg.ValueBoolean {
			text := "text"
			fields[primary].Value = semreg.Value{Kind: semreg.ValueText, Text: &text}
			return fields
		}
		value := true
		fields[primary].Value = semreg.Value{Kind: semreg.ValueBoolean, Boolean: &value}
		return fields
	})
	cases := []struct {
		name   string
		fields []semreg.TypedField
		detail string
	}{
		{"wrong type", wrongType, ""},
		{"undeclared argument", mutate(func(fields []semreg.TypedField) []semreg.TypedField {
			fields = append(fields, c.undeclared(t))
			sortFields(fields)
			return fields
		}), "undeclared field"},
		{"missing primary argument", mutate(func(fields []semreg.TypedField) []semreg.TypedField {
			return slices.Delete(fields, primary, primary+1)
		}), "missing argument"},
	}
	for i, field := range c.request {
		if field.Value.Kind != semreg.ValueQuantity {
			continue
		}
		cases = append(cases, struct {
			name   string
			fields []semreg.TypedField
			detail string
		}{"wrong unit of " + string(field.ID), mutate(func(fields []semreg.TypedField) []semreg.TypedField {
			unit := semreg.OpaqueID("unit.candela")
			quantity := *fields[i].Value.Quantity
			quantity.Unit = semreg.DefinitionID(unit)
			fields[i].Value.Quantity = &quantity
			return fields
		}), ""})
	}
	for _, tc := range cases {
		// The choice list has its own single argument check.
		detail := tc.detail
		if c.class == listsChoices && detail != "" {
			detail = "mode argument"
		}
		// An empty list is the kernel's form of a rule-only release, so only
		// the intent check can refuse it on a capability that declares one.
		if len(tc.fields) != 0 || c.op.Release == nil {
			refused(t, tc.name, c.validator.MatchConstraints(c.capability, tc.fields), detail)
		}
		c.admit(t, tc.fields, tc.name)
	}
}

// admit sends the arguments through a real publication and operation kernel.
// An empty refusal name expects one admission and one authority call.
func (c settingCase) admit(t *testing.T, arguments []semreg.TypedField, refusal string) {
	t.Helper()
	publication, err := semreg.NewPublicationKernel("asset:1", c.validator)
	if err != nil {
		t.Fatal(err)
	}
	kernel, err := operation.NewKernel(c.validator)
	if err != nil {
		t.Fatal(err)
	}
	service := semreg.ServiceInstance{InstanceID: "service:1", AssetID: "asset:1", Definition: c.op.Service, BindingID: "binding:1", SourceEpochID: "epoch:1", DriverGeneration: "1", Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1"}
	batch := semreg.PublicationBatch{
		Contract: semreg.ContractKernelV1, BatchID: "batch:1", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:1", DriverGeneration: "1", Sequence: "1", ExpectedSemanticRevision: "0", ObservedAt: settingTime("100"),
		SourceUpserts:     []semreg.SourceDescriptor{{SourceID: "source:1", SourceEpochID: "epoch:1", ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1", RegistryEvidence: settingEvidence(), StartedAt: settingTime("90"), State: semreg.SourceCurrent, Revision: "1"}},
		SourceRetirements: []semreg.SourceEpochID{}, BindingUpserts: []semreg.NativeBinding{{BindingID: "binding:1", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:1", DriverGeneration: "1", NativeResource: settingEvidence(), State: semreg.BindingCurrent, Revision: "1"}},
		IdentityLinkUpserts: []semreg.IdentityLink{{AssetID: "asset:1", BindingID: "binding:1", State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{settingEvidence()}, Revision: "1"}},
		FactUpserts:         []semreg.FactCandidate{}, FactWithdrawals: []semreg.CandidateID{}, ServiceUpserts: []semreg.ServiceInstance{service}, ServiceWithdrawals: []semreg.ServiceInstanceID{},
		CapabilityUpserts: []semreg.CapabilityInstance{c.capability}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{}, GenerationFences: []semreg.GenerationFence{},
	}
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	snapshot, _, err := publication.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "100"})
	if err != nil {
		t.Fatal(err)
	}
	// The effect names the requested value, or the observed request's value
	// where the arguments under test no longer carry one.
	expected := argumentValue(arguments, c.op.Argument.ID)
	if expected.Kind == "" {
		expected = argumentValue(c.request, c.op.Argument.ID)
	}
	intent := operation.Intent{
		Contract: operation.ContractOperationV1, IntentID: "intent:1", Kind: c.op.Ref, AssetID: "asset:1", Arguments: arguments,
		ExpectedEffect:           operation.ExpectedEffect{Rule: c.op.Effect, Fact: c.effectFact(t), Operator: semreg.PredicateEqual, Expected: expected},
		RequiredCapability:       operation.CapabilityRequirement{Pack: c.op.Capability.Pack, DefinitionID: c.op.Capability.ID, Versions: semreg.VersionRange{Minimum: c.op.Capability.Version, MaximumExclusive: "2.0.0"}},
		Authority:                settingEvidence(),
		Causal:                   semreg.CausalContext{Origin: semreg.OriginRef{OriginID: "origin:1", Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{settingEvidence()}}, CorrelationID: "correlation:1", MaxHops: 1, FirstSeenAt: settingTime("100"), ExpiresAt: settingTime("400"), Path: []semreg.TargetID{}},
		ExpectedSemanticRevision: snapshot.Revisions.Semantic, ExpectedCapabilityRevision: snapshot.Revisions.Capabilities, ExpectedCapabilityInstanceRevision: "1",
		ExpectedSourceEpochID: "epoch:1", ExpectedDriverGeneration: "1", Preconditions: []operation.Precondition{}, IdempotencyKey: "key:1", Deadline: settingTime("300"),
	}
	calls := 0
	_, err = kernel.Admit(snapshot, semreg.EvaluationContext{EvaluatedAt: settingTime("150"), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "150"}}, intent,
		operation.AuthorityResolverFunc(func(operation.Intent, operation.Route, semreg.EvaluationContext) error { calls++; return nil }))
	if refusal == "" {
		if err != nil || calls != 1 {
			t.Fatalf("kernel admission: %v, authority calls %d", err, calls)
		}
		return
	}
	var reason *semreg.Error
	if !errors.As(err, &reason) || reason.ID != semreg.InvalidValue || calls != 0 {
		t.Fatalf("%s: kernel admission %v, authority calls %d", refusal, err, calls)
	}
}

func (c settingCase) effectFact(t *testing.T) semreg.FactKey {
	t.Helper()
	metadata, ok := c.registry.Field(c.op.Argument)
	if !ok {
		t.Fatalf("no field %s", c.op.Argument.ID)
	}
	element, ok := c.catalog.PackEntry(c.op.Argument)
	if !ok || element.Fact == nil {
		t.Fatalf("no catalog fact %s", c.op.Argument.ID)
	}
	resource := "resource:1"
	dimensions := []semreg.Dimension{{ID: metadata.Dimension.ID, Value: semreg.Value{Kind: semreg.ValueText, Text: &resource}}}
	for _, ref := range element.Fact.Qualifiers {
		qualifier, ok := c.catalog.Entry(ref)
		if !ok || qualifier.Dimension == nil {
			t.Fatalf("no catalog dimension %s", ref.ID)
		}
		value := oneValue()
		switch qualifier.Dimension.ValueKind {
		case semreg.ValueText:
			value = semreg.Value{Kind: semreg.ValueText, Text: &resource}
		case semreg.ValueSymbol:
			token := strings.TrimPrefix(qualifier.Dimension.Symbols[0], string(ref.ID)+".")
			value = semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: ref.ID, Token: token, Known: true}}
		}
		dimensions = append(dimensions, semreg.Dimension{ID: ref.ID, Value: value})
	}
	sort.Slice(dimensions, func(i, j int) bool { return dimensions[i].ID < dimensions[j].ID })
	return semreg.FactKey{PackID: c.op.Ref.Pack.ID, PackVersion: c.op.Ref.Pack.Version, FactID: c.op.Argument.ID, Dimensions: dimensions}
}

// values returns every distinct sample that the pack accepts for the field, in
// a fixed order. A setting needs at least two.
func (c settingCase) values(t *testing.T, ref semreg.DefinitionRef) []semreg.Value {
	t.Helper()
	metadata, ok := c.registry.Field(ref)
	if !ok {
		t.Fatalf("no field %s", ref.ID)
	}
	var samples []semreg.Value
	switch metadata.ValueKind {
	case semreg.ValueQuantity:
		unit := semreg.DefinitionID("unit.one")
		if metadata.CanonicalUnit != nil {
			unit = metadata.CanonicalUnit.ID
		}
		numbers := []semreg.Decimal{{Coefficient: "0"}, {Coefficient: "1"}, {Coefficient: "5", Exponent10: -1}, {Coefficient: "8"}, {Coefficient: "3", Exponent10: 2}}
		for _, bound := range []semreg.FieldBoundMetadata{metadata.Minimum, metadata.Maximum} {
			if bound.Value != nil {
				numbers = append(numbers, *bound.Value)
			}
		}
		for _, number := range numbers {
			samples = append(samples, semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: number, Unit: unit}})
		}
	case semreg.ValueSymbol:
		for _, symbol := range metadata.Symbols {
			samples = append(samples, semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: ref.ID, Token: strings.TrimPrefix(symbol, string(ref.ID)+"."), Known: true}})
		}
		if len(metadata.Symbols) == 0 {
			for _, token := range []string{"first", "second"} {
				samples = append(samples, semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: ref.ID, Token: token, Known: true}})
			}
		}
	case semreg.ValueSymbols:
		tokens := []string{"first", "second"}
		if len(metadata.Symbols) != 0 {
			tokens = metadata.Symbols
		}
		for _, token := range tokens {
			samples = append(samples, semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{{Namespace: ref.ID, Token: strings.TrimPrefix(token, string(ref.ID)+"."), Known: true}}})
		}
	case semreg.ValueBoolean:
		no, yes := false, true
		samples = append(samples, semreg.Value{Kind: semreg.ValueBoolean, Boolean: &no}, semreg.Value{Kind: semreg.ValueBoolean, Boolean: &yes})
	case semreg.ValueText:
		first, second := "first", "second"
		samples = append(samples, semreg.Value{Kind: semreg.ValueText, Text: &first}, semreg.Value{Kind: semreg.ValueText, Text: &second})
	case semreg.ValueTime:
		first, second := settingTime("1000"), settingTime("2000")
		samples = append(samples, semreg.Value{Kind: semreg.ValueTime, Time: &first}, semreg.Value{Kind: semreg.ValueTime, Time: &second})
	default:
		t.Fatalf("no samples for %s of kind %s", ref.ID, metadata.ValueKind)
	}
	var values []semreg.Value
	for _, sample := range samples {
		if c.validator.ValidateField(ref, semreg.TypedField{ID: ref.ID, Value: sample}) != nil {
			continue
		}
		if slices.ContainsFunc(values, func(value semreg.Value) bool { return reflect.DeepEqual(value, sample) }) {
			continue
		}
		values = append(values, sample)
	}
	if len(values) < 2 {
		t.Fatalf("%s has %d sample values", ref.ID, len(values))
	}
	return values
}

// undeclared returns a valid field of the pack that the operation does not take.
func (c settingCase) undeclared(t *testing.T) semreg.TypedField {
	t.Helper()
	for _, field := range c.fields {
		if field.Ref == c.op.Argument || slices.Contains(c.op.Parameters, field.Ref) || field.ValueKind != semreg.ValueBoolean && field.ValueKind != semreg.ValueText {
			continue
		}
		return semreg.TypedField{ID: field.Ref.ID, Value: c.values(t, field.Ref)[0]}
	}
	t.Fatalf("%s: the pack has no other field", c.op.Ref.ID)
	return semreg.TypedField{}
}

// refused requires an invalid_value or bounds refusal. It tests for nil first,
// because semreg.ErrorIdentifier reports invalid_value for a nil error.
func refused(t *testing.T, name string, err error, detail string) {
	t.Helper()
	var reason *semreg.Error
	if !errors.As(err, &reason) {
		t.Fatalf("%s: admitted (%v)", name, err)
	}
	if reason.ID != semreg.InvalidValue || !strings.Contains(reason.Detail, detail) {
		t.Fatalf("%s: %s %q, want invalid_value %q", name, reason.ID, reason.Detail, detail)
	}
}

func argumentValue(fields []semreg.TypedField, id semreg.DefinitionID) semreg.Value {
	for _, field := range fields {
		if field.ID == id {
			return field.Value
		}
	}
	return semreg.Value{}
}

func sortFields(fields []semreg.TypedField) {
	sort.Slice(fields, func(i, j int) bool { return fields[i].ID < fields[j].ID })
}

func oneValue() semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "1"}, Unit: "unit.one"}}
}

func settingTime(ns string) semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: semreg.Int64(ns), ClockID: "clock.utc", UncertaintyNS: "0"}
}

func settingEvidence() semreg.EvidenceRef {
	return semreg.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: semreg.Digest("sha256:" + strings.Repeat("a", 64)), Contract: "test.evidence/v1", Access: semreg.EvidenceAccessPublic, Redaction: semreg.RedactionNone}
}
