package packs_test

import (
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/infrastructure"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

// Every field of kind symbols of every pack takes the empty set and still
// refuses a value without a set.
func TestEveryPackSymbolSetFieldTakesTheEmptySet(t *testing.T) {
	sources := []struct {
		validator semreg.PackValidator
		metadata  semreg.PackMetadata
	}{
		{energymanagement.New(), energymanagement.Metadata()},
		{equipment.New(), equipment.Metadata()},
		{evse.New(), evse.Metadata()},
		{infrastructure.New(), infrastructure.Metadata()},
		{pv.New(), pv.Metadata()},
		{storage.New(), storage.Metadata()},
		{thermal.New(), thermal.Metadata()},
	}
	checked := map[semreg.DefinitionID]int{}
	for _, source := range sources {
		pack := source.validator.Pack()
		for _, field := range source.metadata.Fields {
			if field.ValueKind != semreg.ValueSymbols {
				continue
			}
			checked[pack.ID]++
			empty := semreg.TypedField{ID: field.Ref.ID, Value: semreg.Value{Kind: semreg.ValueSymbols, Symbols: []semreg.Symbol{}}}
			if err := source.validator.ValidateField(field.Ref, empty); err != nil {
				t.Errorf("%s refuses the empty set: %v", field.Ref.ID, err)
			}
			missing := semreg.TypedField{ID: field.Ref.ID, Value: semreg.Value{Kind: semreg.ValueSymbols}}
			if err := source.validator.ValidateField(field.Ref, missing); err == nil {
				t.Errorf("%s takes a value without a set", field.Ref.ID)
			}
		}
	}
	for _, source := range sources {
		t.Logf("%s: %d fields of kind symbols", source.validator.Pack().ID, checked[source.validator.Pack().ID])
	}
	if checked["helianthus.pack.storage"] == 0 || checked["helianthus.pack.thermal"] == 0 {
		t.Fatalf("no symbol set field was checked: %v", checked)
	}
}
