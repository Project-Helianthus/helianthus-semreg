package semreg_test

import (
	"reflect"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
)

func TestPackFieldMetadataUsesExactPackDefinitions(t *testing.T) {
	registry, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	pack := pv.New().Pack()
	energy := semreg.DefinitionRef{Pack: pack, ID: "pv.energy.generated", Version: "1.0.0"}
	field, ok := registry.Field(energy)
	wantUnit := semreg.DefinitionRef{Pack: pack, ID: "unit.joule", Version: "1.0.0"}
	if !ok || field.Ref != energy || field.CanonicalUnit == nil || *field.CanonicalUnit != wantUnit {
		t.Fatalf("energy metadata = %+v, present = %v", field, ok)
	}
	wantMinimum := semreg.Decimal{Coefficient: "0"}
	wantMaximum := semreg.Decimal{Coefficient: "36", Exponent10: 17}
	checkFieldEndpoint(t, field.Minimum, wantMinimum, true)
	checkFieldEndpoint(t, field.Maximum, wantMaximum, true)
	for _, value := range []semreg.Decimal{wantMinimum, wantMaximum} {
		quantity := &semreg.Quantity{Unit: wantUnit.ID, Number: value}
		if err := pv.New().ValidateField(energy, semreg.TypedField{ID: energy.ID, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: quantity}}); err != nil {
			t.Fatalf("inclusive PV endpoint %v rejected: %v", value, err)
		}
	}
	field.CanonicalUnit.ID = "unit.watt"
	field.Minimum.Value.Coefficient = "-1"
	field.Maximum.Value.Coefficient = "1"
	again, _ := registry.Field(energy)
	if *again.CanonicalUnit != wantUnit {
		t.Fatal("mutating returned unit changed the registry")
	}
	checkFieldEndpoint(t, again.Minimum, wantMinimum, true)
	checkFieldEndpoint(t, again.Maximum, wantMaximum, true)
	for _, test := range []struct {
		name   string
		mutate func(*semreg.DefinitionRef)
	}{
		{"pack ID", func(ref *semreg.DefinitionRef) { ref.Pack.ID = "helianthus.pack.evse" }},
		{"pack version", func(ref *semreg.DefinitionRef) { ref.Pack.Version = "1.0.1" }},
		{"field ID", func(ref *semreg.DefinitionRef) { ref.ID = "pv.energy.undeclared" }},
		{"field version", func(ref *semreg.DefinitionRef) { ref.Version = "1.0.1" }},
		{"unit ID", func(ref *semreg.DefinitionRef) { ref.ID = wantUnit.ID }},
	} {
		t.Run(test.name, func(t *testing.T) {
			wrong := energy
			test.mutate(&wrong)
			if _, ok := registry.Field(wrong); ok {
				t.Fatalf("matched inexact or non-field ref %+v", wrong)
			}
		})
	}
	status := energy
	status.ID = "pv.status.operating"
	vocabulary, ok := registry.Field(status)
	wantTokens := []string{"generating", "idle", "standby"}
	if !ok || !reflect.DeepEqual(vocabulary.Symbols, wantTokens) {
		t.Fatalf("operating vocabulary = %v, present = %v", vocabulary.Symbols, ok)
	}
	vocabulary.Symbols[0] = "mutated"
	again, _ = registry.Field(status)
	if !reflect.DeepEqual(again.Symbols, wantTokens) {
		t.Fatal("mutating returned symbols changed the registry")
	}
}

func TestPackFieldMetadataUsesValidatorSymbolNamespaces(t *testing.T) {
	registry, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		validator semreg.PackValidator
		id        semreg.DefinitionID
		kind      semreg.ValueKind
		tokens    []string
	}{
		{pv.New(), "pv.status.operating", semreg.ValueSymbol, []string{"generating", "idle", "standby"}},
		{equipment.New(), "equipment.power.battery_faults", semreg.ValueSymbols, []string{"no_fault", "over_temperature", "under_temperature", "unspecified"}},
	} {
		t.Run(string(test.id), func(t *testing.T) {
			pack := test.validator.Pack()
			ref := semreg.DefinitionRef{Pack: pack, ID: test.id, Version: pack.Version}
			field, ok := registry.Field(ref)
			if !ok || field.ValueKind != test.kind || !reflect.DeepEqual(field.Symbols, test.tokens) {
				t.Fatalf("vocabulary = %v, present = %v", field.Symbols, ok)
			}
			for _, token := range field.Symbols {
				symbol := semreg.Symbol{Namespace: field.Ref.ID, Token: token, Known: true}
				value := semreg.Value{Kind: test.kind, Symbol: &symbol}
				if test.kind == semreg.ValueSymbols {
					value.Symbol, value.Symbols = nil, []semreg.Symbol{symbol}
				}
				if err := test.validator.ValidateField(ref, semreg.TypedField{ID: ref.ID, Value: value}); err != nil {
					t.Fatalf("declared token %q rejected: %v", token, err)
				}
			}
		})
	}
}

func TestPackFieldMetadataFromEveryProvider(t *testing.T) {
	registry, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	unbounded := semreg.FieldBoundMetadata{Known: true}
	endpoint := func(coefficient string, exponent int32) semreg.FieldBoundMetadata {
		return semreg.FieldBoundMetadata{Known: true, Value: &semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Inclusive: true}
	}
	for _, test := range []struct {
		pack, id, unit semreg.DefinitionID
		version        semreg.SemanticVersion
		minimum        semreg.FieldBoundMetadata
		maximum        semreg.FieldBoundMetadata
	}{
		{"energy_management", "energy.limit.consumption_failsafe_duration_minimum", "unit.second", "1.0.0", endpoint("72", 2), endpoint("864", 2)},
		{"equipment", "equipment.identification.hardware_version", "unit.one", "1.0.0", endpoint("0", 0), endpoint("65535", 0)},
		{"evse", "evse.coordination.peer.timeout", "unit.second", "1.0.0", unbounded, endpoint("6", 1)},
		{"infrastructure", "infrastructure.limit.fallback_power", "unit.watt", "1.0.0", endpoint("0", 0), endpoint("1", 7)},
		{"pv", "pv.accuracy.ratio_maximum", "unit.ratio", "1.0.0", unbounded, unbounded},
		{"storage", "storage.accuracy.ratio_maximum", "unit.ratio", "1.1.0", unbounded, unbounded},
		{"thermal", "thermal.room.key_heating_setpoint", "unit.one", "1.0.0", endpoint("0", 0), unbounded},
	} {
		t.Run(string(test.pack), func(t *testing.T) {
			pack := semreg.PackRef{ID: "helianthus.pack." + test.pack, Version: test.version}
			ref := semreg.DefinitionRef{Pack: pack, ID: test.id, Version: test.version}
			unit := semreg.DefinitionRef{Pack: pack, ID: test.unit, Version: test.version}
			field, ok := registry.Field(ref)
			if !ok || field.Ref != ref || field.ValueKind != semreg.ValueQuantity || field.CanonicalUnit == nil || *field.CanonicalUnit != unit {
				t.Fatalf("quantity metadata = %+v, present = %v", field, ok)
			}
			if !reflect.DeepEqual(field.Minimum, test.minimum) || !reflect.DeepEqual(field.Maximum, test.maximum) || field.Symbols != nil {
				t.Fatalf("unexpected declarations: %+v", field)
			}
		})
	}
}

func TestPackFieldMetadataPreservesAbsentDeclarations(t *testing.T) {
	provider := callbackMetadataProvider{PackValidator: pv.New(), metadata: func() semreg.PackMetadata {
		metadata := pv.Metadata()
		for i := range metadata.Fields {
			field := &metadata.Fields[i]
			switch field.Ref.ID {
			case "pv.accuracy.ratio_maximum":
				field.Minimum = semreg.FieldBoundMetadata{}
			case "pv.status.operating":
				field.Symbols = nil
			}
		}
		return metadata
	}}
	registry, err := semreg.NewPackMetadataRegistry(semreg.PackMetadataSource{Validator: provider, Metadata: provider.Metadata()})
	if err != nil {
		t.Fatal(err)
	}
	ref := semreg.DefinitionRef{Pack: provider.Pack(), ID: "pv.accuracy.ratio_maximum", Version: "1.0.0"}
	field, ok := registry.Field(ref)
	if !ok || field.Minimum != (semreg.FieldBoundMetadata{}) || field.Maximum != (semreg.FieldBoundMetadata{Known: true}) {
		t.Fatalf("absent minimum and unbounded maximum = %+v, present = %v", field, ok)
	}
	ref.ID = "pv.status.operating"
	field, ok = registry.Field(ref)
	if !ok || field.ValueKind != semreg.ValueSymbol || field.Symbols != nil || field.CanonicalUnit != nil ||
		field.Minimum != (semreg.FieldBoundMetadata{}) || field.Maximum != (semreg.FieldBoundMetadata{}) {
		t.Fatalf("absent vocabulary or inapplicable quantity declarations = %+v, present = %v", field, ok)
	}
}

func TestPackFieldMetadataCopiesAndChecksProviderDeclarations(t *testing.T) {
	validator := pv.New()
	metadata := pv.Metadata()
	source := semreg.PackMetadataSource{Validator: validator, Metadata: metadata}
	registry, err := semreg.NewPackMetadataRegistry(source)
	if err != nil {
		t.Fatal(err)
	}
	for i := range metadata.Fields {
		field := &metadata.Fields[i]
		switch field.Ref.ID {
		case "pv.energy.generated":
			field.Minimum.Value.Coefficient = "1"
			field.Maximum.Value.Exponent10--
			accepted, _ := registry.Field(field.Ref)
			checkFieldEndpoint(t, accepted.Minimum, semreg.Decimal{Coefficient: "0"}, true)
			checkFieldEndpoint(t, accepted.Maximum, semreg.Decimal{Coefficient: "36", Exponent10: 17}, true)
		case "pv.status.operating":
			field.Symbols[0] = "changed"
			accepted, _ := registry.Field(field.Ref)
			if !reflect.DeepEqual(accepted.Symbols, []string{"generating", "idle", "standby"}) {
				t.Fatalf("source mutation changed registry tokens: %v", accepted.Symbols)
			}
		}
	}
	if _, err := semreg.NewPackMetadataRegistry(source); semreg.ErrorIdentifier(err) != semreg.DefinitionOwnerConflict {
		t.Fatalf("conflicting field declarations: %v", err)
	}
}

func checkFieldEndpoint(t *testing.T, bound semreg.FieldBoundMetadata, value semreg.Decimal, inclusive bool) {
	t.Helper()
	if !bound.Known || bound.Value == nil || *bound.Value != value || bound.Inclusive != inclusive {
		t.Fatalf("endpoint = %+v, want %v with inclusive = %t", bound, value, inclusive)
	}
}

func TestPackFieldMetadataHonorsAdditionalValidatorBounds(t *testing.T) {
	registry, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	const version = "1.0.0"
	for _, test := range []struct {
		packID, id semreg.DefinitionID
		inclusive  bool
	}{
		{"helianthus.pack.evse", "evse.coordination.key.series", true},
		{"helianthus.pack.evse", "evse.coordination.peer.counter", true},
		{"helianthus.pack.evse", "evse.coordination.curve.slot_count_max", true},
		{"helianthus.pack.evse", "evse.coordination.tariff.slot_count_max", true},
		{"helianthus.pack.evse", "evse.coordination.curve.duration", false},
		{"helianthus.pack.thermal", "thermal.room.key_cooling_setpoint", true},
		{"helianthus.pack.thermal", "thermal.dhw.key_temperature_setpoint", true},
	} {
		t.Run(string(test.id), func(t *testing.T) {
			ref := semreg.DefinitionRef{Pack: semreg.PackRef{ID: test.packID, Version: version}, ID: test.id, Version: version}
			field, ok := registry.Field(ref)
			if !ok {
				t.Fatalf("missing field %v", ref)
			}
			checkFieldEndpoint(t, field.Minimum, semreg.Decimal{Coefficient: "0"}, test.inclusive)
			if field.Maximum != (semreg.FieldBoundMetadata{Known: true}) {
				t.Fatalf("maximum metadata = %+v, want explicitly unbounded", field.Maximum)
			}
		})
	}
}

func TestEVSECurveDurationValidatorUsesExclusiveZero(t *testing.T) {
	ref := semreg.DefinitionRef{Pack: evse.New().Pack(), ID: "evse.coordination.curve.duration", Version: "1.0.0"}
	quantity := &semreg.Quantity{Unit: "unit.second", Number: semreg.Decimal{Coefficient: "0"}}
	field := semreg.TypedField{ID: ref.ID, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: quantity}}
	if got := semreg.ErrorIdentifier(evse.New().ValidateField(ref, field)); got != semreg.BoundsExceeded {
		t.Fatalf("zero duration error = %s, want bounds_exceeded", got)
	}
	quantity.Number = semreg.Decimal{Coefficient: "1", Exponent10: -3}
	if err := evse.New().ValidateField(ref, field); err != nil {
		t.Fatalf("positive duration of 0.001 seconds rejected: %v", err)
	}
}
