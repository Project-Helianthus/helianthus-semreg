package thermal

import (
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

var modeChoices = map[semreg.DefinitionID]struct{ argument, choices semreg.DefinitionID }{
	"thermal.room.capability_set_zone_mode":         {"thermal.room.mode_zone", "thermal.room.mode_zone_supported"},
	"thermal.room.capability_set_zone_cooling_mode": {"thermal.room.mode_zone_cooling", "thermal.room.mode_zone_cooling_supported"},
	"thermal.capability.set_dhw_mode":               {"thermal.mode.dhw", "thermal.mode.dhw_supported"},
}

func matchModeChoice(v validator, argument semreg.DefinitionID, choices []semreg.Symbol, fields []semreg.TypedField) error {
	if len(fields) != 1 || fields[0].ID != argument {
		return failure(semreg.InvalidValue, "thermal mode argument")
	}
	if err := v.ValidateField(definition(argument), fields[0]); err != nil {
		return err
	}
	request := localModeToken(*fields[0].Value.Symbol)
	for _, choice := range choices {
		if localModeToken(choice) == request {
			return nil
		}
	}
	return failure(semreg.InvalidValue, "thermal mode is outside the supported choices")
}

func localModeToken(symbol semreg.Symbol) string {
	return strings.TrimPrefix(symbol.Token, string(symbol.Namespace)+".")
}
