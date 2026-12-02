package graph

import (
	"slices"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestElectricalLensResolvesCatalogRelations(t *testing.T) {
	catalog, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	lens, found := lensByID(catalog, "lens.electrical")
	if !found {
		t.Fatal("embedded catalog has no electrical lens")
	}
	relations, err := lensDefinitions(catalog, lens)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(relations, func(ref semreg.DefinitionRef) bool {
		return ref.ID == "evse.relation.evse_connector" && ref.Pack.ID == "helianthus.pack.evse"
	}) {
		t.Fatalf("embedded electrical lens omitted its concrete EVSE relation: %v", relations)
	}
	for _, invalid := range []ElementRef{
		CoreElement("relation.electrical_supply", "2.0.0"),
		CoreElement("resource.evse", "1.0.0"),
	} {
		lens.Relations = append(lens.Relations, invalid)
		if _, err := lensDefinitions(catalog, lens); err == nil || !strings.Contains(err.Error(), string(semreg.MembershipMissing)) {
			t.Errorf("unexpected membership result for %s: %v", invalid, err)
		}
		lens.Relations = lens.Relations[:len(lens.Relations)-1]
	}
}
