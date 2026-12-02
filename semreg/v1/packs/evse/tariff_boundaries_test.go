package evse

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestTariffAdjacentBoundariesUseExplicitNeighbor(t *testing.T) {
	p := func(watts string) *semreg.Quantity {
		return &semreg.Quantity{Number: semreg.Decimal{Coefficient: watts}, Unit: "unit.watt"}
	}
	for _, tc := range []struct {
		name      string
		low, high tariffBoundary
		wantError bool
	}{
		{"borrow next lower", tariffBoundary{kind: "power", lower: p("1")}, tariffBoundary{kind: "power", lower: p("3")}, false},
		{"borrow previous upper", tariffBoundary{kind: "power", lower: p("1"), upper: p("3")}, tariffBoundary{kind: "power", upper: p("5")}, false},
		{"overlap", tariffBoundary{kind: "power", lower: p("1"), upper: p("4")}, tariffBoundary{kind: "power", lower: p("3"), upper: p("6")}, true},
		{"ambiguous adjacency", tariffBoundary{kind: "power", lower: p("1")}, tariffBoundary{kind: "power", upper: p("6")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := []tierBoundary{
				{tier: semreg.Decimal{Coefficient: "1"}, boundary: tc.low},
				{tier: semreg.Decimal{Coefficient: "2"}, boundary: tc.high},
			}
			err := resolveBoundaryIdentity(entries)
			if (err != nil) != tc.wantError {
				t.Fatalf("boundary resolution error = %v", err)
			}
			if err == nil && (entries[0].boundary.upper.Number.Coefficient != "3" || entries[1].boundary.lower.Number.Coefficient != "3") {
				t.Fatalf("incorrect shared boundary: %+v", entries)
			}
		})
	}
}
