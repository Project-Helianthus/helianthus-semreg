package roweval

import (
	"testing"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// The empty symbol set a row hook derives reaches the candidate as an empty
// set; a hook that derives no set at all is refused.
func TestRowHookCarriesTheEmptySymbolSet(t *testing.T) {
	d := loadRequested(t, "0004-value-50")
	evaluate := func(t *testing.T, symbols []v1.Symbol) Evaluation {
		t.Helper()
		tab := hooked("registry", func(DetachedInputs, RowID, Direction, TypedValue) (DerivedValue, Reason) {
			return DerivedValue{Value: v1.Value{Kind: v1.ValueSymbols, Symbols: symbols}}, ""
		})
		a := cmdAcquired(d, observedTemplate("policy.synthetic", d.evidence), testRoles("dhw"))
		return mustEvaluate(t, tab, a)
	}
	got := evaluate(t, []v1.Symbol{})
	if got.Reason != "" || got.Candidate == nil || got.Candidate.Value == nil {
		t.Fatalf("empty set: %+v", got)
	}
	if value := got.Candidate.Value; value.Kind != v1.ValueSymbols || value.Symbols == nil || len(value.Symbols) != 0 {
		t.Fatalf("empty set became %#v", value)
	}
	if got := evaluate(t, nil); got.Reason != ReasonRegistry || got.Candidate != nil {
		t.Fatalf("missing set: %+v", got)
	}
}

func TestCloneCandidateKeepsTheEmptySymbolSet(t *testing.T) {
	for name, symbols := range map[string][]v1.Symbol{"empty": {}, "missing": nil} {
		value := v1.Value{Kind: v1.ValueSymbols, Symbols: symbols}
		cloned := cloneCandidate(v1.FactCandidate{Value: &value}).Value.Symbols
		if (cloned == nil) != (symbols == nil) || len(cloned) != 0 {
			t.Fatalf("%s set became %#v", name, cloned)
		}
	}
}
