package evse

import (
	"reflect"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const (
	tariffCapability     semreg.DefinitionID = "evse.capability.change_vehicle_incentives"
	tariffSlotIDSupport  semreg.DefinitionID = coordinationPrefix + "tariff.slot_ids_supported"
	tariffSlotCount      semreg.DefinitionID = coordinationPrefix + "tariff.slot_count_max"
	tariffTierCount      semreg.DefinitionID = coordinationPrefix + "tariff.max_tiers_per_tariff"
	tariffBoundaryCount  semreg.DefinitionID = coordinationPrefix + "tariff.max_boundaries_per_tier"
	tariffIncentiveCount semreg.DefinitionID = coordinationPrefix + "tariff.max_incentives_per_tier"
)

func tariffCountField(id semreg.DefinitionID) bool {
	switch id {
	case tariffSlotCount, tariffTierCount, tariffBoundaryCount, tariffIncentiveCount:
		return true
	default:
		return false
	}
}

func validateTariffConstraints(v validator, constraints []semreg.TypedField) error {
	for _, field := range constraints {
		if field.ID != tariffSlotIDSupport && !tariffCountField(field.ID) {
			return fail(semreg.InvalidValue, "evse tariff constraint")
		}
		if err := v.ValidateField(definition(field.ID), field); err != nil {
			return err
		}
	}
	return nil
}

func withinTariffLimits(capability semreg.CapabilityInstance, arguments []semreg.TypedField) error {
	group, grouped := argumentField(tariffIntervalsField, arguments)
	if !grouped {
		return nil
	}
	if support, found := argumentField(tariffSlotIDSupport, capability.Constraints); found && *support.Value.Boolean {
		return fail(semreg.InvalidValue, "evse tariff requires identified slots")
	}
	intervals, err := parseTariffIntervals(*group.Value.Records)
	if err != nil {
		return err
	}
	if !fitsTariffLimit(len(intervals), tariffSlotCount, capability.Constraints) {
		return fail(semreg.BoundsExceeded, "evse advertised tariff slot count")
	}
	tierIDs := make(map[semreg.Decimal]struct{})
	for _, interval := range intervals {
		for id, tier := range interval.tiers {
			tierIDs[id] = struct{}{}
			if !fitsTariffLimit(len(tier.boundaries), tariffBoundaryCount, capability.Constraints) ||
				!fitsTariffLimit(len(tier.incentives), tariffIncentiveCount, capability.Constraints) {
				return fail(semreg.BoundsExceeded, "evse advertised tariff tier member count")
			}
		}
	}
	if !fitsTariffLimit(len(tierIDs), tariffTierCount, capability.Constraints) {
		return fail(semreg.BoundsExceeded, "evse advertised tariff tier count")
	}
	return nil
}

func fitsTariffLimit(count int, id semreg.DefinitionID, constraints []semreg.TypedField) bool {
	limit, found := argumentField(id, constraints)
	return !found || fitsAdvertisedCount(count, limit.Value.Quantity)
}

func compareTariffIntervals(observed, expected []semreg.FieldRecord) operation.ReadbackRelation {
	actual, actualErr := parseTariffIntervals(observed)
	want, wantErr := parseTariffIntervals(expected)
	if actualErr != nil || wantErr != nil {
		return operation.ReadbackInconclusive
	}
	if !reflect.DeepEqual(actual, want) {
		return operation.ReadbackContradicts
	}
	return operation.ReadbackConfirms
}
