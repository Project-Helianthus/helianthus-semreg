package graph_test

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const directionVectorsPath = "../../../fixtures/v1/direction-acceptance-vectors.json"

type directionDocument struct {
	Contract       string              `json:"contract"`
	Unit           semreg.DefinitionID `json:"unit"`
	UnstatedReason semreg.DefinitionID `json:"unstated_reason"`
	Devices        []struct {
		Device        string              `json:"device"`
		Element       semreg.DefinitionID `json:"element"`
		SignReference semreg.DefinitionID `json:"sign_reference"`
		PositiveFlow  string              `json:"positive_flow"`
		NegativeFlow  string              `json:"negative_flow"`
	} `json:"devices"`
	Vectors []struct {
		ID     string  `json:"id"`
		Device string  `json:"device"`
		Flow   *string `json:"flow"`
		Source struct {
			PositiveFlow *string `json:"positive_flow"`
			Value        string  `json:"value"`
		} `json:"source"`
		Expect struct {
			Value   string                `json:"value"`
			Reasons []semreg.DefinitionID `json:"reasons"`
			// The target expectations belong to the Matter and eeBUS
			// consumers, which this repository does not hold.
			MatterActivePower *string `json:"matter_active_power"`
			EEBus             string  `json:"eebus"`
		} `json:"expect"`
	} `json:"vectors"`
}

func catalogElement(t *testing.T, catalog *graph.Catalog, id semreg.DefinitionID) graph.Element {
	t.Helper()
	for _, element := range catalog.Elements() {
		if element.Ref.ID == id {
			return element
		}
	}
	t.Fatalf("catalog has no element %s", id)
	return graph.Element{}
}

// canonicalDecimal is the canonical form of an integer vector value.
func canonicalDecimal(value string) semreg.Decimal {
	coefficient := strings.TrimRight(value, "0")
	return semreg.Decimal{Coefficient: coefficient, Exponent10: int32(len(value) - len(coefficient))}
}

// directionLensFact publishes one candidate of a signed element on a resource
// of the element's subject kind and returns the fact the lens retrieval holds.
func directionLensFact(t *testing.T, catalog *graph.Catalog, element graph.Element, value string, reasons []semreg.DefinitionID) (semreg.FactCandidate, graph.LensFact) {
	t.Helper()
	const subject = "resource:subject"
	kind := catalogElement(t, catalog, element.Fact.Subject.Kind)
	parent, resources := "", []semreg.Resource{}
	if kind.ResourceKind.AnchorClass == semreg.AnchorComponent {
		parent = "resource:parent"
		resources = append(resources, slotResource(parent, "resource.inverter", semreg.AnchorEquipment, "", "parent"))
	}
	resources = append(resources, slotResource(subject, string(kind.Ref.ID), kind.ResourceKind.AnchorClass, parent, "subject"))
	pack := element.Ref.Owner.Pack
	key := semreg.FactKey{
		PackID: pack.ID, PackVersion: pack.Version, FactID: element.Ref.ID,
		Dimensions: []semreg.Dimension{{ID: element.Fact.Subject.Dimension.ID, Value: semreg.Value{Kind: semreg.ValueText, Text: text(subject)}}},
	}
	snapshot := cutAsset{id: "asset:direction", resources: resources, facts: []semreg.FactKey{key}}.snapshot(t)
	candidate := &snapshot.Facts[0].Candidates[0]
	candidate.Value = &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{Number: canonicalDecimal(value), Unit: "unit.watt"}}
	candidate.Quality.Reasons = append([]semreg.DefinitionID{}, reasons...)
	sealSnapshot(t, &snapshot)
	published := *candidate
	members := []semreg.Snapshot{snapshot}
	cut, err := graph.AssembleCut(members, catalog, graph.CutComplete)
	if err != nil {
		t.Fatalf("AssembleCut = %v", err)
	}
	result, err := graph.RetrieveLens(lensStore(t, catalog, cut, members), catalog, graph.LensRequest{
		Lens: "lens.energy_flow", Entry: graph.EntryPoint{Kind: graph.EntryResource, Resource: subject},
		Direction: graph.DirectionBoth, Depth: 0, PageSize: 10, Members: members,
	}, lensContext())
	if err != nil {
		t.Fatalf("RetrieveLens = %v", err)
	}
	raw, err := result.CanonicalJSON()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := semreg.Decode[graph.LensResult](raw)
	if err != nil {
		t.Fatalf("decode lens result: %v", err)
	}
	if len(decoded.Facts) != 1 {
		t.Fatalf("lens facts = %+v", decoded.Facts)
	}
	return published, decoded.Facts[0]
}

// TestDirectionAcceptanceVectors runs the direction vectors of the semantic
// contract (graph EN-4) against what this repository holds: the sign reference
// the catalog names for each device, and the value and mark of each vector as
// the lens result serves them. Converting a source value is the driver's work.
func TestDirectionAcceptanceVectors(t *testing.T) {
	raw, err := os.ReadFile(directionVectorsPath)
	if err != nil {
		t.Fatal(err)
	}
	var document directionDocument
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if document.Contract != "helianthus.semantic.direction.acceptance/v1" || document.Unit != "unit.watt" ||
		document.UnstatedReason != semreg.ReasonDirectionUnstated {
		t.Fatalf("vector header: %q %q %q", document.Contract, document.Unit, document.UnstatedReason)
	}
	if len(document.Devices) != 10 || len(document.Vectors) != 50 {
		t.Fatalf("devices %d, vectors %d", len(document.Devices), len(document.Vectors))
	}
	catalog := committedCatalog(t)
	elements := map[string]graph.Element{}
	for _, device := range document.Devices {
		element := catalogElement(t, catalog, device.Element)
		sign := element.Fact.SignReference
		if element.Fact.Direction != graph.DirectionSigned || sign == nil || sign.Relation.ID != device.SignReference {
			t.Fatalf("%s: direction %s, sign reference %+v", device.Element, element.Fact.Direction, sign)
		}
		relation, ok := catalog.Relation(*sign.Relation)
		if !ok || relation.CoreType != graph.CoreSupplies {
			t.Fatalf("%s: sign reference is not a supplies definition", device.Element)
		}
		elements[device.Device] = element
	}
	for _, vector := range document.Vectors {
		t.Run(vector.ID, func(t *testing.T) {
			element, ok := elements[vector.Device]
			if !ok {
				t.Fatalf("unknown device %q", vector.Device)
			}
			published, fact := directionLensFact(t, catalog, element, vector.Expect.Value, vector.Expect.Reasons)
			if !reflect.DeepEqual(fact.Candidates, []semreg.FactCandidate{published}) {
				t.Fatalf("lens candidates = %+v", fact.Candidates)
			}
			if unstated := vector.Source.PositiveFlow == nil; fact.Candidates[0].Quality.DirectionUnstated() != unstated {
				t.Fatalf("direction unstated = %v, want %v", !unstated, unstated)
			}
			if got := fact.Candidates[0].Value.Quantity.Number; got != canonicalDecimal(vector.Expect.Value) {
				t.Fatalf("value = %+v, want %s", got, vector.Expect.Value)
			}
			if fact.Direction != graph.DirectionSigned || fact.Sign == nil || *fact.Sign.Relation != *element.Fact.SignReference.Relation {
				t.Fatalf("lens sign = %s %+v", fact.Direction, fact.Sign)
			}
		})
	}
}

// Every signed entry of the accepted catalog names a supplies definition; no
// entry keeps a source convention (CAT-7).
func TestEverySignedElementNamesItsDirection(t *testing.T) {
	catalog := committedCatalog(t)
	signed := 0
	for _, element := range catalog.Elements() {
		if element.Fact == nil || element.Fact.Direction != graph.DirectionSigned {
			continue
		}
		signed++
		sign := element.Fact.SignReference
		if sign == nil || sign.Relation == nil {
			t.Fatalf("%s names no direction", element.Ref.ID)
		}
		if relation, ok := catalog.Relation(*sign.Relation); !ok || relation.CoreType != graph.CoreSupplies {
			t.Fatalf("%s: %s is not a supplies definition", element.Ref.ID, sign.Relation.ID)
		}
	}
	if signed != 54 {
		t.Fatalf("signed facts = %d, want 54", signed)
	}
}

// The electrical power of an appliance, of its power series and direct control,
// and of a heat generator is positive where it is taken (EN-4).
func TestLoadPowerElementsNameTheLoadDirection(t *testing.T) {
	catalog := committedCatalog(t)
	for _, id := range []string{
		"energy.esa.minimum_power", "energy.esa.maximum_power",
		"energy.esa.adjustment_minimum_power", "energy.esa.adjustment_maximum_power",
		"energy.esa.requested_power", "energy.series.slot_power_nominal",
		"energy.series.slot_power_minimum", "energy.series.slot_power_maximum",
		"energy.series.slot_adjustment_minimum_power", "energy.series.slot_adjustment_maximum_power",
		"energy.direct_control.power", "thermal.measurement.electrical_power",
	} {
		element := catalogElement(t, catalog, semreg.DefinitionID(id))
		sign := element.Fact.SignReference
		if element.Fact.Direction != graph.DirectionSigned || sign == nil || sign.Relation == nil ||
			sign.Relation.ID != "infrastructure.relation.feeder_circuit" {
			t.Errorf("%s: direction %s, sign reference %+v", id, element.Fact.Direction, sign)
		}
	}
}
