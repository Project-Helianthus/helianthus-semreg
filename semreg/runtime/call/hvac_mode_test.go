package call

import (
	"slices"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func TestHVACModeUsesCurrentChoicesOfTheExactCircuit(t *testing.T) {
	const resource = "resource:dhw-1"
	const mode = "thermal.mode.dhw"
	const supported = mode + "_supported"
	for _, tc := range []struct {
		name, token  string
		loseChoices  bool
		wrongService bool
		want         operation.Outcome
	}{
		{"observed supported choice", "auto", false, false, operation.OutcomeAcknowledgedUnverified},
		{"qualified request with observed supported choice", mode + ".auto", false, false, operation.OutcomeAcknowledgedUnverified},
		{"outside declared choices", "off", false, false, operation.OutcomeRejected},
		{"relation withdrawn before dispatch", "auto", true, false, operation.OutcomeRejected},
		{"capability on a different service", "auto", false, true, operation.OutcomeRejected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			choices := semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{
				{Namespace: supported, Token: "auto", Known: true},
				{Namespace: supported, Token: "on", Known: true},
			}}
			rig := newRig(t, publishSpec{
				name: "dhw", asset: "asset:dhw", resource: resource, resourceKind: "resource.domestic_hot_water",
				validator: thermal.New(), operation: "thermal.operation.set_dhw_mode",
				value:       semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: mode, Token: "on", Known: true}},
				constraints: []semreg.TypedField{{ID: supported, Value: choices}},
				initialFacts: []initialFact{{key: semreg.FactKey{
					PackID: "helianthus.pack.thermal", PackVersion: "1.0.0", FactID: supported,
					Dimensions: []semreg.Dimension{textDim("thermal.dimension.dhw", resource)},
				}, value: choices}},
			})
			routes := []driver.SettingRoute{rig.plant.settingRoute(nil)}
			rig.use(routes)
			if tc.wrongService {
				cut := rig.plant.snapshot
				cut.Services = slices.Clone(cut.Services)
				cut.Services[0].Definition.ID = "thermal.service.system"
				rig.use(routes, cut)
			}
			if tc.loseChoices {
				later := rig.plant.snapshot
				later.Facts = slices.DeleteFunc(slices.Clone(later.Facts), func(envelope semreg.FactEnvelope) bool {
					return envelope.Key.FactID == supported
				})
				rig.use(routes, rig.plant.snapshot, later)
			}
			args := []semreg.TypedField{{ID: mode, Value: semreg.Value{
				Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: mode, Token: tc.token, Known: true},
			}}}
			result := rig.invoke(nil, rig.plant.request(args, 20*time.Second))
			calls, sends := rig.exec.counts()
			wantCalls := 0
			if tc.want == operation.OutcomeAcknowledgedUnverified {
				wantCalls = 1
			}
			if result.KernelOutcome != tc.want || calls != wantCalls || sends != wantCalls {
				t.Fatalf("outcome %s, calls %d, sends %d: %+v", result.KernelOutcome, calls, sends, result)
			}
		})
	}
}
