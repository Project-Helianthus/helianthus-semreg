package graph_test

import (
	"crypto/sha256"
	"encoding/json"
	"reflect"
	"sort"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

// graphVectorsPath is the graph acceptance document this module exercises.
const graphVectorsPath = "../../../fixtures/v1/graph-acceptance-vectors.json"

// graphVectorsDigest is the SHA-256 of that document, kept as bytes so that a
// changed file fails here before any vector runs.
var graphVectorsDigest = [sha256.Size]byte{
	0x1e, 0xc5, 0xea, 0x70, 0xcf, 0x79, 0x39, 0xe5,
	0x6a, 0xc2, 0xbf, 0xdf, 0x87, 0xb8, 0xe4, 0x37,
	0x73, 0x22, 0x09, 0xe5, 0x3b, 0x7f, 0xc3, 0x16,
	0x34, 0xc6, 0x92, 0x9b, 0xfc, 0x2a, 0x56, 0x12,
}

// TestGraphAcceptanceVectorsPin checks the copied bytes and the document
// header: the contract names, the catalog citation recorded in those bytes,
// and the closed operation, coverage and error vocabularies. The catalog
// copy and graph.PinnedDigest are a separate lock.
func TestGraphAcceptanceVectorsPin(t *testing.T) {
	raw := gvReadFixture(t)
	if sha256.Sum256(raw) != graphVectorsDigest {
		t.Fatalf("graph vector copy digest = %x, want %x", sha256.Sum256(raw), graphVectorsDigest)
	}
	doc := gvDecodeDocument(t, raw)
	if doc.Contract != "helianthus.semantic.graph.acceptance/v1" {
		t.Errorf("contract = %q", doc.Contract)
	}
	if doc.KernelContract != string(graph.KernelContract) {
		t.Errorf("kernel_contract = %q, want %q", doc.KernelContract, graph.KernelContract)
	}
	if doc.ElementCatalog.Contract != graph.Contract || doc.ElementCatalog.Path != "api/v1/element-catalog-v1.json" {
		t.Errorf("element_catalog = %+v", doc.ElementCatalog)
	}
	// The recorded digest is the seed the document was written against.
	// Those bytes are pinned above. Validate rejects a citation that is not a digest.
	if err := doc.ElementCatalog.SHA256.Validate(); err != nil {
		t.Errorf("element_catalog.sha256 = %s", doc.ElementCatalog.SHA256)
	}
	if got := gvSortedKeys(gvOperations); !gvEqualStrings(doc.Operations, got) {
		t.Errorf("operations = %v, the harness implements %v", doc.Operations, got)
	}
	ids := map[string]struct{}{}
	for _, vector := range doc.Vectors {
		if _, repeated := ids[vector.ID]; repeated {
			t.Errorf("vector %s is repeated", vector.ID)
		}
		ids[vector.ID] = struct{}{}
	}
	states := map[string]struct{}{}
	for _, state := range doc.PriorStates {
		if _, repeated := states[state.Name]; repeated {
			t.Errorf("prior state %s is repeated", state.Name)
		}
		states[state.Name] = struct{}{}
	}
}

// TestGraphAcceptanceVectors executes every vector of the copied document by
// identifier through the public API: construct_registry, register_catalog,
// apply, assemble_cut, admit, list_resources, traverse, retrieve_lens,
// sum_members and project, with the element catalog registered wherever the
// prior state registers it. A vector whose input carries subject_check is
// pinned with the document and is not executed. No vector is selected by
// identifier.
// Each vector ends in one of three outcomes: it passes; it fails,
// for an operation or assertion the harness does not implement or for any
// outcome no document finding explains; or it ends as a document finding,
// when the kernel refuses a record of the document with exactly the stable
// error of a contract rule that record breaks (vector_findings_test.go).
// Conformance to graph.md section 1 holds only when no vector ends as a
// document finding; the closing log line lists them by rule.
func TestGraphAcceptanceVectors(t *testing.T) {
	doc := gvDecodeDocument(t, gvReadFixture(t))
	states := map[string]gvPriorState{}
	for _, state := range doc.PriorStates {
		states[state.Name] = state
	}
	outcomes := map[string]string{}
	byRule := map[string][]string{}
	coverage := map[string]map[string]bool{}
	pinned := 0
	for _, vector := range doc.Vectors {
		vector := vector
		if gvInputHasSubjectCheck(vector.Input) {
			pinned++
			continue
		}
		var finding []gvFinding
		passed := t.Run(vector.ID, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					if _, stop := r.(gvDocumentFindingStop); !stop {
						panic(r)
					}
				}
			}()
			run, ok := gvOperations[vector.Operation]
			if !ok {
				t.Fatalf("operation %q is not implemented by the vector harness", vector.Operation)
			}
			state, ok := states[vector.PriorState]
			if !ok {
				t.Fatalf("prior state %q is not defined", vector.PriorState)
			}
			c := newVectorCase(t, doc, vector, state)
			defer func() { finding = c.findings }()
			c.checkHeader()
			run(c)
		})
		switch {
		case !passed:
			outcomes[vector.ID] = "fail"
		case len(finding) != 0:
			outcomes[vector.ID] = "document finding"
			byRule[finding[0].rule] = append(byRule[finding[0].rule], vector.ID)
		default:
			outcomes[vector.ID] = "pass"
		}
		for _, area := range vector.Coverage {
			if coverage[area] == nil {
				coverage[area] = map[string]bool{}
			}
			coverage[area][vector.Polarity] = true
		}
	}
	if pinned == 0 {
		t.Error("the copied document pins no subject_check vector")
	}
	if len(outcomes) != len(doc.Vectors)-pinned {
		t.Errorf("executed %d of %d vectors", len(outcomes), len(doc.Vectors)-pinned)
	}
	for _, area := range doc.CoverageIDs {
		if !coverage[area]["positive"] || !coverage[area]["negative"] {
			t.Errorf("coverage %s lacks a positive or a negative vector", area)
		}
	}
	count := map[string][]string{}
	for id, outcome := range outcomes {
		count[outcome] = append(count[outcome], id)
	}
	for _, ids := range count {
		sort.Strings(ids)
	}
	t.Logf("graph vectors: %d executed, %d passed %v, %d failed %v, %d document findings",
		len(outcomes), len(count["pass"]), count["pass"], len(count["fail"]), count["fail"], len(count["document finding"]))
	rules := make([]string, 0, len(byRule))
	for rule := range byRule {
		rules = append(rules, rule)
	}
	sort.Strings(rules)
	for _, rule := range rules {
		sort.Strings(byRule[rule])
		t.Logf("document finding, %d vectors: %s: %v", len(byRule[rule]), rule, byRule[rule])
	}
	gvCheckConformanceReport(t, outcomes, byRule)
}

func gvInputHasSubjectCheck(raw json.RawMessage) bool {
	var input map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &input) != nil {
		return false
	}
	_, ok := input["subject_check"]
	return ok
}

// The two coordination subject vectors exercise the actual graph fact
// validator. The shared graph runner pins abstract subject-check vectors.
func TestVehicleCoordinationSubjectVectors(t *testing.T) {
	var doc struct{ Vectors []gvVector }
	if err := json.Unmarshal(gvReadFixture(t), &doc); err != nil {
		t.Fatal(err)
	}
	registry, err := graph.Enforced(evse.New())
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, vector := range doc.Vectors {
		if vector.ID != "G-POS-COORDINATION-1" && vector.ID != "G-NEG-COORDINATION-1" {
			continue
		}
		count++
		t.Run(vector.ID, func(t *testing.T) {
			var input struct {
				Subject struct {
					Declared []semreg.DefinitionID `json:"declared_qualifiers"`
					Key      []semreg.DefinitionID `json:"key_qualifiers"`
				} `json:"subject_check"`
			}
			var expect gvExpect
			if err := json.Unmarshal(vector.Input, &input); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(vector.Expect, &expect); err != nil {
				t.Fatal(err)
			}
			pack := evse.New().Pack()
			fact := semreg.DefinitionID("evse.coordination.curve.maximum_power")
			subject, ok := catalog.FactSubject(pack, fact)
			if !ok || subject.Kind != "resource.vehicle" || !reflect.DeepEqual(subject.Qualifiers, input.Subject.Declared) {
				t.Fatalf("unexpected catalog subject %+v", subject)
			}
			key := semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: fact}
			for _, id := range input.Subject.Key {
				selector := semreg.Quantity{Number: semreg.Decimal{Coefficient: "1"}, Unit: "unit.one"}
				key.Dimensions = append(key.Dimensions, semreg.Dimension{ID: id, Value: semreg.Value{Kind: semreg.ValueQuantity, Quantity: &selector}})
			}
			vehicle := "vehicle-1"
			key.Dimensions = append(key.Dimensions, semreg.Dimension{ID: subject.Dimension, Value: semreg.Value{Kind: semreg.ValueText, Text: &vehicle}})
			power := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: semreg.Decimal{Coefficient: "37", Exponent10: 2}, Unit: "unit.watt"}}
			err := registry.ValidateFact(key, &power)
			switch expect.Result {
			case "accept":
				if err != nil {
					t.Fatal(err)
				}
			case "reject":
				if semreg.ErrorIdentifier(err) != semreg.InvalidValue {
					t.Fatalf("expected a rejected key shape, got %v", err)
				}
			default:
				t.Fatalf("unexpected vector result %q", expect.Result)
			}
		})
	}
	if count != 2 {
		t.Fatalf("executed %d coordination subject vectors, want 2", count)
	}
}
