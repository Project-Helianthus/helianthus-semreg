package thermal

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// An empty list of supported modes offers no mode.
func TestEmptySupportedModeListOffersNoMode(t *testing.T) {
	for capability, mode := range modeChoices {
		request := semreg.TypedField{ID: mode.argument, Value: semreg.Value{
			Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: mode.argument, Token: "auto", Known: true},
		}}
		if err := matchModeChoice(validator{}, mode.argument, []semreg.Symbol{}, []semreg.TypedField{request}); err == nil {
			t.Errorf("%s offers a mode from an empty list", capability)
		}
		offered := []semreg.Symbol{{Namespace: mode.choices, Token: "auto", Known: true}}
		if err := matchModeChoice(validator{}, mode.argument, offered, []semreg.TypedField{request}); err != nil {
			t.Errorf("%s refuses a listed mode: %v", capability, err)
		}
	}
}
