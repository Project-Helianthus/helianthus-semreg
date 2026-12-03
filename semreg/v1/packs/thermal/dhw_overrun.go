package thermal

import (
	"strings"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

type dhwOverrunControl struct {
	capability, effect semreg.DefinitionID
	command, readback  string
}

const dhwOverrunFact = "thermal.dhw.one_time_overrun"

var dhwOverrunControls = map[semreg.DefinitionID]dhwOverrunControl{
	"thermal.dhw.operation_start_one_time_overrun": {
		"thermal.dhw.capability_start_one_time_overrun", "thermal.dhw.effect_start_one_time_overrun", "active", "running",
	},
	"thermal.dhw.operation_stop_one_time_overrun": {
		"thermal.dhw.capability_stop_one_time_overrun", "thermal.dhw.effect_stop_one_time_overrun", "inactive", "inactive",
	},
}

// DHWOverrunReadback supplies the circuit state expected after a qualified command.
func DHWOverrunReadback(ref semreg.DefinitionRef) (semreg.Value, bool) {
	control, ok := dhwOverrunControls[ref.ID]
	if !ok || ref != definition(ref.ID) {
		return semreg.Value{}, false
	}
	return semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
		Namespace: dhwOverrunFact, Token: control.readback, Known: true,
	}}, true
}

func dhwOverrunToken(symbol *semreg.Symbol) string {
	return strings.TrimPrefix(symbol.Token, dhwOverrunFact+".")
}
