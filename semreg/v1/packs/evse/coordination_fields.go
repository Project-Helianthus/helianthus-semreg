package evse

import semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

const coordinationPrefix = "evse.coordination."
const vehicleDimension semreg.DefinitionID = "evse.dimension.vehicle"

var coordinationFields = []struct {
	fieldSpec
	qualifiers []string
}{
	{fieldSpec{coordinationPrefix + "curve.duration", semreg.ValueQuantity, "unit.second", vehicleDimension, bound("0", 0), nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "curve.end", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "curve.maximum_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "curve.nominal_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{curveSlotCountMax, semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "curve.slot_present", semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{curveRecordsField, semreg.ValueRecords, "", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{curveRemovedSlotsField, semreg.ValueRecords, "", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "curve.slot_record", semreg.ValueText, "", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "curve.slots_present", semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "curve.start", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "curve.update_requested", semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "demand.end", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "demand.maximum_energy", semreg.ValueQuantity, "unit.joule", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "demand.minimum_energy", semreg.ValueQuantity, "unit.joule", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "demand.optimum_energy", semreg.ValueQuantity, "unit.joule", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "demand.start", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "key.boundary", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "key.incentive", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "key.series", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "key.series_slot", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "key.tariff", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{coordinationPrefix + "key.tier", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "key.time_slot", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "key.time_table", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff", "time_table"}},
	{fieldSpec{coordinationPrefix + "peer.counter", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"peer_role"}},
	{fieldSpec{coordinationPrefix + "peer.last_error_code", semreg.ValueText, "", vehicleDimension, nil, nil, nil}, []string{"peer_role"}},
	{fieldSpec{coordinationPrefix + "peer.operating_state", semreg.ValueSymbol, "", vehicleDimension, nil, nil, []string{"evse.coordination.peer.operating_state.failure", "evse.coordination.peer.operating_state.normal_operation"}}, []string{"peer_role"}},
	{fieldSpec{coordinationPrefix + "peer.timeout", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, bound("6", 1), nil}, []string{"peer_role"}},
	{fieldSpec{coordinationPrefix + "peer.timestamp", semreg.ValueTime, "", vehicleDimension, nil, nil, nil}, []string{"peer_role"}},
	{fieldSpec{coordinationPrefix + "plan.duration", semreg.ValueQuantity, "unit.second", vehicleDimension, bound("0", 0), nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "plan.end", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "plan.maximum_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "plan.minimum_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "plan.nominal_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "plan.slot_order", semreg.ValueQuantity, "unit.one", vehicleDimension, bound("0", 0), nil, nil}, []string{"series", "series_slot"}},
	{fieldSpec{coordinationPrefix + "plan.start", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"series"}},
	{fieldSpec{coordinationPrefix + "tariff.absolute_cost", semreg.ValueQuantity, "unit.currency", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.absolute_cost_per_energy", semreg.ValueQuantity, "unit.currency_per_joule", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.boundary_kind", semreg.ValueSymbol, "", vehicleDimension, nil, nil, []string{"evse.coordination.tariff.boundary_kind.count", "evse.coordination.tariff.boundary_kind.energy", "evse.coordination.tariff.boundary_kind.power"}}, []string{"boundary", "tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "tariff.carbon_intensity", semreg.ValueQuantity, "unit.kilogram_per_joule", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.currency", semreg.ValueText, "", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier"}},
	{fieldSpec{tariffIntervalsField, semreg.ValueRecords, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffTiersField, semreg.ValueRecords, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffBoundariesField, semreg.ValueRecords, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffIncentivesField, semreg.ValueRecords, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffSlotIDSupport, semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffSlotCount, semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffTierCount, semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffBoundaryCount, semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{tariffIncentiveCount, semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{coordinationPrefix + "tariff.description_present", semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{coordinationPrefix + "tariff.description_record", semreg.ValueText, "", vehicleDimension, nil, nil, nil}, []string{"boundary", "incentive", "tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "tariff.incentive_kind", semreg.ValueSymbol, "", vehicleDimension, nil, nil, []string{"evse.coordination.tariff.incentive_kind.absolute_cost", "evse.coordination.tariff.incentive_kind.carbon_intensity", "evse.coordination.tariff.incentive_kind.relative_cost", "evse.coordination.tariff.incentive_kind.renewable_ratio"}}, []string{"incentive", "tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "tariff.lower_count", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.lower_energy", semreg.ValueQuantity, "unit.joule", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.lower_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.relative_cost", semreg.ValueQuantity, "unit.ratio", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.renewable_ratio", semreg.ValueQuantity, "unit.ratio", vehicleDimension, nil, nil, nil}, []string{"incentive", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.slot_end", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"tariff", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.slot_start", semreg.ValueQuantity, "unit.second", vehicleDimension, nil, nil, nil}, []string{"tariff", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.tier_kind", semreg.ValueSymbol, "", vehicleDimension, nil, nil, []string{"evse.coordination.tariff.tier_kind.dynamic_cost", "evse.coordination.tariff.tier_kind.fixed_cost"}}, []string{"tariff", "tier"}},
	{fieldSpec{coordinationPrefix + "tariff.update_requested", semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{coordinationPrefix + "tariff.upper_count", semreg.ValueQuantity, "unit.one", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.upper_energy", semreg.ValueQuantity, "unit.joule", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.upper_power", semreg.ValueQuantity, "unit.watt", vehicleDimension, nil, nil, nil}, []string{"boundary", "tariff", "tier", "time_slot", "time_table"}},
	{fieldSpec{coordinationPrefix + "tariff.values_present", semreg.ValueBoolean, "", vehicleDimension, nil, nil, nil}, []string{"tariff"}},
	{fieldSpec{coordinationPrefix + "tariff.values_record", semreg.ValueText, "", vehicleDimension, nil, nil, nil}, []string{"boundary", "incentive", "tariff", "tier", "time_slot", "time_table"}},
}

var coordinationOperations = map[semreg.DefinitionID]coordinationSpec{
	"evse.operation.change_vehicle_incentives":         {"tariff.values_present", "tariff.values_record", "tariff", []string{"time_table", "time_slot", "tier", "boundary", "incentive"}, []string{"tariff.slot_start", "tariff.slot_end", "tariff.lower_power", "tariff.upper_power", "tariff.lower_energy", "tariff.upper_energy", "tariff.lower_count", "tariff.upper_count", "tariff.absolute_cost", "tariff.absolute_cost_per_energy", "tariff.relative_cost", "tariff.renewable_ratio", "tariff.carbon_intensity"}, nil},
	"evse.operation.change_vehicle_power_curve":        {"curve.slots_present", "curve.slot_record", "series", []string{"series_slot"}, []string{"curve.start", "curve.end", "curve.duration", "curve.maximum_power"}, []string{"curve.nominal_power", "curve.update_requested"}},
	"evse.operation.change_vehicle_tariff_description": {"tariff.description_present", "tariff.description_record", "tariff", []string{"tier", "boundary", "incentive"}, []string{"tariff.tier_kind", "tariff.boundary_kind", "tariff.incentive_kind", "tariff.currency"}, []string{"tariff.update_requested"}},
}

var coordinationReadCapabilities = []semreg.DefinitionID{
	"evse.capability.read.vehicle_charging_demand",
	"evse.capability.read.vehicle_charging_plan",
	"evse.capability.read.vehicle_incentives",
	"evse.capability.read.vehicle_power_curve",
	"evse.capability.read.vehicle_tariff_description",
}
