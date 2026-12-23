package tree_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestCatalogFieldMetadataCanonicalReadFromSameCut(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	frozen, err := cut.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	newest, err := w.tree.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := semreg.CanonicalJSON(frozen)
	if err != nil {
		t.Fatal(err)
	}
	again, err := semreg.CanonicalJSON(newest)
	if err != nil || !bytes.Equal(wire, again) {
		t.Fatalf("frozen and newest catalog results differ: %v", err)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(wire, &envelope); err != nil {
		t.Fatal(err)
	}
	keys := []string{"digest", "status", "planes", "lenses", "entries", "field_metadata"}
	if len(envelope) != len(keys) {
		t.Fatalf("catalog envelope has %d members, want %d", len(envelope), len(keys))
	}
	for _, key := range keys {
		if _, ok := envelope[key]; !ok {
			t.Errorf("catalog envelope missing %q", key)
		}
	}
	var read struct {
		Digest        semreg.Digest     `json:"digest"`
		Entries       []json.RawMessage `json:"entries"`
		FieldMetadata []json.RawMessage `json:"field_metadata"`
	}
	if err := json.Unmarshal(wire, &read); err != nil {
		t.Fatal(err)
	}
	if read.Digest != graph.PinnedDigest || len(read.Entries) != 2089 || len(read.FieldMetadata) != 1279 {
		t.Fatalf("catalog digest %s, entries %d, metadata %d", read.Digest, len(read.Entries), len(read.FieldMetadata))
	}
	checkCatalogOperationFields(t, frozen.Entries, frozen.FieldMetadata)
	fixture, err := os.ReadFile("testdata/evse_curve_duration_field_metadata.json")
	if err != nil {
		t.Fatal(err)
	}
	var duration bytes.Buffer
	if err := json.Compact(&duration, fixture); err != nil {
		t.Fatal(err)
	}
	found := map[semreg.DefinitionID]string{}
	for _, raw := range read.FieldMetadata {
		var row struct {
			Definition semreg.DefinitionRef `json:"definition"`
			Unit       json.RawMessage      `json:"unit"`
			Minimum    json.RawMessage      `json:"minimum"`
			Maximum    json.RawMessage      `json:"maximum"`
		}
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		switch row.Definition.ID {
		case "pv.energy.generated":
			found[row.Definition.ID] = string(row.Maximum)
			if got, want := string(row.Minimum), `{"inclusive":true,"state":"declared","value":{"coefficient":"0","exponent10":0}}`; got != want {
				t.Errorf("PV energy minimum = %s, want %s", got, want)
			}
		case "evse.coordination.curve.duration":
			found[row.Definition.ID] = string(raw)
		case "evse.coordination.curve.slot_count_max":
			found[row.Definition.ID] = string(row.Unit)
		case "storage.setpoint.active":
			found[row.Definition.ID] = string(row.Minimum)
		}
	}
	want := map[semreg.DefinitionID]string{
		"pv.energy.generated":                    `{"inclusive":true,"state":"declared","value":{"coefficient":"36","exponent10":17}}`,
		"evse.coordination.curve.duration":       duration.String(),
		"evse.coordination.curve.slot_count_max": `{"ref":{"id":"unit.one","pack":{"id":"helianthus.pack.evse","version":"1.0.0"},"version":"1.0.0"},"state":"declared"}`,
		"storage.setpoint.active":                `{"state":"not_applicable"}`,
	}
	if !reflect.DeepEqual(found, want) {
		t.Fatalf("metadata endpoints = %v, want %v", found, want)
	}
	checkCatalogFieldUnits(t, frozen.FieldMetadata)
	for _, row := range frozen.FieldMetadata {
		if row.Definition.ID == "pv.energy.generated" {
			row.Unit.Ref.ID = "unit.watt"
			row.Minimum.Value.Coefficient = "-1"
			*row.Minimum.Inclusive = false
			row.Maximum.Value.Coefficient = "1"
			*row.Maximum.Inclusive = false
		}
		if row.Definition.ID == "pv.status.operating" {
			want := []graph.CatalogFieldSymbol{
				{Namespace: "pv.status.operating", Token: "generating"},
				{Namespace: "pv.status.operating", Token: "idle"},
				{Namespace: "pv.status.operating", Token: "standby"},
			}
			if row.Symbols.State != graph.FieldMetadataDeclared || !reflect.DeepEqual(row.Symbols.Values, want) {
				t.Fatalf("PV operating vocabulary = %+v, want %v", row.Symbols, want)
			}
			row.Symbols.Values[0].Token = "changed"
		}
	}
	frozen.FieldMetadata[0] = graph.CatalogFieldMetadata{}
	reread, err := cut.Catalog(ctx)
	if err != nil || !reflect.DeepEqual(reread.FieldMetadata, newest.FieldMetadata) {
		t.Fatalf("mutating returned metadata changed the cut: %v", err)
	}
}

// checkCatalogFieldUnits reads the unit of each of the eight quantities. The
// tariff threshold is in the unit of its tariff, which the unit basis of that
// tariff states, so the definition itself declares none.
func checkCatalogFieldUnits(t *testing.T, metadata []graph.CatalogFieldMetadata) {
	t.Helper()
	declared := func(pack semreg.DefinitionID, version semreg.SemanticVersion, unit semreg.DefinitionID) graph.CatalogFieldUnit {
		return graph.CatalogFieldUnit{State: graph.FieldMetadataDeclared, Ref: &semreg.DefinitionRef{
			Pack: semreg.PackRef{ID: pack, Version: version}, ID: unit, Version: version}}
	}
	want := map[semreg.DefinitionID]graph.CatalogFieldUnit{
		"storage.state.time_remaining":        declared("helianthus.pack.storage", "1.1.0", "unit.second"),
		"storage.state.time_to_full":          declared("helianthus.pack.storage", "1.1.0", "unit.second"),
		"evse.vehicle.approximate_efficiency": declared("helianthus.pack.evse", "1.0.0", "unit.metre_per_joule"),
		"infrastructure.ac.harmonic_current":  declared("helianthus.pack.infrastructure", "1.0.0", "unit.ampere"),
		"infrastructure.ac.harmonic_phase":    declared("helianthus.pack.infrastructure", "1.0.0", "unit.radian"),
		"energy.grid.carbon_intensity":        declared("helianthus.pack.energy_management", "1.0.0", "unit.kilogram_per_joule"),
		"energy.grid.local_carbon_intensity":  declared("helianthus.pack.energy_management", "1.0.0", "unit.kilogram_per_joule"),
		"energy.tariff.component_threshold":   {State: graph.FieldMetadataUnknown},
	}
	found := map[semreg.DefinitionID]graph.CatalogFieldUnit{}
	for _, row := range metadata {
		if _, ok := want[row.Definition.ID]; ok {
			found[row.Definition.ID] = row.Unit
		}
	}
	if !reflect.DeepEqual(found, want) {
		got, _ := json.Marshal(found)
		t.Fatalf("field units = %s", got)
	}
}

func checkCatalogOperationFields(t *testing.T, entries []graph.Element, metadata []graph.CatalogFieldMetadata) {
	t.Helper()
	definitions := make(map[semreg.DefinitionRef]bool, len(metadata))
	for _, row := range metadata {
		if definitions[row.Definition] {
			t.Errorf("duplicate field metadata for %v", row.Definition)
		}
		definitions[row.Definition] = true
	}
	operationFields := map[semreg.DefinitionRef]bool{}
	for _, element := range entries {
		if element.Operation == nil {
			continue
		}
		for _, operand := range append([]graph.ElementRef{element.Operation.Argument}, element.Operation.Parameters...) {
			if ref, isPack := operand.DefinitionRef(); isPack {
				operationFields[ref] = true
			}
		}
	}
	for ref := range operationFields {
		if !definitions[ref] {
			t.Errorf("missing operation argument or parameter declaration for %v", ref)
		}
	}
	if len(operationFields) != 220 {
		t.Errorf("checked %d distinct operation arguments and parameters, want 220", len(operationFields))
	}
}

func TestCatalogFieldMetadataUsesTheServedView(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	decoded, err := graph.Decode(w.cuts.catalog.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	w.cuts.catalog = decoded
	newest, err := w.tree.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := semreg.CanonicalJSON(newest)
	if err != nil {
		t.Fatal(err)
	}
	var read struct {
		FieldMetadata json.RawMessage `json:"field_metadata"`
	}
	if err := json.Unmarshal(wire, &read); err != nil {
		t.Fatal(err)
	}
	if string(read.FieldMetadata) != "[]" {
		t.Fatalf("metadata without a registry = %s", read.FieldMetadata)
	}
	frozen, err := cut.Catalog(ctx)
	if err != nil || len(frozen.FieldMetadata) == 0 || frozen.Digest != newest.Digest {
		t.Fatalf("retained catalog digest %s and metadata count %d after replacing newest view: %v",
			frozen.Digest, len(frozen.FieldMetadata), err)
	}
}
