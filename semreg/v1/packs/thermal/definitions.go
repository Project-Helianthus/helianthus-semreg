// Package thermal implements the accepted thermal/HVAC capability pack.
package thermal

import (
	"slices"
	"sort"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

const (
	packID      semreg.DefinitionID    = "helianthus.pack.thermal"
	packVersion semreg.SemanticVersion = "1.0.0"
)

var pack = semreg.PackRef{ID: packID, Version: packVersion}

type decimalBound struct {
	coefficient string
	exponent10  int32
}

func (b decimalBound) decimal() semreg.Decimal {
	return semreg.Decimal{Coefficient: b.coefficient, Exponent10: b.exponent10}
}
func bound(coefficient string, exponent10 int32) *decimalBound {
	return &decimalBound{coefficient, exponent10}
}

// fieldSpec is one thermal field. dimension is the field's only fact
// dimension: the resource dimension of its subject.
type fieldSpec struct {
	id               semreg.DefinitionID
	kind             semreg.ValueKind
	unit, dimension  semreg.DefinitionID
	minimum, maximum *decimalBound
	symbols          []string
}

// The canonical units are SI: kelvin for temperatures, a 0 to 1 ratio for
// dimensionless quantities, cubic metre per second, pascal, reciprocal second,
// watt and joule.
const (
	kelvin               semreg.DefinitionID = "unit.kelvin"
	ratio                semreg.DefinitionID = "unit.ratio"
	cubicMetrePerSecond  semreg.DefinitionID = "unit.cubic_metre_per_second"
	pascal               semreg.DefinitionID = "unit.pascal"
	reciprocalSecond     semreg.DefinitionID = "unit.reciprocal_second"
	watt                 semreg.DefinitionID = "unit.watt"
	joule                semreg.DefinitionID = "unit.joule"
	systemDimension      semreg.DefinitionID = "thermal.dimension.system"
	zoneDimension        semreg.DefinitionID = "thermal.dimension.zone"
	circuitDimension     semreg.DefinitionID = "thermal.dimension.circuit"
	dhwDimension         semreg.DefinitionID = "thermal.dimension.dhw"
	ventilationDimension semreg.DefinitionID = "thermal.dimension.ventilation"
	generatorDimension   semreg.DefinitionID = "thermal.dimension.heat_generator"
	storeDimension       semreg.DefinitionID = "thermal.dimension.thermal_store"
	terminalDimension    semreg.DefinitionID = "thermal.dimension.terminal_unit"
	refrigerantDimension semreg.DefinitionID = "thermal.dimension.refrigerant_circuit"
	compressorDimension  semreg.DefinitionID = "thermal.dimension.compressor"
	pumpDimension        semreg.DefinitionID = "thermal.dimension.pump"
)

const (
	roomDimension                   semreg.DefinitionID = "thermal.dimension.room"
	heatingSetpointDimension        semreg.DefinitionID = "thermal.dimension.heating_setpoint"
	directRoomSetpointCapability    semreg.DefinitionID = "thermal.room.capability_set_temperature"
	directRoomSetpointOperation     semreg.DefinitionID = "thermal.room.operation_set_temperature"
	directRoomSetpointValue         semreg.DefinitionID = "thermal.room.setpoint_temperature_setpoint"
	heatingSetpointValue            semreg.DefinitionID = "thermal.room.setpoint_heating_value"
	heatingSetpointMinimum          semreg.DefinitionID = "thermal.room.setpoint_heating_minimum"
	heatingSetpointMaximum          semreg.DefinitionID = "thermal.room.setpoint_heating_maximum"
	heatingSetpointStep             semreg.DefinitionID = "thermal.room.setpoint_heating_step"
	heatingSetpointModes            semreg.DefinitionID = "thermal.room.setpoint_heating_modes"
	heatingSetpointRelationComplete semreg.DefinitionID = "thermal.room.setpoint_heating_relation_complete"
	heatingSetpointSelector         semreg.DefinitionID = "thermal.room.key_heating_setpoint"
	heatingSetpointCapability       semreg.DefinitionID = "thermal.room.capability_set_heating_setpoint"
	heatingSetpointOperation        semreg.DefinitionID = "thermal.room.operation_set_heating_setpoint"
	heatingSetpointEffect           semreg.DefinitionID = "thermal.room.effect_set_heating_setpoint"
	dhwSetpointDimension            semreg.DefinitionID = "thermal.dimension.dhw_setpoint"
	dhwSetpointValue                semreg.DefinitionID = "thermal.dhw.setpoint_temperature_value"
	dhwSetpointMinimum              semreg.DefinitionID = "thermal.dhw.setpoint_temperature_minimum"
	dhwSetpointMaximum              semreg.DefinitionID = "thermal.dhw.setpoint_temperature_maximum"
	dhwSetpointStep                 semreg.DefinitionID = "thermal.dhw.setpoint_temperature_step"
	dhwSetpointModes                semreg.DefinitionID = "thermal.dhw.setpoint_temperature_modes"
	dhwSetpointRelationComplete     semreg.DefinitionID = "thermal.dhw.setpoint_temperature_relation_complete"
	dhwSetpointSelector             semreg.DefinitionID = "thermal.dhw.key_temperature_setpoint"
	dhwSetpointCapability           semreg.DefinitionID = "thermal.dhw.capability_set_temperature_setpoint"
	dhwSetpointOperation            semreg.DefinitionID = "thermal.dhw.operation_set_temperature_setpoint"
	dhwSetpointEffect               semreg.DefinitionID = "thermal.dhw.effect_set_temperature_setpoint"
	coolingSetpointDimension        semreg.DefinitionID = "thermal.dimension.cooling_setpoint"
	coolingSetpointValue            semreg.DefinitionID = "thermal.room.setpoint_cooling_value"
	coolingSetpointMinimum          semreg.DefinitionID = "thermal.room.setpoint_cooling_minimum"
	coolingSetpointMaximum          semreg.DefinitionID = "thermal.room.setpoint_cooling_maximum"
	coolingSetpointStep             semreg.DefinitionID = "thermal.room.setpoint_cooling_step"
	coolingSetpointModes            semreg.DefinitionID = "thermal.room.setpoint_cooling_modes"
	coolingSetpointRelationComplete semreg.DefinitionID = "thermal.room.setpoint_cooling_relation_complete"
	coolingSetpointSelector         semreg.DefinitionID = "thermal.room.key_cooling_setpoint"
	coolingSetpointCapability       semreg.DefinitionID = "thermal.room.capability_set_cooling_setpoint"
	coolingSetpointOperation        semreg.DefinitionID = "thermal.room.operation_set_cooling_setpoint"
	coolingSetpointEffect           semreg.DefinitionID = "thermal.room.effect_set_cooling_setpoint"
)

// Temperature bounds in kelvin: 173.15 to 473.15 for a measurement and 223.15
// to 423.15 for a setpoint.
var (
	temperatureMinimum, temperatureMaximum = bound("17315", -2), bound("47315", -2)
	setpointMinimum, setpointMaximum       = bound("22315", -2), bound("42315", -2)
)

var fields = []fieldSpec{
	{heatingSetpointValue, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{heatingSetpointMinimum, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{heatingSetpointMaximum, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{heatingSetpointStep, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{heatingSetpointModes, semreg.ValueSymbols, "", roomDimension, nil, nil, []string{
		"thermal.room.setpoint_heating_modes.auto",
		"thermal.room.setpoint_heating_modes.eco",
		"thermal.room.setpoint_heating_modes.off",
		"thermal.room.setpoint_heating_modes.on",
	}},
	{heatingSetpointRelationComplete, semreg.ValueBoolean, "", roomDimension, nil, nil, nil},
	{heatingSetpointSelector, semreg.ValueQuantity, "unit.one", roomDimension, nil, nil, nil},
	{dhwSetpointValue, semreg.ValueQuantity, kelvin, dhwDimension, nil, nil, nil},
	{dhwSetpointMinimum, semreg.ValueQuantity, kelvin, dhwDimension, nil, nil, nil},
	{dhwSetpointMaximum, semreg.ValueQuantity, kelvin, dhwDimension, nil, nil, nil},
	{dhwSetpointStep, semreg.ValueQuantity, kelvin, dhwDimension, nil, nil, nil},
	{dhwSetpointModes, semreg.ValueSymbols, "", dhwDimension, nil, nil, []string{
		"thermal.dhw.setpoint_temperature_modes.auto",
		"thermal.dhw.setpoint_temperature_modes.eco",
		"thermal.dhw.setpoint_temperature_modes.off",
		"thermal.dhw.setpoint_temperature_modes.on",
	}},
	{dhwSetpointRelationComplete, semreg.ValueBoolean, "", dhwDimension, nil, nil, nil},
	{dhwSetpointSelector, semreg.ValueQuantity, "unit.one", dhwDimension, nil, nil, nil},
	{coolingSetpointValue, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{coolingSetpointMinimum, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{coolingSetpointMaximum, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{coolingSetpointStep, semreg.ValueQuantity, kelvin, roomDimension, nil, nil, nil},
	{coolingSetpointModes, semreg.ValueSymbols, "", roomDimension, nil, nil, []string{
		"thermal.room.setpoint_cooling_modes.auto",
		"thermal.room.setpoint_cooling_modes.eco",
		"thermal.room.setpoint_cooling_modes.off",
		"thermal.room.setpoint_cooling_modes.on",
	}},
	{coolingSetpointRelationComplete, semreg.ValueBoolean, "", roomDimension, nil, nil, nil},
	{coolingSetpointSelector, semreg.ValueQuantity, "unit.one", roomDimension, nil, nil, nil},
	{"thermal.dhw.one_time_overrun", semreg.ValueSymbol, "", dhwDimension, nil, nil, []string{"thermal.dhw.one_time_overrun.active", "thermal.dhw.one_time_overrun.finished", "thermal.dhw.one_time_overrun.inactive", "thermal.dhw.one_time_overrun.running"}},
	{"thermal.room.mode_zone_supported", semreg.ValueSymbols, "", "thermal.dimension.room", nil, nil, []string{"thermal.room.mode_zone_supported.auto", "thermal.room.mode_zone_supported.eco", "thermal.room.mode_zone_supported.off", "thermal.room.mode_zone_supported.on"}},
	{"thermal.room.mode_zone_cooling_supported", semreg.ValueSymbols, "", "thermal.dimension.room", nil, nil, []string{"thermal.room.mode_zone_cooling_supported.auto", "thermal.room.mode_zone_cooling_supported.eco", "thermal.room.mode_zone_cooling_supported.off", "thermal.room.mode_zone_cooling_supported.on"}},
	{"thermal.action.state", semreg.ValueSymbol, "", systemDimension, nil, nil, []string{"thermal.action.state.cooling", "thermal.action.state.dhw", "thermal.action.state.heating", "thermal.action.state.idle", "thermal.action.state.ventilating"}},
	{"thermal.demand.level", semreg.ValueQuantity, ratio, ventilationDimension, bound("0", 0), bound("1", 0), nil},
	{"thermal.energy.heat_output", semreg.ValueQuantity, joule, generatorDimension, bound("0", 0), bound("36", 17), nil},
	{"thermal.measurement.air_temperature", semreg.ValueQuantity, kelvin, zoneDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.circuit_flow_temperature", semreg.ValueQuantity, kelvin, circuitDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.compressor_speed", semreg.ValueQuantity, reciprocalSecond, compressorDimension, bound("0", 0), bound("1", 3), nil},
	{"thermal.measurement.dhw_temperature", semreg.ValueQuantity, kelvin, dhwDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.flow_rate", semreg.ValueQuantity, cubicMetrePerSecond, circuitDimension, bound("0", 0), bound("2", -1), nil},
	{"thermal.measurement.heat_generator_flow_temperature", semreg.ValueQuantity, kelvin, generatorDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.heat_generator_return_temperature", semreg.ValueQuantity, kelvin, generatorDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.humidity", semreg.ValueQuantity, ratio, zoneDimension, bound("0", 0), bound("1", 0), nil},
	{"thermal.measurement.outdoor_air_temperature", semreg.ValueQuantity, kelvin, systemDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.pump_speed", semreg.ValueQuantity, reciprocalSecond, pumpDimension, bound("0", 0), bound("1", 3), nil},
	{"thermal.measurement.refrigerant_condensing_temperature", semreg.ValueQuantity, kelvin, refrigerantDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.refrigerant_evaporating_temperature", semreg.ValueQuantity, kelvin, refrigerantDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.refrigerant_high_side_pressure", semreg.ValueQuantity, pascal, refrigerantDimension, bound("0", 0), bound("1", 8), nil},
	{"thermal.measurement.refrigerant_low_side_pressure", semreg.ValueQuantity, pascal, refrigerantDimension, bound("0", 0), bound("1", 8), nil},
	{"thermal.measurement.store_temperature", semreg.ValueQuantity, kelvin, storeDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.system_flow_temperature", semreg.ValueQuantity, kelvin, systemDimension, temperatureMinimum, temperatureMaximum, nil},
	{"thermal.measurement.thermal_power", semreg.ValueQuantity, watt, generatorDimension, bound("-1", 6), bound("1", 6), nil},
	{"thermal.measurement.valve_position", semreg.ValueQuantity, ratio, terminalDimension, bound("0", 0), bound("1", 0), nil},
	{"thermal.measurement.water_pressure", semreg.ValueQuantity, pascal, generatorDimension, bound("-101325", 0), bound("1", 7), nil},
	{"thermal.mode.system", semreg.ValueSymbol, "", systemDimension, nil, nil, []string{"thermal.mode.system.auto", "thermal.mode.system.cool", "thermal.mode.system.dry", "thermal.mode.system.emergency_heat", "thermal.mode.system.fan_only", "thermal.mode.system.heat", "thermal.mode.system.off", "thermal.mode.system.precooling", "thermal.mode.system.sleep"}},
	{"thermal.mode.terminal_unit", semreg.ValueSymbol, "", terminalDimension, nil, nil, []string{"thermal.mode.terminal_unit.auto", "thermal.mode.terminal_unit.cool", "thermal.mode.terminal_unit.dry", "thermal.mode.terminal_unit.fan_only", "thermal.mode.terminal_unit.heat", "thermal.mode.terminal_unit.off"}},
	{"thermal.mode.zone", semreg.ValueSymbol, "", zoneDimension, nil, nil, []string{"thermal.mode.zone.auto", "thermal.mode.zone.comfort", "thermal.mode.zone.eco", "thermal.mode.zone.off"}},
	overrun("thermal.overrun.hvac_system_off"),
	overrun("thermal.overrun.one_day_at_home"),
	overrun("thermal.overrun.one_day_away"),
	overrun("thermal.overrun.one_time_dhw"),
	overrun("thermal.overrun.one_time_ventilation"),
	overrun("thermal.overrun.party"),
	overrun("thermal.overrun.sg_ready_condition_1"),
	overrun("thermal.overrun.sg_ready_condition_3"),
	overrun("thermal.overrun.sg_ready_condition_4"),
	overrun("thermal.overrun.valve_kick"),
	{"thermal.setpoint.dhw_temperature_setpoint", semreg.ValueQuantity, kelvin, dhwDimension, setpointMinimum, setpointMaximum, nil},
	{"thermal.setpoint.occupied_cooling", semreg.ValueQuantity, kelvin, zoneDimension, setpointMinimum, setpointMaximum, nil},
	{"thermal.setpoint.occupied_heating", semreg.ValueQuantity, kelvin, zoneDimension, setpointMinimum, setpointMaximum, nil},
	{"thermal.setpoint.temperature_setpoint", semreg.ValueQuantity, kelvin, zoneDimension, setpointMinimum, setpointMaximum, nil},
	{"thermal.setpoint.unoccupied_cooling", semreg.ValueQuantity, kelvin, zoneDimension, setpointMinimum, setpointMaximum, nil},
	{"thermal.setpoint.unoccupied_heating", semreg.ValueQuantity, kelvin, zoneDimension, setpointMinimum, setpointMaximum, nil},
	{"thermal.status.fault", semreg.ValueSymbol, "", systemDimension, nil, nil, []string{"thermal.status.fault.clear", "thermal.status.fault.present"}},
	{"thermal.status.heat_generator_fault", semreg.ValueSymbol, "", generatorDimension, nil, nil, []string{"thermal.status.heat_generator_fault.clear", "thermal.status.heat_generator_fault.present"}},
	{"thermal.status.heat_generator_operation", semreg.ValueSymbol, "", generatorDimension, nil, nil, []string{"thermal.status.heat_generator_operation.active", "thermal.status.heat_generator_operation.idle"}},
	{"thermal.status.maintenance", semreg.ValueSymbol, "", systemDimension, nil, nil, []string{"thermal.status.maintenance.clear", "thermal.status.maintenance.due"}},
	{"thermal.status.operation", semreg.ValueSymbol, "", systemDimension, nil, nil, []string{"thermal.status.operation.active", "thermal.status.operation.idle"}},
	{"thermal.status.terminal_unit_fault", semreg.ValueSymbol, "", terminalDimension, nil, nil, []string{"thermal.status.terminal_unit_fault.clear", "thermal.status.terminal_unit_fault.present"}},
	{"thermal.status.terminal_unit_operation", semreg.ValueSymbol, "", terminalDimension, nil, nil, []string{"thermal.status.terminal_unit_operation.active", "thermal.status.terminal_unit_operation.idle"}},
}

// overrun is the status field of one overrun type on the system dimension.
// Its four statuses are active, finished, inactive and running.
func overrun(id semreg.DefinitionID) fieldSpec {
	prefix := string(id) + "."
	return fieldSpec{id, semreg.ValueSymbol, "", systemDimension, nil, nil, []string{prefix + "active", prefix + "finished", prefix + "inactive", prefix + "running"}}
}

// dimensions are the eleven resource dimensions; each value names one
// resource.
var dimensions = map[semreg.DefinitionID]semreg.ValueKind{
	systemDimension: semreg.ValueText, zoneDimension: semreg.ValueText,
	circuitDimension: semreg.ValueText, dhwDimension: semreg.ValueText,
	ventilationDimension: semreg.ValueText, generatorDimension: semreg.ValueText,
	storeDimension: semreg.ValueText, terminalDimension: semreg.ValueText,
	refrigerantDimension: semreg.ValueText, compressorDimension: semreg.ValueText,
	pumpDimension: semreg.ValueText,
}
var services = map[semreg.DefinitionID]semreg.DefinitionID{
	"thermal.service.system": systemDimension, "thermal.service.zone": zoneDimension,
	"thermal.service.circuit": circuitDimension, "thermal.service.dhw": dhwDimension,
	"thermal.service.ventilation": ventilationDimension, "thermal.service.heat_generator": generatorDimension,
	"thermal.service.thermal_store": storeDimension, "thermal.service.terminal_unit": terminalDimension,
	"thermal.service.refrigerant_circuit": refrigerantDimension, "thermal.service.compressor": compressorDimension,
	"thermal.service.pump": pumpDimension,
}

type capabilitySpec struct {
	service     semreg.DefinitionID
	constraints []semreg.DefinitionID
}

var capabilities = map[semreg.DefinitionID]capabilitySpec{
	heatingSetpointCapability:        {"thermal.service.room", []semreg.DefinitionID{heatingSetpointValue}},
	dhwSetpointCapability:            {"thermal.service.dhw", []semreg.DefinitionID{dhwSetpointValue}},
	coolingSetpointCapability:        {"thermal.service.room", []semreg.DefinitionID{coolingSetpointValue}},
	"thermal.capability.read.system": {"thermal.service.system", nil}, "thermal.capability.read.zone": {"thermal.service.zone", nil},
	"thermal.capability.read.circuit": {"thermal.service.circuit", nil}, "thermal.capability.read.dhw": {"thermal.service.dhw", nil},
	"thermal.capability.read.ventilation":         {"thermal.service.ventilation", nil},
	"thermal.capability.read.heat_generator":      {"thermal.service.heat_generator", nil},
	"thermal.capability.read.thermal_store":       {"thermal.service.thermal_store", nil},
	"thermal.capability.read.terminal_unit":       {"thermal.service.terminal_unit", nil},
	"thermal.capability.read.refrigerant_circuit": {"thermal.service.refrigerant_circuit", nil},
	"thermal.capability.read.compressor":          {"thermal.service.compressor", nil},
	"thermal.capability.read.pump":                {"thermal.service.pump", nil},
	"thermal.capability.set_temperature":          {"thermal.service.zone", []semreg.DefinitionID{"thermal.setpoint.temperature_setpoint"}},
	"thermal.capability.set_mode":                 {"thermal.service.system", []semreg.DefinitionID{"thermal.mode.system"}},
}

type operationSpec struct{ capability, argument, effect semreg.DefinitionID }

var operations = map[semreg.DefinitionID]operationSpec{
	heatingSetpointOperation:            {heatingSetpointCapability, heatingSetpointValue, heatingSetpointEffect},
	dhwSetpointOperation:                {dhwSetpointCapability, dhwSetpointValue, dhwSetpointEffect},
	coolingSetpointOperation:            {coolingSetpointCapability, coolingSetpointValue, coolingSetpointEffect},
	"thermal.operation.set_temperature": {"thermal.capability.set_temperature", "thermal.setpoint.temperature_setpoint", "thermal.effect.set_temperature"},
	"thermal.operation.set_mode":        {"thermal.capability.set_mode", "thermal.mode.system", "thermal.effect.set_mode"},
}

func definition(id semreg.DefinitionID) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: pack, ID: id, Version: packVersion}
}
func sortedRefs[V any](table map[semreg.DefinitionID]V) []semreg.DefinitionRef {
	ids := make([]semreg.DefinitionID, 0, len(table))
	for id := range table {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	refs := make([]semreg.DefinitionRef, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, definition(id))
	}
	return refs
}
func index() semreg.DefinitionIndex {
	result := semreg.DefinitionIndex{Pack: pack, Services: sortedRefs(services), Capabilities: sortedRefs(capabilities), Operations: sortedRefs(operations)}
	ids := make([]semreg.DefinitionID, 0, len(fields))
	for _, spec := range fields {
		ids = append(ids, spec.id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		result.Fields = append(result.Fields, definition(id))
	}
	effects := map[semreg.DefinitionID]struct{}{}
	for _, spec := range operations {
		effects[spec.effect] = struct{}{}
	}
	result.EffectRules = sortedRefs(effects)
	if len(unionEvents) > 0 {
		events := append([]semreg.DefinitionID(nil), unionEvents...)
		sort.Slice(events, func(i, j int) bool { return events[i] < events[j] })
		for _, id := range events {
			result.Events = append(result.Events, definition(id))
		}
	}
	return result
}

// Metadata returns a fresh description derived from the validator's private
// field, service, capability, and operation tables.
func Metadata() semreg.PackMetadata {
	metadata := semreg.PackMetadata{Pack: pack}
	units := map[semreg.DefinitionID]struct{}{}
	for _, spec := range fields {
		field := semreg.FieldMetadata{Ref: definition(spec.id), Dimension: definition(spec.dimension), ValueKind: spec.kind}
		if spec.unit != "" {
			unit := definition(spec.unit)
			field.CanonicalUnit, units[spec.unit] = &unit, struct{}{}
		}
		field.Symbols = slices.Clone(spec.symbols)
		if spec.kind == semreg.ValueQuantity {
			field.Minimum.Known, field.Maximum.Known = true, true
			if spec.minimum != nil {
				value := spec.minimum.decimal()
				field.Minimum.Value, field.Minimum.Inclusive = &value, true
			}
			if spec.maximum != nil {
				value := spec.maximum.decimal()
				field.Maximum.Value, field.Maximum.Inclusive = &value, true
			}
			if addressedSetpointSelector(spec.id) {
				field.Minimum.Value, field.Minimum.Inclusive = &semreg.Decimal{Coefficient: "0"}, true
			}
		}
		metadata.Fields = append(metadata.Fields, field)
	}
	for id, dimension := range services {
		metadata.Services = append(metadata.Services, semreg.ServiceMetadata{Ref: definition(id), FactKeyDimension: definition(dimension)})
	}
	for id, spec := range capabilities {
		metadata.Capabilities = append(metadata.Capabilities, semreg.CapabilityMetadata{Ref: definition(id), Service: definition(spec.service)})
	}
	for id, spec := range operations {
		service := capabilities[spec.capability].service
		item := semreg.OperationMetadata{Ref: definition(id), Capability: definition(spec.capability), Service: definition(service), Argument: definition(spec.argument), Effect: definition(spec.effect)}
		for _, parameter := range operationParameters[id] {
			item.Parameters = append(item.Parameters, definition(parameter))
		}
		metadata.Operations = append(metadata.Operations, item)
	}
	if len(unionEvents) > 0 {
		for _, id := range unionEvents {
			metadata.Events = append(metadata.Events, definition(id))
		}
	}
	for id := range units {
		metadata.Units = append(metadata.Units, definition(id))
	}
	sortMetadata(&metadata)
	return metadata
}

func sortMetadata(metadata *semreg.PackMetadata) {
	sort.Slice(metadata.Units, func(i, j int) bool { return metadata.Units[i].ID < metadata.Units[j].ID })
	sort.Slice(metadata.Fields, func(i, j int) bool { return metadata.Fields[i].Ref.ID < metadata.Fields[j].Ref.ID })
	sort.Slice(metadata.Services, func(i, j int) bool { return metadata.Services[i].Ref.ID < metadata.Services[j].Ref.ID })
	sort.Slice(metadata.Capabilities, func(i, j int) bool { return metadata.Capabilities[i].Ref.ID < metadata.Capabilities[j].Ref.ID })
	sort.Slice(metadata.Operations, func(i, j int) bool { return metadata.Operations[i].Ref.ID < metadata.Operations[j].Ref.ID })
	sort.Slice(metadata.Events, func(i, j int) bool { return metadata.Events[i].ID < metadata.Events[j].ID })
}
