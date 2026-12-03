package call

import (
	"cmp"
	"reflect"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type addressedSetpointFields struct {
	selector, qualifier, minimum, maximum, step, modes, complete semreg.DefinitionID
}

func setpointFields(subject, direction, dimension string) addressedSetpointFields {
	prefix := "thermal." + subject + ".setpoint_" + direction + "_"
	return addressedSetpointFields{
		selector:  semreg.DefinitionID("thermal." + subject + ".key_" + direction + "_setpoint"),
		qualifier: semreg.DefinitionID("thermal.dimension." + dimension),
		minimum:   semreg.DefinitionID(prefix + "minimum"), maximum: semreg.DefinitionID(prefix + "maximum"),
		step: semreg.DefinitionID(prefix + "step"), modes: semreg.DefinitionID(prefix + "modes"),
		complete: semreg.DefinitionID(prefix + "relation_complete"),
	}
}

var addressedSetpoints = map[semreg.DefinitionID]addressedSetpointFields{
	"thermal.room.operation_set_heating_setpoint":    setpointFields("room", "heating", "heating_setpoint"),
	"thermal.room.operation_set_cooling_setpoint":    setpointFields("room", "cooling", "cooling_setpoint"),
	"thermal.dhw.operation_set_temperature_setpoint": setpointFields("dhw", "temperature", "dhw_setpoint"),
}

func isAddressedSetpointOperation(ref semreg.DefinitionRef) bool {
	_, ok := addressedSetpoints[ref.ID]
	return ok && ref.Pack.ID == "helianthus.pack.thermal" && ref.Pack.Version == "1.0.0" && ref.Version == "1.0.0"
}

func addressedSetpointEffect(selection Selection, resource semreg.ResourceID, args []semreg.TypedField) (operation.ExpectedEffect, bool) {
	effect := expectedEffect(selection.Operation, selection, string(resource))
	fields := addressedSetpoints[selection.Operation.Ref.ID]
	selector, ok := indexArgs(args)[fields.selector]
	if !ok {
		return operation.ExpectedEffect{}, false
	}
	dimension := semreg.Dimension{ID: fields.qualifier, Value: selector.Value}
	effect.Fact.Dimensions = append([]semreg.Dimension{dimension}, effect.Fact.Dimensions...)
	slices.SortFunc(effect.Fact.Dimensions, func(a, b semreg.Dimension) int { return cmp.Compare(a.ID, b.ID) })
	return effect, true
}

func validAddressedSetpointRoute(route driver.SettingRoute, resource semreg.ResourceID, effect operation.ExpectedEffect) bool {
	return route.For.Subject.ID == resource && reflect.DeepEqual(route.For.Key, effect.Fact) && route.Validate() == nil
}

func addressedSetpointCurrent(snap semreg.Snapshot, setting driver.SettingRoute, effect operation.ExpectedEffect, current semreg.EvaluationContext) bool {
	fields := addressedSetpoints[setting.Operation.ID]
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
		if !fields.observationKey(envelope.Key, effect.Fact) {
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
	relation := qualified[fields.complete]
	minimum := qualified[fields.minimum].Quantity
	maximum := qualified[fields.maximum].Quantity
	step := qualified[fields.step].Quantity
	return relation.Boolean != nil && *relation.Boolean &&
		qualified[effect.Fact.FactID].Quantity != nil &&
		len(qualified[fields.modes].Symbols) != 0 &&
		reflect.DeepEqual(minimum, limits.Min) && reflect.DeepEqual(maximum, limits.Max) &&
		reflect.DeepEqual(step, limits.Step) &&
		compareDecimal(minimum.Number, maximum.Number) <= 0 &&
		(step == nil || compareDecimal(step.Number, semreg.Decimal{Coefficient: "0"}) > 0)
}

func (fields addressedSetpointFields) observationKey(observed, addressed semreg.FactKey) bool {
	if observed.PackID != addressed.PackID || observed.PackVersion != addressed.PackVersion {
		return false
	}
	switch observed.FactID {
	case fields.complete:
		subject := slices.DeleteFunc(slices.Clone(addressed.Dimensions), func(dimension semreg.Dimension) bool {
			return dimension.ID == fields.qualifier
		})
		return reflect.DeepEqual(observed.Dimensions, subject)
	case addressed.FactID, fields.minimum, fields.maximum, fields.step, fields.modes:
		return reflect.DeepEqual(observed.Dimensions, addressed.Dimensions)
	default:
		return false
	}
}
