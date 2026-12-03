package call

import (
	"reflect"
	"slices"
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func isHVACModeOperation(ref semreg.DefinitionRef) bool {
	if ref.Pack.ID != "helianthus.pack.thermal" || ref.Pack.Version != "1.0.0" || ref.Version != "1.0.0" {
		return false
	}
	switch ref.ID {
	case "thermal.room.operation_set_zone_mode", "thermal.room.operation_set_zone_cooling_mode", "thermal.operation.set_dhw_mode":
		return true
	default:
		return false
	}
}

func hvacModeCurrent(snap semreg.Snapshot, setting driver.SettingRoute, value semreg.Value, current semreg.EvaluationContext) bool {
	if value.Symbol == nil {
		return false
	}
	view, err := semreg.EvaluateSnapshot(snap, current)
	if err != nil {
		return false
	}
	key := setting.For.Key
	key.FactID += "_supported"
	request := strings.TrimPrefix(value.Symbol.Token, string(value.Symbol.Namespace)+".")
	for _, envelope := range snap.Facts {
		if !reflect.DeepEqual(envelope.Key, key) {
			continue
		}
		count := 0
		listed := false
		for _, candidate := range envelope.Candidates {
			if !routeCandidate(candidate, setting.Route) || candidate.Quality.Qualification != semreg.QualificationQualified ||
				candidate.Quality.Promotion != semreg.PromotionPromoted || candidate.Quality.Validity != semreg.ValidityGood ||
				openConflict(envelope, candidate.CandidateID) {
				continue
			}
			if !slices.ContainsFunc(view.Facts, func(fact semreg.EvaluatedFact) bool {
				return fact.CandidateID == candidate.CandidateID && fact.CandidateRevision == candidate.Revision &&
					fact.Freshness == semreg.FreshnessFresh && fact.EffectiveAvailability == semreg.AvailabilityAvailable
			}) {
				continue
			}
			count++
			listed = slices.ContainsFunc(candidate.Value.Symbols, func(choice semreg.Symbol) bool {
				return choice.Known && choice.Namespace == key.FactID &&
					strings.TrimPrefix(choice.Token, string(key.FactID)+".") == request
			})
		}
		return count == 1 && listed
	}
	return false
}
