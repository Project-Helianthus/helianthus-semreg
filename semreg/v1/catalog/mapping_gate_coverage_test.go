package catalog

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	modbusOwner = "Project-Helianthus/helianthus-modbusreg"
	canOwner    = "Project-Helianthus/helianthus-canbusreg"
	eebusOwner  = "Project-Helianthus/helianthus-eebusreg"
	canSelector = "growatt.bms.low_voltage.can."
	electrical  = "eebus-inbound-v1"
)

type mappingTarget struct {
	FamilyID    string `json:"family_id"`
	Association string `json:"association"`
}

type acceptedGate struct {
	ID          string          `json:"gate"`
	NativeOwner string          `json:"native_owner"`
	Pack        string          `json:"pack"`
	Targets     []mappingTarget `json:"targets"`
}

type acceptedMappingInventory struct {
	Contract        string         `json:"contract"`
	Gates           []acceptedGate `json:"gates"`
	ElectricalFacts []string       `json:"electrical_facts"`
}

type familyDeclaration struct {
	NativeOwner string   `json:"native_owner"`
	FamilyID    string   `json:"family_id"`
	Packs       []string `json:"packs"`
}

type familyIdentity struct{ owner, id string }

type mappingAssociation struct {
	gate, owner string
	mappingTarget
}

// Keep the reviewed associations explicit so an omitted gate, target or
// selector cannot reduce what the inventory asks of the descriptor export.
func checkMappingInventory(gates []acceptedGate) error {
	expected := map[mappingAssociation]string{
		{"growatt-bms-rs485-v202-storage-v1", modbusOwner, mappingTarget{"growatt-bms-rs485-v202", "growatt.bms.rs485.1xsxxp.v2_02.readonly.v1"}}: packStorage,
		{"huawei-gateway-meter-infrastructure-v1", modbusOwner, mappingTarget{"huawei-smartlogger", "smartlogger"}}:                               packInfrastructure,
		{"huawei-gateway-meter-infrastructure-v1", modbusOwner, mappingTarget{"huawei-sdongle", "sdongle"}}:                                       packInfrastructure,
		{"huawei-gateway-meter-infrastructure-v1", modbusOwner, mappingTarget{"huawei-emma", "emma"}}:                                             packInfrastructure,
		{"huawei-luna2000-storage-v1", modbusOwner, mappingTarget{"huawei-emma", "huawei.luna2000/site_battery_soc"}}:                             packStorage,
		{"huawei-luna2000-storage-v1", modbusOwner, mappingTarget{"huawei-sdongle", "huawei.luna2000/plant_battery_power"}}:                       packStorage,
		{"huawei-sun2000-pv-v1", modbusOwner, mappingTarget{"huawei-smartlogger", "huawei.sun2000.m3.monitoring-readonly@1.0.0"}}:                 packPV,
		{"huawei-sun2000-pv-v1", modbusOwner, mappingTarget{"huawei-sdongle", "huawei.sun2000.m1.monitoring-readonly@1.0.0"}}:                     packPV,
		{"tesla-gen3-wc3-24443-evse-current-limit-v1", modbusOwner, mappingTarget{"tesla-gen3-evse", "wc3_24_44_3"}}:                              packEVSE,
		{"growatt-bms-can-storage", canOwner, mappingTarget{"growatt-bms-can-v104", canSelector + "v1_04"}}:                                       packStorage,
		{"growatt-bms-can-storage", canOwner, mappingTarget{"growatt-bms-can-pcs", canSelector + "pcs.standard"}}:                                 packStorage,
		{"growatt-bms-can-storage", canOwner, mappingTarget{"growatt-bms-can-pcs", canSelector + "pcs.extended"}}:                                 packStorage,
		{"growatt-bms-can-storage", canOwner, mappingTarget{"growatt-bms-can-pcs", canSelector + "pcs.gauge"}}:                                    packStorage,
		{"growatt-bms-can-storage", canOwner, mappingTarget{"growatt-bms-can-pcs", canSelector + "pcs.parallel"}}:                                 packStorage,
		{"growatt-bms-can-storage", canOwner, mappingTarget{"growatt-bms-can-link", canSelector + "link"}}:                                        packStorage,
		{"thermal.mapping.gree.vrf", canOwner, mappingTarget{"gree-vrf-can", "thermal.mapping.gree.vrf"}}:                                         packThermal,
		{electrical, eebusOwner, mappingTarget{"eebus-inbound", "driver/inbound"}}:                                                                "", // Resolved from exact fact IDs.
		{"thermal.mapping.eebus", eebusOwner, mappingTarget{"eebus-inbound", "thermal.mapping.eebus"}}:                                            packThermal,
	}
	for _, gate := range gates {
		for _, target := range gate.Targets {
			key := mappingAssociation{gate.ID, gate.NativeOwner, target}
			ref, ok := expected[key]
			if !ok {
				return fmt.Errorf("unexpected or repeated mapping association %+v", key)
			}
			if gate.Pack != ref {
				return fmt.Errorf("%s: pack %q, want %q", gate.ID, gate.Pack, ref)
			}
			delete(expected, key)
		}
	}
	if len(expected) != 0 {
		return fmt.Errorf("missing mapping associations (with pack references): %v", expected)
	}
	return nil
}

func resolveElectricalPacks(facts []string, elements []graph.Element) (map[string]int, error) {
	packs := make(map[string]int)
	for _, fact := range facts {
		var ref string
		for _, element := range elements {
			if string(element.Ref.ID) != fact {
				continue
			}
			definition, ok := element.Ref.DefinitionRef()
			if ref != "" || !ok || element.ElementKind != graph.KindFact {
				return nil, fmt.Errorf("electrical fact %s has no unique pack fact owner", fact)
			}
			ref = string(definition.Pack.ID) + "@" + string(definition.Pack.Version)
		}
		if ref == "" {
			return nil, fmt.Errorf("electrical fact %s has no exact catalog ID", fact)
		}
		packs[ref]++
	}
	return packs, nil
}

func checkDeclaredMappingPacks(declared []familyDeclaration, gates []acceptedGate, electricalPacks map[string]int) error {
	families := make(map[familyIdentity][]familyDeclaration)
	for _, family := range declared {
		key := familyIdentity{family.NativeOwner, family.FamilyID}
		families[key] = append(families[key], family)
	}
	for _, gate := range gates {
		required := []string{gate.Pack}
		if gate.ID == electrical {
			required = nil
			for ref := range electricalPacks {
				required = append(required, ref)
			}
			slices.Sort(required)
		}
		for _, target := range gate.Targets {
			matches := families[familyIdentity{gate.NativeOwner, target.FamilyID}]
			if len(matches) != 1 {
				return fmt.Errorf("%s/%s: found %d declarations for %s/%s, want one", gate.ID, target.Association, len(matches), gate.NativeOwner, target.FamilyID)
			}
			for _, ref := range required {
				if !slices.Contains(matches[0].Packs, ref) {
					return fmt.Errorf("%s/%s: %s/%s requires %s, declares %v", gate.ID, target.Association, gate.NativeOwner, target.FamilyID, ref, matches[0].Packs)
				}
			}
		}
	}
	return nil
}

func readMappingFixture(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "mapping-gates", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func loadMappingInventory(t *testing.T) acceptedMappingInventory {
	t.Helper()
	var inventory acceptedMappingInventory
	readMappingFixture(t, "accepted-mappings.json", &inventory)
	if inventory.Contract != "helianthus.test.accepted-mappings/v1" {
		t.Fatalf("mapping inventory contract: %q", inventory.Contract)
	}
	if err := checkMappingInventory(inventory.Gates); err != nil {
		t.Fatal(err)
	}
	return inventory
}

func loadMappingDeclarations(t *testing.T) []familyDeclaration {
	t.Helper()
	var export struct {
		Contract string `json:"contract"`
		Sources  []struct {
			Families []familyDeclaration `json:"families"`
		} `json:"sources"`
	}
	readMappingFixture(t, "factory-descriptors.json", &export)
	if export.Contract != "helianthus.test.factory-descriptors/v1" {
		t.Fatalf("factory descriptor export contract: %q", export.Contract)
	}
	var declared []familyDeclaration
	for _, source := range export.Sources {
		declared = append(declared, source.Families...)
	}
	local, _ := load(t)
	for _, family := range local.Families {
		declared = append(declared, familyDeclaration{family.NativeOwner, family.FamilyID, family.Packs()})
	}
	return declared
}

func TestRegisteredFamiliesCoverAcceptedMappingGates(t *testing.T) {
	inventory := loadMappingInventory(t)
	facts := inventory.ElectricalFacts
	if !slices.IsSorted(facts) || len(slices.Compact(slices.Clone(facts))) != len(facts) {
		t.Fatal("electrical fact IDs must be sorted and unique")
	}
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	packs, err := resolveElectricalPacks(facts, catalog.Elements())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{packEVSE: 40, packInfrastructure: 8, packPV: 8, packStorage: 4}
	if !maps.Equal(packs, want) {
		t.Fatalf("electrical fact owners = %v, want %v", packs, want)
	}
	if err := checkDeclaredMappingPacks(loadMappingDeclarations(t), inventory.Gates, packs); err != nil {
		t.Fatal(err)
	}
	t.Logf("checked 9 Modbus associations, 6 Growatt CAN selectors, the Gree VRF CAN thermal correspondence, electrical fact owners %v and the separate qualified eeBUS thermal mapping", packs)
}

func TestMappingInventoryDetectsMissingAndMisassociatedMappings(t *testing.T) {
	gates := loadMappingInventory(t).Gates
	for index, gate := range gates {
		t.Run("omit gate/"+gate.ID, func(t *testing.T) {
			without := slices.Delete(slices.Clone(gates), index, index+1)
			if err := checkMappingInventory(without); err == nil || !strings.Contains(err.Error(), "missing mapping associations") {
				t.Fatalf("omitted gate %s: %v", gate.ID, err)
			}
		})
		for targetIndex, target := range gate.Targets {
			t.Run("omit association/"+gate.ID+"/"+target.Association, func(t *testing.T) {
				changed := slices.Clone(gates)
				changed[index].Targets = slices.Delete(slices.Clone(gate.Targets), targetIndex, targetIndex+1)
				if err := checkMappingInventory(changed); err == nil || !strings.Contains(err.Error(), "missing mapping associations") {
					t.Fatalf("omitted target %+v: %v", target, err)
				}
			})
		}
	}

	gauge := mappingTarget{"growatt-bms-can-pcs", canSelector + "pcs.gauge"}
	for _, tc := range []struct {
		name   string
		mutate func(*acceptedGate, *mappingTarget)
		want   string
	}{
		{"gate ID", func(g *acceptedGate, _ *mappingTarget) { g.ID += "-other" }, "unexpected or repeated"},
		{"native owner", func(g *acceptedGate, _ *mappingTarget) { g.NativeOwner = modbusOwner }, "unexpected or repeated"},
		// V104 and PCS both declare Storage 1.1.0. Only PCS has the gauge selector.
		{"family ID", func(_ *acceptedGate, m *mappingTarget) { m.FamilyID = "growatt-bms-can-v104" }, "unexpected or repeated"},
		{"selector", func(_ *acceptedGate, m *mappingTarget) { m.Association += ".other" }, "unexpected or repeated"},
		{"pack ID", func(g *acceptedGate, _ *mappingTarget) { g.Pack = "helianthus.pack.pv@1.1.0" }, "want "},
		{"pack version", func(g *acceptedGate, _ *mappingTarget) { g.Pack = "helianthus.pack.storage@1.0.0" }, "want "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := slices.Clone(gates)
			for i, gate := range changed {
				if j := slices.Index(gate.Targets, gauge); j >= 0 {
					changed[i].Targets = slices.Clone(gate.Targets)
					tc.mutate(&changed[i], &changed[i].Targets[j])
				}
			}
			if err := checkMappingInventory(changed); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("result %v, want diagnostic %q", err, tc.want)
			}
		})
	}
}

func TestMappingPackInclusionUsesExactFamilyAndPack(t *testing.T) {
	target := mappingTarget{"growatt-bms-can-v104", canSelector + "v1_04"}
	gates := []acceptedGate{{"growatt-bms-can-storage", canOwner, packStorage, []mappingTarget{target}}}
	applicable := familyDeclaration{canOwner, target.FamilyID, []string{packStorage}}
	wrongOwner := familyDeclaration{modbusOwner, target.FamilyID, applicable.Packs}
	wrongFamily := familyDeclaration{canOwner, "growatt-bms-can-pcs", applicable.Packs}
	for _, tc := range []struct {
		name     string
		declared []familyDeclaration
		want     string
	}{
		{"missing family", nil, "found 0 declarations"},
		{"duplicate family", []familyDeclaration{applicable, applicable}, "found 2 declarations"},
		{"same pack and family ID with wrong owner", []familyDeclaration{wrongOwner}, "found 0 declarations"},
		{"same pack and owner with wrong family ID", []familyDeclaration{wrongFamily}, "found 0 declarations"},
		{"missing pack", []familyDeclaration{{canOwner, target.FamilyID, []string{packPV}}, wrongFamily}, "requires " + packStorage},
		{"wrong pack version", []familyDeclaration{{canOwner, target.FamilyID, []string{"helianthus.pack.storage@1.0.0"}}}, "requires " + packStorage},
		{"additional valid families and pack", []familyDeclaration{{canOwner, target.FamilyID, []string{packPV, packStorage}}, wrongOwner, wrongFamily}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkDeclaredMappingPacks(tc.declared, gates, nil)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("result %v, want diagnostic %q", err, tc.want)
			}
		})
	}
}
