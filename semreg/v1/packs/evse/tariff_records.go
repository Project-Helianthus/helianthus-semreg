package evse

import (
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

const (
	tariffOperation       semreg.DefinitionID = "evse.operation.change_vehicle_incentives"
	tariffIntervalsField  semreg.DefinitionID = coordinationPrefix + "tariff.interval_records"
	tariffTiersField      semreg.DefinitionID = coordinationPrefix + "tariff.tier_records"
	tariffBoundariesField semreg.DefinitionID = coordinationPrefix + "tariff.boundary_records"
	tariffIncentivesField semreg.DefinitionID = coordinationPrefix + "tariff.incentive_records"
)

var defaultTariffMember = semreg.Decimal{Coefficient: "1"}

type tariffInterval struct {
	start, end *semreg.Quantity
	tiers      map[semreg.Decimal]tariffTier
}

type tariffTier struct {
	boundaries map[semreg.Decimal]tariffBoundary
	incentives map[semreg.Decimal]semreg.TypedField
}

type tariffBoundary struct {
	kind         string
	lower, upper *semreg.Quantity
}

func parseTariffIntervals(records []semreg.FieldRecord) ([]tariffInterval, error) {
	intervals := make([]tariffInterval, 0, len(records))
	for _, record := range records {
		fields, err := selectedRecordFields(record, "tariff.slot_start", "tariff.slot_end", "tariff.tier_records")
		if err != nil {
			return nil, err
		}
		tiers := fields["tariff.tier_records"].Records
		if tiers == nil || len(*tiers) == 0 {
			return nil, fail(semreg.InvalidValue, "evse tariff interval tiers")
		}
		parsed, err := parseTariffTiers(*tiers)
		if err != nil {
			return nil, err
		}
		intervals = append(intervals, tariffInterval{
			start: fields["tariff.slot_start"].Quantity, end: fields["tariff.slot_end"].Quantity, tiers: parsed,
		})
	}
	if err := resolveTariffIntervals(intervals); err != nil {
		return nil, err
	}
	return intervals, nil
}

func selectedRecordFields(record semreg.FieldRecord, allowed ...string) (map[string]semreg.Value, error) {
	fields := make(map[string]semreg.Value, len(record))
	for _, field := range record {
		name := strings.TrimPrefix(string(field.ID), coordinationPrefix)
		if field.ID != coordinationField(name) || !contains(allowed, name) {
			return nil, fail(semreg.InvalidValue, "evse tariff record field")
		}
		spec, known := findField(field.ID)
		if !known || field.Value.Kind != spec.kind {
			return nil, fail(semreg.InvalidValue, "evse tariff record field kind")
		}
		if field.Value.Kind != semreg.ValueRecords {
			if err := (validator{}).ValidateField(definition(field.ID), field); err != nil {
				return nil, err
			}
		}
		fields[name] = field.Value
	}
	return fields, nil
}

func resolveTariffIntervals(intervals []tariffInterval) error {
	if len(intervals) == 1 && intervals[0].start == nil && intervals[0].end == nil {
		return nil
	}
	for i := range intervals {
		interval := &intervals[i]
		if interval.start == nil {
			return fail(semreg.InvalidValue, "evse tariff interval start")
		}
		if i+1 < len(intervals) {
			next := intervals[i+1].start
			if next == nil || (interval.end != nil && compare(interval.end.Number, next.Number) > 0) {
				return fail(semreg.InvalidValue, "evse overlapping tariff intervals")
			}
			if interval.end == nil {
				interval.end = next
			}
		}
		if interval.end == nil || compare(interval.start.Number, interval.end.Number) >= 0 {
			return fail(semreg.InvalidValue, "evse tariff interval end")
		}
	}
	return nil
}

func parseTariffTiers(records []semreg.FieldRecord) (map[semreg.Decimal]tariffTier, error) {
	tiers := make(map[semreg.Decimal]tariffTier, len(records))
	for _, record := range records {
		fields, err := selectedRecordFields(record, "key.tier", "tariff.boundary_records", "tariff.incentive_records")
		if err != nil {
			return nil, err
		}
		id, err := tariffMemberID(fields["key.tier"], len(records))
		if err != nil {
			return nil, err
		}
		if _, present := tiers[id]; present {
			return nil, fail(semreg.DuplicateKey, "evse tariff tier")
		}
		bounds, incentives := fields["tariff.boundary_records"].Records, fields["tariff.incentive_records"].Records
		if bounds == nil || len(*bounds) == 0 || incentives == nil || len(*incentives) == 0 {
			return nil, fail(semreg.InvalidValue, "evse tariff tier boundaries and incentives")
		}
		boundaries, err := parseTariffBoundaries(*bounds)
		if err != nil {
			return nil, err
		}
		values, err := parseTariffIncentives(*incentives)
		if err != nil {
			return nil, err
		}
		tiers[id] = tariffTier{boundaries: boundaries, incentives: values}
	}
	if err := resolveTariffBoundaries(tiers); err != nil {
		return nil, err
	}
	return tiers, nil
}

func tariffMemberID(value semreg.Value, count int) (semreg.Decimal, error) {
	if value.Quantity != nil {
		return value.Quantity.Number, nil
	}
	if count == 1 {
		return defaultTariffMember, nil
	}
	return semreg.Decimal{}, fail(semreg.InvalidValue, "evse ambiguous tariff member identity")
}

func parseTariffIncentives(records []semreg.FieldRecord) (map[semreg.Decimal]semreg.TypedField, error) {
	incentives := make(map[semreg.Decimal]semreg.TypedField, len(records))
	allowed := []string{"key.incentive", "tariff.absolute_cost", "tariff.absolute_cost_per_energy", "tariff.relative_cost", "tariff.renewable_ratio", "tariff.carbon_intensity"}
	for _, record := range records {
		fields, err := selectedRecordFields(record, allowed...)
		if err != nil {
			return nil, err
		}
		id, err := tariffMemberID(fields["key.incentive"], len(records))
		if err != nil {
			return nil, err
		}
		if _, present := incentives[id]; present {
			return nil, fail(semreg.DuplicateKey, "evse tariff incentive")
		}
		delete(fields, "key.incentive")
		if len(fields) != 1 {
			return nil, fail(semreg.InvalidValue, "evse tariff incentive value")
		}
		for name, value := range fields {
			if value.Quantity == nil {
				return nil, fail(semreg.InvalidValue, "evse tariff incentive quantity")
			}
			if value.Quantity.Unit == "unit.ratio" &&
				(compare(value.Quantity.Number, semreg.Decimal{Coefficient: "0"}) < 0 || compare(value.Quantity.Number, defaultTariffMember) > 0) {
				return nil, fail(semreg.BoundsExceeded, "evse tariff incentive ratio")
			}
			incentives[id] = semreg.TypedField{ID: coordinationField(name), Value: value}
		}
	}
	return incentives, nil
}
