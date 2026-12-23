package graph_test

import (
	"slices"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
)

// A string published under an inverter with pv.relation.inverter_string is in
// every lens that shows a DC input of that inverter, and in no lens without
// its relation.
func TestPVStringIsInTheLensesOfTheInverterInputs(t *testing.T) {
	const asset = "asset:pv"
	const inverter, input, str = "resource:inverter", "resource:dc-input", "resource:pv-string"
	catalog := committedCatalog(t)
	source, epoch, binding := sourceOf(asset)
	// The relations are gate-rule relations, so the driver publishes them.
	relationTo := func(id, to string) semreg.RelationInstance {
		return semreg.RelationInstance{
			Definition: semreg.PackElement(semreg.DefinitionRef{Pack: pv.New().Definitions().Pack, ID: semreg.DefinitionID(id), Version: "1.0.0"}),
			From:       inverter, To: semreg.ResourceID(to), State: semreg.LinkQualified,
			BasisClass: semreg.RelationGateRule, Basis: []semreg.EvidenceRef{cutEvidence("gate rule")},
			Origin: nativeOrigin(asset, id), Revision: "1",
		}
	}
	inputRelation := relationTo("pv.relation.inverter_input", input)
	stringRelation := relationTo("pv.relation.inverter_string", str)

	// reached publishes the relations and returns, for each catalog lens, the
	// resources read from the inverter.
	reached := func(t *testing.T, relations ...semreg.RelationInstance) map[semreg.DefinitionID][]string {
		t.Helper()
		c := &vectorCase{t: t, state: gvPriorState{Registry: &gvRegistry{ElementCatalog: "registered"}}}
		p := c.publisher(asset, nil)
		slices.SortFunc(relations, func(a, b semreg.RelationInstance) int {
			if a.Definition.ID < b.Definition.ID {
				return -1
			}
			return 1
		})
		if _, err := p.apply(gvMarshal(t, map[string]any{
			"batch_id": "batch:configuration:1", "asset_id": asset,
			"source_id": "source:configuration", "source_epoch_id": "epoch:configuration",
			"driver_generation": "1", "sequence": "1", "expected_semantic_revision": "0",
			"resource_upserts": []semreg.Resource{
				slotResource(input, "resource.dc_input", semreg.AnchorComponent, inverter, "input"),
				slotResource(inverter, "resource.inverter", semreg.AnchorEquipment, "", "inverter"),
				slotResource(str, "resource.pv_string", semreg.AnchorComponent, inverter, "string"),
			},
		}), nil); err != nil {
			t.Fatalf("publish resources: %v", err)
		}
		snapshot, err := p.apply(gvMarshal(t, map[string]any{
			"batch_id": "batch:driver:1", "asset_id": asset, "source_id": source, "source_epoch_id": epoch,
			"driver_generation": "1", "sequence": "1", "expected_semantic_revision": "1",
			"binding_upserts": []semreg.NativeBinding{{
				BindingID: binding, AssetID: asset, SourceID: source, SourceEpochID: epoch, DriverGeneration: "1",
				NativeResource: cutEvidence("native resource"), State: semreg.BindingCurrent, Revision: "1",
			}},
			"relation_upserts": relations,
		}), nil)
		if err != nil {
			t.Fatalf("publish relations: %v", err)
		}
		members := []semreg.Snapshot{snapshot}
		cut, err := graph.AssembleCut(members, catalog, graph.CutComplete)
		if err != nil {
			t.Fatalf("AssembleCut = %v", err)
		}
		store := lensStore(t, catalog, cut, members)
		out := map[semreg.DefinitionID][]string{}
		for _, lens := range catalog.Lenses() {
			result, err := graph.RetrieveLens(store, catalog, graph.LensRequest{
				Lens: lens.ID, Entry: graph.EntryPoint{Kind: graph.EntryResource, Resource: inverter},
				Direction: graph.DirectionBoth, Depth: 8, PageSize: 100, Members: members,
			}, semreg.EvaluationContext{EvaluatedAt: snapshot.EvaluatedAt, EvaluateMonotonic: snapshot.EvaluateMonotonic})
			if err != nil {
				t.Fatalf("%s: %v", lens.ID, err)
			}
			out[lens.ID] = resourceIDsOf(result)
		}
		return out
	}

	both := reached(t, inputRelation, stringRelation)
	var showInputs []semreg.DefinitionID
	for _, lens := range catalog.Lenses() {
		shows := slices.Contains(both[lens.ID], input)
		if got := slices.Contains(both[lens.ID], str); got != shows {
			t.Errorf("%s: string shown %t, DC input shown %t (%v)", lens.ID, got, shows, both[lens.ID])
		}
		if shows {
			showInputs = append(showInputs, lens.ID)
		}
	}
	t.Logf("lenses that show the DC input and the string: %v", showInputs)
	want := []semreg.DefinitionID{
		"lens.installation_hierarchy", "lens.energy_flow", "lens.equipment_composition", "lens.thermal", "lens.electrical", "lens.diagnostic",
	}
	if !slices.Equal(showInputs, want) {
		t.Errorf("lenses that show the DC input = %v, want %v", showInputs, want)
	}

	for lens, resources := range reached(t, inputRelation) {
		if slices.Contains(resources, str) {
			t.Errorf("%s shows a string that has no relation to the inverter: %v", lens, resources)
		}
	}
}
