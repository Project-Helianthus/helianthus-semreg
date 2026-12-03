package call

import (
	"reflect"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

const heatingSetpointSelector semreg.DefinitionID = "thermal.room.key_heating_setpoint"

func isRoomHeatingSetpointOperation(ref semreg.DefinitionRef) bool {
	return ref.Pack.ID == "helianthus.pack.thermal" && ref.Pack.Version == "1.0.0" &&
		ref.Version == "1.0.0" && ref.ID == "thermal.room.operation_set_heating_setpoint"
}

func heatingSetpointEffect(selection Selection, resource semreg.ResourceID, args []semreg.TypedField) (operation.ExpectedEffect, bool) {
	effect := expectedEffect(selection.Operation, selection, string(resource))
	selector, ok := indexArgs(args)[heatingSetpointSelector]
	if !ok {
		return operation.ExpectedEffect{}, false
	}
	dimension := semreg.Dimension{ID: "thermal.dimension.heating_setpoint", Value: selector.Value}
	effect.Fact.Dimensions = append([]semreg.Dimension{dimension}, effect.Fact.Dimensions...)
	return effect, true
}

func validHeatingSetpointRoute(route driver.SettingRoute, resource semreg.ResourceID, effect operation.ExpectedEffect) bool {
	return route.For.Subject.ID == resource && reflect.DeepEqual(route.For.Key, effect.Fact) && route.Validate() == nil
}

func heatingSetpointCurrent(snap semreg.Snapshot, setting driver.SettingRoute, effect operation.ExpectedEffect, current semreg.EvaluationContext) bool {
	limits := setting.Limits
	if limits == nil || limits.Min == nil || limits.Max == nil || limits.Origin != driver.LimitDeviceQuery {
		return false
	}
	view, err := semreg.EvaluateSnapshot(snap, current)
	if err != nil {
		return false
	}
	fresh := make(map[semreg.CandidateID]semreg.Uint64, len(view.Facts))
	for _, fact := range view.Facts {
		if fact.Freshness == semreg.FreshnessFresh && fact.EffectiveAvailability == semreg.AvailabilityAvailable {
			fresh[fact.CandidateID] = fact.CandidateRevision
		}
	}
	qualified := make(map[semreg.DefinitionID]semreg.Value)
	for _, envelope := range snap.Facts {
		if !heatingSetpointObservationKey(envelope.Key, effect.Fact) {
			continue
		}
		for _, candidate := range envelope.Candidates {
			if !routeCandidate(candidate, setting.Route) || fresh[candidate.CandidateID] != candidate.Revision ||
				candidate.Quality.Qualification != semreg.QualificationQualified || candidate.Quality.Promotion != semreg.PromotionPromoted ||
				candidate.Quality.Validity != semreg.ValidityGood || openConflict(envelope, candidate.CandidateID) {
				continue
			}
			if _, duplicate := qualified[envelope.Key.FactID]; duplicate {
				return false
			}
			qualified[envelope.Key.FactID] = *candidate.Value
		}
	}
	relation := qualified["thermal.room.setpoint_heating_relation_complete"]
	minimum := qualified["thermal.room.setpoint_heating_minimum"].Quantity
	maximum := qualified["thermal.room.setpoint_heating_maximum"].Quantity
	step := qualified["thermal.room.setpoint_heating_step"].Quantity
	return relation.Boolean != nil && *relation.Boolean &&
		qualified[effect.Fact.FactID].Quantity != nil &&
		len(qualified["thermal.room.setpoint_heating_modes"].Symbols) != 0 &&
		reflect.DeepEqual(minimum, limits.Min) && reflect.DeepEqual(maximum, limits.Max) &&
		reflect.DeepEqual(step, limits.Step) &&
		compareDecimal(minimum.Number, maximum.Number) <= 0 &&
		(step == nil || compareDecimal(step.Number, semreg.Decimal{Coefficient: "0"}) > 0)
}

func heatingSetpointObservationKey(observed, addressed semreg.FactKey) bool {
	if observed.PackID != addressed.PackID || observed.PackVersion != addressed.PackVersion {
		return false
	}
	switch observed.FactID {
	case "thermal.room.setpoint_heating_relation_complete":
		return reflect.DeepEqual(observed.Dimensions, addressed.Dimensions[1:])
	case addressed.FactID, "thermal.room.setpoint_heating_minimum", "thermal.room.setpoint_heating_maximum",
		"thermal.room.setpoint_heating_step", "thermal.room.setpoint_heating_modes":
		return reflect.DeepEqual(observed.Dimensions, addressed.Dimensions)
	default:
		return false
	}
}
