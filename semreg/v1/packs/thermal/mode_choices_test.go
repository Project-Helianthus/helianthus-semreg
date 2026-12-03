package thermal

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestModeCapabilitiesAdmitSupportedChoices(t *testing.T) {
	cases := []struct{ capability, argument, choices semreg.DefinitionID }{
		{"thermal.room.capability_set_zone_mode", "thermal.room.mode_zone", "thermal.room.mode_zone_supported"},
		{"thermal.room.capability_set_zone_cooling_mode", "thermal.room.mode_zone_cooling", "thermal.room.mode_zone_cooling_supported"},
		{"thermal.capability.set_dhw_mode", "thermal.mode.dhw", "thermal.mode.dhw_supported"},
	}
	for _, tc := range cases {
		t.Run(string(tc.capability), func(t *testing.T) {
			validator := New()
			capability := validCapability(tc.capability)
			capability.Constraints = []semreg.TypedField{{ID: tc.choices, Value: semreg.Value{
				Kind:    semreg.ValueSymbols,
				Symbols: []semreg.Symbol{{Namespace: tc.choices, Token: "auto", Known: true}, {Namespace: tc.choices, Token: "on", Known: true}},
			}}}
			request := []semreg.TypedField{{ID: tc.argument, Value: semreg.Value{
				Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: tc.argument, Token: "auto", Known: true},
			}}}
			for _, token := range []string{"auto", "on"} {
				request[0].Value.Symbol.Token = token
				if err := validator.MatchConstraints(capability, request); err != nil {
					t.Fatalf("supported %s: %v", token, err)
				}
			}
			request[0].Value.Symbol.Token = string(tc.argument) + ".auto"
			capability.Constraints[0].Value.Symbols[0].Token = string(tc.choices) + ".auto"
			capability.Constraints[0].Value.Symbols[1].Token = string(tc.choices) + ".on"
			if err := validator.MatchConstraints(capability, request); err != nil {
				t.Fatalf("qualified supported auto: %v", err)
			}
			request[0].Value.Symbol.Namespace = tc.choices
			requireID(t, validator.MatchConstraints(capability, request), semreg.InvalidValue)
			request[0].Value.Symbol.Namespace = tc.argument
			request[0].Value.Symbol.Token = "off"
			requireID(t, validator.MatchConstraints(capability, request), semreg.InvalidValue)
			capability.Constraints = request
			requireID(t, validator.ValidateCapability(capability), semreg.InvalidValue)
		})
	}
}
