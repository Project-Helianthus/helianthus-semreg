package evse

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const coordinationDimensionPrefix = "evse.dimension.coordination_"

type coordinationSpec struct {
	presence, record, root   string
	selectors, patch, extras []string
}

func mergeCoordination() {
	for _, field := range coordinationFields {
		fields = append(fields, field.fieldSpec)
		for _, name := range field.qualifiers {
			id := coordinationDimension(name)
			fieldQualifiers[field.id] = append(fieldQualifiers[field.id], id)
			qualifierKinds[id] = semreg.ValueQuantity
		}
	}
	role := coordinationDimension("peer_role")
	qualifierKinds[role] = semreg.ValueSymbol
	qualifierSymbols[role] = []string{"cem", "energy_broker", "energy_guard"}
	for _, cap := range coordinationReadCapabilities {
		capabilities[cap] = capabilitySpec{service: "evse.service.vehicle"}
	}
	for id, spec := range coordinationOperations {
		suffix := strings.TrimPrefix(string(id), "evse.operation.")
		cap := semreg.DefinitionID("evse.capability." + suffix)
		capabilities[cap] = capabilitySpec{service: "evse.service.vehicle"}
		operations[id] = operationSpec{cap, coordinationField(spec.presence), semreg.DefinitionID("evse.effect." + suffix)}
		parameters := []semreg.DefinitionID{coordinationField("key." + spec.root)}
		for _, name := range spec.selectors {
			parameters = append(parameters, coordinationField("key."+name))
		}
		for _, name := range spec.patch {
			parameters = append(parameters, coordinationField(name))
		}
		switch id {
		case curveOperation:
			parameters = append(parameters, curveRecordsField, curveRemovedSlotsField)
		case tariffOperation:
			parameters = append(parameters, tariffIntervalsField)
		}
		sort.Slice(parameters, func(i, j int) bool { return parameters[i] < parameters[j] })
		operationParameters[id] = parameters
	}
}

func coordinationField(name string) semreg.DefinitionID {
	return semreg.DefinitionID(coordinationPrefix + name)
}

func coordinationDimension(name string) semreg.DefinitionID {
	return semreg.DefinitionID(coordinationDimensionPrefix + name)
}

func nonnegativeInteger(v semreg.Value) bool {
	return v.Kind == semreg.ValueQuantity && v.Quantity != nil &&
		v.Quantity.Number.Exponent10 >= 0 && !strings.HasPrefix(v.Quantity.Number.Coefficient, "-")
}

func (s coordinationSpec) validateArguments(v validator, id semreg.DefinitionID, fields []semreg.TypedField) error {
	if err := argumentsOK(v, id, coordinationField(s.presence), fields); err != nil {
		return err
	}
	args := coordinationValues(fields)
	if args["key."+s.root].Quantity == nil {
		return fail(semreg.InvalidValue, "evse coordination root selector")
	}
	if !*args[s.presence].Boolean {
		if s.deletesCurveSlot(args) && len(args) == 3 {
			return nil
		}
		if len(args) != 2 {
			return fail(semreg.InvalidValue, "evse coordination deletion arguments")
		}
		return nil
	}
	if id == curveOperation && args["curve.records"].Records != nil {
		count := 3
		if args["curve.removed_slots"].Records != nil {
			count++
		}
		if len(args) != count || len(*args["curve.records"].Records) == 0 {
			return fail(semreg.InvalidValue, "evse grouped curve arguments")
		}
		return validateCurvePatch(*args["curve.records"].Records)
	}
	if args["curve.removed_slots"].Records != nil {
		return fail(semreg.InvalidValue, "evse curve removal requires grouped patch")
	}
	if id == tariffOperation && args["tariff.interval_records"].Records != nil {
		if len(args) != 3 || len(*args["tariff.interval_records"].Records) == 0 {
			return fail(semreg.InvalidValue, "evse grouped tariff arguments")
		}
		return nil
	}
	for _, key := range s.selectors {
		if args["key."+key].Quantity == nil {
			return fail(semreg.InvalidValue, "evse coordination patch selector")
		}
	}
	switch s.presence {
	case "curve.slots_present":
		if args["curve.duration"].Quantity == nil || args["curve.maximum_power"].Quantity == nil {
			return fail(semreg.InvalidValue, "evse curve patch fields")
		}
		return orderedInterval(args["curve.start"], args["curve.end"])
	case "tariff.description_present":
		for _, name := range []string{"tariff.tier_kind", "tariff.boundary_kind", "tariff.incentive_kind"} {
			if args[name].Symbol == nil {
				return fail(semreg.InvalidValue, "evse tariff description fields")
			}
		}
		if args["tariff.currency"].Text != nil && args["tariff.incentive_kind"].Symbol.Token != "absolute_cost" {
			return fail(semreg.InvalidValue, "evse tariff currency")
		}
	case "tariff.values_present":
		if err := orderedInterval(args["tariff.slot_start"], args["tariff.slot_end"]); err != nil {
			return err
		}
		lower, upper, incentives := "", "", 0
		for _, name := range s.patch {
			value, ok := args[name]
			if !ok || name == "tariff.slot_start" || name == "tariff.slot_end" {
				continue
			}
			switch {
			case strings.HasPrefix(name, "tariff.lower_"):
				if lower != "" {
					return fail(semreg.InvalidValue, "evse tariff lower boundary")
				}
				lower = strings.TrimPrefix(name, "tariff.lower_")
			case strings.HasPrefix(name, "tariff.upper_"):
				if upper != "" {
					return fail(semreg.InvalidValue, "evse tariff upper boundary")
				}
				upper = strings.TrimPrefix(name, "tariff.upper_")
			default:
				incentives++
				if value.Quantity.Unit == "unit.ratio" && (compare(value.Quantity.Number, semreg.Decimal{Coefficient: "0"}) < 0 ||
					compare(value.Quantity.Number, semreg.Decimal{Coefficient: "1"}) > 0) {
					return fail(semreg.BoundsExceeded, "evse tariff incentive ratio")
				}
			}
		}
		if lower == "" || (upper != "" && upper != lower) || incentives != 1 {
			return fail(semreg.InvalidValue, "evse tariff boundary and incentive")
		}
	}
	return nil
}

func (s coordinationSpec) deletesCurveSlot(args map[string]semreg.Value) bool {
	return s.presence == "curve.slots_present" && !*args[s.presence].Boolean && args["key.series_slot"].Quantity != nil
}

func orderedInterval(start, end semreg.Value) error {
	if start.Quantity == nil || end.Quantity == nil || compare(start.Quantity.Number, end.Quantity.Number) >= 0 {
		return fail(semreg.InvalidValue, "evse coordination interval")
	}
	return nil
}

func coordinationValues(fields []semreg.TypedField) map[string]semreg.Value {
	values := make(map[string]semreg.Value, len(fields))
	for _, field := range fields {
		values[strings.TrimPrefix(string(field.ID), coordinationPrefix)] = field.Value
	}
	return values
}

func vehicleKey(id string, vehicle semreg.ResourceID, selectors []string, args map[string]semreg.Value) semreg.FactKey {
	resource := string(vehicle)
	dimensions := []semreg.Dimension{{ID: vehicleDimension, Value: semreg.Value{Kind: semreg.ValueText, Text: &resource}}}
	for _, name := range selectors {
		dimensions = append(dimensions, semreg.Dimension{ID: coordinationDimension(name), Value: args["key."+name]})
	}
	sort.Slice(dimensions, func(i, j int) bool { return dimensions[i].ID < dimensions[j].ID })
	return semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: coordinationField(id), Dimensions: dimensions}
}

// CoordinationEffects derives the setting key and single checked effect for a vehicle intent.
func CoordinationEffects(ref semreg.DefinitionRef, vehicle semreg.ResourceID, arguments []semreg.TypedField) (semreg.FactKey, operation.ExpectedEffect, error) {
	spec, ok := coordinationOperations[ref.ID]
	if !ok || ref != definition(ref.ID) {
		return semreg.FactKey{}, operation.ExpectedEffect{}, fail(semreg.DefinitionOwnerMissing, "evse coordination operation")
	}
	if err := vehicle.Validate(); err != nil {
		return semreg.FactKey{}, operation.ExpectedEffect{}, err
	}
	if err := spec.validateArguments(validator{}, ref.ID, arguments); err != nil {
		return semreg.FactKey{}, operation.ExpectedEffect{}, err
	}
	args := coordinationValues(arguments)
	root := []string{spec.root}
	setting := vehicleKey(spec.presence, vehicle, root, args)
	effect := operation.ExpectedEffect{
		Rule: definition(operations[ref.ID].effect), Fact: setting, Operator: semreg.PredicateEqual, Expected: args[spec.presence],
	}
	if spec.deletesCurveSlot(args) {
		effect.Fact = vehicleKey("curve.slot_present", vehicle, append(root, spec.selectors...), args)
	}
	if group, present := args["curve.records"]; present {
		effect.Fact = vehicleKey("curve.records", vehicle, root, args)
		effect.Operator, effect.Expected = semreg.PredicateContains, group
		if removals := args["curve.removed_slots"].Records; removals != nil {
			records := compoundCurveExpected(*group.Records, *removals)
			effect.Expected.Records = &records
		}
		return setting, effect, effect.Validate()
	}
	if group, present := args["tariff.interval_records"]; present {
		effect.Fact = vehicleKey("tariff.interval_records", vehicle, root, args)
		effect.Expected = group
		return setting, effect, effect.Validate()
	}
	if *args[spec.presence].Boolean {
		effect.Fact = vehicleKey(spec.record, vehicle, append(root, spec.selectors...), args)
		effect.Operator = semreg.PredicateContains
		record := coordinationRecord{}
		for _, field := range spec.patch {
			if value, present := args[field]; present {
				record[field] = value
			}
		}
		raw, err := semreg.CanonicalJSON(record)
		if err != nil {
			return semreg.FactKey{}, operation.ExpectedEffect{}, err
		}
		text := string(raw)
		effect.Expected = semreg.Value{Kind: semreg.ValueText, Text: &text}
	}
	return setting, effect, effect.Validate()
}

type coordinationRecord map[string]semreg.Value

func (r coordinationRecord) Validate() error {
	for _, v := range r {
		if err := v.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (s coordinationSpec) decodeRecord(value semreg.Value) (coordinationRecord, error) {
	var members map[string]json.RawMessage
	if value.Text == nil || json.Unmarshal([]byte(*value.Text), &members) != nil || members == nil {
		return nil, fail(semreg.InvalidValue, "evse coordination record object")
	}
	record := make(coordinationRecord, len(members))
	for field, raw := range members {
		if !contains(s.patch, field) && !contains(s.extras, field) {
			return nil, fail(semreg.InvalidValue, "evse coordination record member")
		}
		val, err := semreg.DecodeValue(raw)
		if err != nil {
			return nil, err
		}
		if err := (validator{}).ValidateField(definition(coordinationField(field)), semreg.TypedField{ID: coordinationField(field), Value: val}); err != nil {
			return nil, err
		}
		record[field] = val
	}
	canonical, err := semreg.CanonicalJSON(record)
	if err != nil || string(canonical) != *value.Text {
		return nil, fail(semreg.InvalidValue, "evse noncanonical coordination record")
	}
	return record, nil
}

func compareRecord(observed *semreg.Value, expected semreg.Value) operation.ReadbackRelation {
	// ValidateFact and ValidateIntent have already checked both canonical objects.
	var actual, requested coordinationRecord
	if json.Unmarshal([]byte(*observed.Text), &actual) != nil || json.Unmarshal([]byte(*expected.Text), &requested) != nil {
		return operation.ReadbackInconclusive
	}
	same := true
	for key, wanted := range requested {
		got, ok := actual[key]
		if !ok {
			return operation.ReadbackInconclusive
		}
		same = same && reflect.DeepEqual(got, wanted)
	}
	if !same {
		return operation.ReadbackContradicts
	}
	return operation.ReadbackConfirms
}
