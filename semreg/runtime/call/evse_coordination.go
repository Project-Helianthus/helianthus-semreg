package call

import (
	"encoding/json"
	"reflect"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

const (
	vehicleCurveSlotPresence  semreg.DefinitionID = "evse.coordination.curve.slot_present"
	vehicleCurveRecords       semreg.DefinitionID = "evse.coordination.curve.records"
	vehicleTariffIntervals    semreg.DefinitionID = "evse.coordination.tariff.interval_records"
	vehicleCurveSlotDimension semreg.DefinitionID = "evse.dimension.coordination_series_slot"
)

type vehiclePath struct {
	connector, station semreg.ResourceID
}

func vehicleTopology(snap semreg.Snapshot, ref semreg.DefinitionRef, vehicle semreg.ResourceID) vehiclePath {
	ref.ID = "evse.relation.connector_vehicle"
	connector := relationParent(snap, ref, vehicle)
	ref.ID = "evse.relation.evse_connector"
	station := relationParent(snap, ref, connector)
	if currentResourceKind(snap, vehicle) != "resource.vehicle" ||
		currentResourceKind(snap, connector) != "resource.connector" ||
		currentResourceKind(snap, station) != "resource.evse" {
		return vehiclePath{}
	}
	return vehiclePath{connector, station}
}

func relationParent(snap semreg.Snapshot, ref semreg.DefinitionRef, child semreg.ResourceID) semreg.ResourceID {
	var parent semreg.ResourceID
	for _, relation := range snap.Relations {
		if relation.Definition == semreg.PackElement(ref) && relation.To == child && relation.State == semreg.LinkQualified {
			if parent != "" {
				return ""
			}
			parent = relation.From
		}
	}
	return parent
}

func currentResourceKind(snap semreg.Snapshot, id semreg.ResourceID) semreg.DefinitionID {
	for _, resource := range snap.Resources {
		if resource.ResourceID == id && resource.State == semreg.ResourceCurrent {
			return resource.Kind
		}
	}
	return ""
}

func vehicleGrantCurrent(snap semreg.Snapshot, route operation.Route, sel Selection, vehicle semreg.ResourceID) bool {
	if !qualifiedVehicleBinding(snap, route.BindingID, vehicle) {
		return false
	}
	for _, service := range snap.Services {
		if service.InstanceID != route.ServiceInstance || service.Definition != sel.Operation.Service ||
			service.Resource == nil || *service.Resource != vehicle || service.Qualification != semreg.QualificationQualified ||
			service.Availability != semreg.AvailabilityAvailable {
			continue
		}
		for _, cap := range snap.Capabilities {
			if cap.InstanceID == route.CapabilityInstance && cap.Definition == sel.Operation.Capability &&
				cap.Qualification == semreg.QualificationQualified && cap.Availability == semreg.AvailabilityAvailable {
				return true
			}
		}
	}
	return false
}

func qualifiedVehicleBinding(snap semreg.Snapshot, binding semreg.NativeBindingID, vehicle semreg.ResourceID) bool {
	for _, link := range snap.IdentityLinks {
		if link.BindingID == binding && link.AssetID == snap.AssetID && link.State == semreg.LinkQualified &&
			link.Resource != nil && *link.Resource == vehicle {
			return true
		}
	}
	return false
}

func routeCandidate(candidate semreg.FactCandidate, route operation.Route) bool {
	return candidate.Value != nil && candidate.Quality.Assertion == semreg.AssertionObserved &&
		candidate.BindingID != nil && *candidate.BindingID == route.BindingID &&
		candidate.SourceEpochID != nil && *candidate.SourceEpochID == route.SourceEpochID &&
		candidate.DriverGeneration != nil && *candidate.DriverGeneration == route.DriverGeneration &&
		candidate.Origin.SourceID != nil && *candidate.Origin.SourceID == route.SourceID
}

func sameVehicleKey(actual, expected semreg.FactKey) bool {
	return actual.PackID == expected.PackID && actual.PackVersion == expected.PackVersion &&
		reflect.DeepEqual(actual.Dimensions, expected.Dimensions)
}

func vehicleSettingCurrent(snap semreg.Snapshot, setting driver.SettingRoute, effect operation.ExpectedEffect, arguments []semreg.TypedField, current semreg.EvaluationContext) bool {
	if !qualifiedVehicleBinding(snap, setting.Route.BindingID, setting.For.Subject.ID) {
		return false
	}
	if effect.Fact.FactID != vehicleCurveSlotPresence && effect.Fact.FactID != vehicleTariffIntervals &&
		(effect.Operator != semreg.PredicateContains || effect.Fact.FactID == "evse.coordination.tariff.description_record") {
		return true
	}
	key := effect.Fact
	switch key.FactID {
	case "evse.coordination.tariff.values_record":
		key.FactID = "evse.coordination.tariff.description_record"
		key.Dimensions = nil
		for _, dimension := range effect.Fact.Dimensions {
			if dimension.ID != "evse.dimension.coordination_time_slot" && dimension.ID != "evse.dimension.coordination_time_table" {
				key.Dimensions = append(key.Dimensions, dimension)
			}
		}
	case vehicleCurveRecords, vehicleTariffIntervals:
		// A grouped write is admitted against the same owner's observed aggregate.
	case "evse.coordination.curve.slot_record", vehicleCurveSlotPresence:
		key.FactID = "evse.coordination.curve.maximum_power"
	default:
		return false
	}
	view, err := semreg.EvaluateSnapshot(snap, current)
	if err != nil {
		return false
	}
	for _, envelope := range snap.Facts {
		aggregateSlot := effect.Fact.FactID == vehicleCurveSlotPresence && envelope.Key.FactID == vehicleCurveRecords
		matching := envelope.Key.FactID == key.FactID || (key.FactID == "evse.coordination.curve.maximum_power" &&
			(envelope.Key.FactID == "evse.coordination.curve.slot_record" || envelope.Key.FactID == "evse.coordination.curve.duration" ||
				envelope.Key.FactID == "evse.coordination.curve.nominal_power" || envelope.Key.FactID == "evse.coordination.key.series_slot"))
		target := key
		var slot *semreg.Quantity
		if aggregateSlot {
			target, slot = vehicleCurveSeries(key)
		}
		if (!matching && !aggregateSlot) || !sameVehicleKey(envelope.Key, target) {
			continue
		}
		for _, candidate := range envelope.Candidates {
			if !routeCandidate(candidate, setting.Route) || candidate.Quality.Qualification != semreg.QualificationQualified ||
				candidate.Quality.Promotion != semreg.PromotionPromoted || candidate.Quality.Validity != semreg.ValidityGood ||
				openConflict(envelope, candidate.CandidateID) ||
				(aggregateSlot && !curveAggregateHasSlot(*candidate.Value, slot)) {
				continue
			}
			for _, fact := range view.Facts {
				if fact.CandidateID == candidate.CandidateID && fact.CandidateRevision == candidate.Revision &&
					fact.Freshness == semreg.FreshnessFresh && fact.EffectiveAvailability == semreg.AvailabilityAvailable &&
					vehicleSettingValueMatches(snap, setting.Route, key.FactID, *candidate.Value, effect.Expected, arguments) {
					return true
				}
			}
		}
	}
	return false
}

func vehicleSettingValueMatches(snap semreg.Snapshot, route operation.Route, id semreg.DefinitionID, observed, expected semreg.Value, arguments []semreg.TypedField) bool {
	switch id {
	case "evse.coordination.tariff.description_record":
		return matchesTariffDescription(observed, expected)
	case vehicleCurveRecords:
		for _, capability := range snap.Capabilities {
			if capability.InstanceID == route.CapabilityInstance {
				return evse.CurveRemovalScopeObserved(observed, arguments) && evse.CurvePatchFits(observed, expected, capability.Constraints)
			}
		}
		return false
	default:
		return true
	}
}

func matchesTariffDescription(description, effect semreg.Value) bool {
	var described, requested map[string]semreg.Value
	if description.Text == nil || effect.Text == nil ||
		json.Unmarshal([]byte(*description.Text), &described) != nil || json.Unmarshal([]byte(*effect.Text), &requested) != nil {
		return false
	}
	boundary := described["tariff.boundary_kind"].Symbol
	incentive := described["tariff.incentive_kind"].Symbol
	if boundary == nil || incentive == nil || requested["tariff.lower_"+boundary.Token].Quantity == nil {
		return false
	}
	return requested["tariff."+incentive.Token].Quantity != nil ||
		(incentive.Token == "absolute_cost" && requested["tariff.absolute_cost_per_energy"].Quantity != nil)
}

func vehicleCurvePopulated(snap semreg.Snapshot, route operation.Route, effect operation.ExpectedEffect) bool {
	wholeSeries := effect.Fact.FactID == "evse.coordination.curve.slots_present"
	series, selected := vehicleCurveSeries(effect.Fact)
	removed := make(map[semreg.Quantity]struct{})
	switch effect.Fact.FactID {
	case vehicleCurveRecords:
		for _, record := range *effect.Expected.Records {
			if slot, absent := curveAbsenceSlot(record); absent {
				removed[slot] = struct{}{}
			}
		}
		if len(removed) == 0 {
			return false
		}
	case vehicleCurveSlotPresence, "evse.coordination.curve.slots_present":
		if effect.Expected.Boolean == nil || *effect.Expected.Boolean {
			return false
		}
		if selected != nil {
			removed[*selected] = struct{}{}
		}
	default:
		return false
	}
	for _, envelope := range snap.Facts {
		switch envelope.Key.FactID {
		case vehicleCurveRecords:
			if !sameVehicleKey(envelope.Key, series) {
				continue
			}
			for _, candidate := range envelope.Candidates {
				if routeCandidate(candidate, route) && curveAggregateContainsRemovedSlot(*candidate.Value, wholeSeries, removed) {
					return true
				}
			}
			continue
		case vehicleCurveSlotPresence, "evse.coordination.curve.slot_record", "evse.coordination.curve.duration",
			"evse.coordination.curve.maximum_power", "evse.coordination.curve.nominal_power", "evse.coordination.key.series_slot":
		default:
			continue
		}
		root, slot := vehicleCurveSeries(envelope.Key)
		withinRemoval := wholeSeries
		if slot != nil && !wholeSeries {
			_, withinRemoval = removed[*slot]
		}
		if withinRemoval && sameVehicleKey(root, series) {
			for _, candidate := range envelope.Candidates {
				if !routeCandidate(candidate, route) {
					continue
				}
				if envelope.Key.FactID != vehicleCurveSlotPresence ||
					(candidate.Value.Boolean != nil && *candidate.Value.Boolean) {
					return true
				}
			}
		}
	}
	return false
}

func curveAggregateContainsRemovedSlot(value semreg.Value, wholeSeries bool, removed map[semreg.Quantity]struct{}) bool {
	if value.Records == nil {
		return false
	}
	for _, record := range *value.Records {
		if _, absent := curveAbsenceSlot(record); absent {
			continue
		}
		for _, field := range record {
			if field.ID != "evse.coordination.key.series_slot" || field.Value.Quantity == nil {
				continue
			}
			if _, selected := removed[*field.Value.Quantity]; wholeSeries || selected {
				return true
			}
		}
	}
	return false
}

func curveAbsenceSlot(record semreg.FieldRecord) (semreg.Quantity, bool) {
	if len(record) == 2 && record[0].ID == vehicleCurveSlotPresence && record[0].Value.Boolean != nil &&
		!*record[0].Value.Boolean && record[1].ID == "evse.coordination.key.series_slot" && record[1].Value.Quantity != nil {
		return *record[1].Value.Quantity, true
	}
	return semreg.Quantity{}, false
}

func vehicleCurveSeries(target semreg.FactKey) (semreg.FactKey, *semreg.Quantity) {
	series := target
	series.Dimensions = nil
	var slot *semreg.Quantity
	for _, dimension := range target.Dimensions {
		if dimension.ID == vehicleCurveSlotDimension {
			slot = dimension.Value.Quantity
			continue
		}
		series.Dimensions = append(series.Dimensions, dimension)
	}
	return series, slot
}

func curveAggregateHasSlot(value semreg.Value, slot *semreg.Quantity) bool {
	selected := make(map[semreg.Quantity]struct{}, 1)
	if slot != nil {
		selected[*slot] = struct{}{}
	}
	return curveAggregateContainsRemovedSlot(value, slot == nil, selected)
}

func vehicleTariffPopulated(snap semreg.Snapshot, route operation.Route, effect operation.ExpectedEffect) bool {
	if effect.Fact.FactID != "evse.coordination.tariff.values_present" || effect.Expected.Boolean == nil || *effect.Expected.Boolean {
		return false
	}
	for _, envelope := range snap.Facts {
		if envelope.Key.FactID != vehicleTariffIntervals || !sameVehicleKey(envelope.Key, effect.Fact) {
			continue
		}
		for _, candidate := range envelope.Candidates {
			if routeCandidate(candidate, route) && candidate.Value.Records != nil && len(*candidate.Value.Records) != 0 {
				return true
			}
		}
	}
	return false
}
