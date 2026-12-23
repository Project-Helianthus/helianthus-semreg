package pv

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestQualifiedPVSettingCanUseItsNativeOwnersBounds(t *testing.T) {
	v := validator{}
	for _, id := range []semreg.DefinitionID{"pv.capability.set_active_power_limit", "pv.capability.set_export_limit"} {
		t.Run(string(id), func(t *testing.T) {
			fixed := testCapability(id)
			owner := fixed
			owner.Constraints = []semreg.TypedField{}
			if err := v.ValidateCapability(owner); err != nil {
				t.Fatal(err)
			}
			arg := append([]semreg.TypedField(nil), fixed.Constraints...)
			q := *arg[0].Value.Quantity
			q.Number = pvOutside(q.Number, 1)
			arg[0].Value.Quantity = &q
			if err := v.MatchConstraints(owner, arg); err != nil {
				t.Fatal(err)
			}
			// A published value is the observation, so it admits the new one.
			if err := v.MatchConstraints(fixed, arg); err != nil {
				t.Fatal(err)
			}
			q.Unit = "unit.ampere"
			require(t, v.MatchConstraints(owner, arg), semreg.InvalidValue)
		})
	}
}
