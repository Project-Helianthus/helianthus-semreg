package graph

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestCatalogFieldMetadataJoinsOperationReferencesExactly(t *testing.T) {
	registry, err := semreg.NewPackMetadataRegistry(AcceptedPackMetadata()...)
	if err != nil {
		t.Fatal(err)
	}
	const version = "1.1.0"
	storage := semreg.PackRef{ID: "helianthus.pack.storage", Version: version}
	argument := semreg.DefinitionRef{Pack: storage, ID: "storage.setpoint.ac_power", Version: version}
	parameter := semreg.DefinitionRef{Pack: storage, ID: "storage.setpoint.active", Version: version}
	evse := semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}
	duration := semreg.DefinitionRef{Pack: evse, ID: "evse.coordination.curve.duration", Version: "1.0.0"}
	slotCount := semreg.DefinitionRef{Pack: evse, ID: "evse.coordination.curve.slot_count_max", Version: "1.0.0"}
	fact := semreg.DefinitionRef{Pack: evse, ID: "evse.vehicle.approximate_efficiency", Version: "1.0.0"}
	elements := []Element{
		{Ref: PackElement(fact), Fact: &FactAttributes{ValueKind: semreg.ValueQuantity}},
		{Operation: &OperationAttributes{
			Argument:   PackElement(argument),
			Parameters: []ElementRef{PackElement(parameter), PackElement(duration)},
		}},
		{Operation: &OperationAttributes{Argument: PackElement(slotCount), Parameters: []ElementRef{PackElement(duration)}}},
	}
	rows := catalogFieldMetadata(elements, registry)
	var refs []semreg.DefinitionRef
	for _, row := range rows {
		refs = append(refs, row.Definition)
	}
	want := []semreg.DefinitionRef{duration, slotCount, fact, argument, parameter}
	if !slices.Equal(refs, want) {
		t.Fatalf("joined fields = %v, want %v", refs, want)
	}

	for name, vary := range map[string]func(*semreg.DefinitionRef){
		"pack ID":            func(ref *semreg.DefinitionRef) { ref.Pack.ID = evse.ID },
		"pack version":       func(ref *semreg.DefinitionRef) { ref.Pack.Version = "1.0.0" },
		"definition ID":      func(ref *semreg.DefinitionRef) { ref.ID = "storage.setpoint.unknown" },
		"definition version": func(ref *semreg.DefinitionRef) { ref.Version = "1.0.0" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := argument
			vary(&changed)
			if rows := catalogFieldMetadata([]Element{
				{Operation: &OperationAttributes{Argument: PackElement(changed)}},
			}, registry); len(rows) != 0 {
				t.Fatalf("unregistered reference %v produced %v", changed, rows)
			}
		})
	}
}

func TestCatalogFieldMetadataPreservesUnavailableStates(t *testing.T) {
	decoded, err := Decode([]byte(embeddedCatalog))
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(decoded.FieldMetadata()); err != nil || string(raw) != `[]` {
		t.Fatalf("metadata for decoded catalog = %s, %v", raw, err)
	}
	synthetic := catalogField(semreg.FieldMetadata{ValueKind: semreg.ValueQuantity})
	if synthetic.Unit != (CatalogFieldUnit{State: FieldMetadataUnknown}) ||
		synthetic.Minimum != (CatalogFieldBound{State: FieldMetadataUnknown}) ||
		synthetic.Maximum != (CatalogFieldBound{State: FieldMetadataUnknown}) {
		t.Fatalf("unavailable quantity metadata = %+v", synthetic)
	}
}

func TestCatalogFieldMetadataRejectsConflictingRepeatedVocabulary(t *testing.T) {
	catalog, err := Decode([]byte(embeddedCatalog))
	if err != nil {
		t.Fatal(err)
	}
	for _, element := range catalog.elements {
		if element.Ref.ID == "equipment.diagnosis.operating_state" {
			original := slices.Clone(element.Fact.Symbols)
			slices.Reverse(element.Fact.Symbols)
			if err := Validate(catalog, AcceptedPackMetadata()); err != nil {
				t.Fatalf("equivalent symbol set in reverse order: %v", err)
			}
			for i, token := range original {
				element.Fact.Symbols[i] = string(element.Ref.ID) + "." + token
			}
			if err := Validate(catalog, AcceptedPackMetadata()); err != nil {
				t.Fatalf("equivalent qualified symbol set: %v", err)
			}
			element.Fact.Symbols[0] = "other.field." + original[0]
			err := Validate(catalog, AcceptedPackMetadata())
			if semreg.ErrorIdentifier(err) != semreg.InvalidValue || !strings.Contains(err.Error(), "symbols differ from the pack field vocabulary") {
				t.Fatalf("conflicting catalog vocabulary = %v", err)
			}
			return
		}
	}
	t.Fatal("equipment operating-state vocabulary missing from catalog")
}
