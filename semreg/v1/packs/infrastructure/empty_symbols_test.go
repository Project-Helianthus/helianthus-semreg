package infrastructure

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// The pack declares no field of kind symbols today; its check of the kind
// takes the empty set and refuses a value without a set like every other pack.
func TestSymbolSetCheckTakesTheEmptySet(t *testing.T) {
	spec := fieldSpec{id: "infrastructure.test.symbols", kind: semreg.ValueSymbols}
	if err := validateValue(spec, semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{}}); err != nil {
		t.Fatalf("empty set refused: %v", err)
	}
	if err := validateValue(spec, semreg.Value{Kind: semreg.ValueSymbols}); err == nil {
		t.Fatal("a value without a set was taken")
	}
}
