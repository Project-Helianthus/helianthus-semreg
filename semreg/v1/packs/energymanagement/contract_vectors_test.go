package energymanagement

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func TestCopiedVectorDefinitionsAreInThePack(t *testing.T) {
	var document map[string]any
	bytes, err := os.ReadFile(unionFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(bytes, &document); err != nil {
		t.Fatal(err)
	}
	definitions := document["catalog"].(map[string]any)["definitions"].(map[string]any)
	for _, entry := range definitions["fields"].([]any) {
		field := entry.(map[string]any)
		id := semreg.DefinitionID(field["id"].(string))
		spec, ok := findField(id)
		if !ok {
			t.Fatalf("missing field %s", id)
		}
		if field["kind"] != string(spec.kind) || field["dimension"] != string(spec.dimension) {
			t.Fatalf("field %s shape", id)
		}
		unit, _ := field["unit"].(string)
		if spec.kind == semreg.ValueQuantity && unit != string(spec.unit) {
			t.Fatalf("field %s unit", id)
		}
	}
	index := index()
	if err := index.Validate(); err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(bytes) != energyManagementFixtureSHA256 {
		t.Fatal("energy management fixture digest")
	}
}

// energyManagementFixtureSHA256 is the SHA-256 of fixtures/v1/energy-management-pack-vectors.json.
var energyManagementFixtureSHA256 = [sha256.Size]byte{
	0x4b, 0x41, 0x25, 0x5d, 0x48, 0xb0, 0x9e, 0x67,
	0x59, 0x05, 0xb2, 0x60, 0xb6, 0x6c, 0x22, 0xc2,
	0x9a, 0x10, 0x0c, 0x49, 0x37, 0x18, 0xaa, 0x1d,
	0x22, 0xaa, 0x20, 0x8a, 0x59, 0x0a, 0x52, 0xe4,
}

func unionFixturePath(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "fixtures", "v1", "energy-management-pack-vectors.json")
}
