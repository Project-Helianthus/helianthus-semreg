package semreg

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func emptySymbolsValue() Value { return Value{Kind: ValueSymbols, Symbols: []Symbol{}} }

func nativeSymbols(count int) []Symbol {
	out := make([]Symbol, count)
	for i := range out {
		out[i] = Symbol{Namespace: "native.test", Token: fmt.Sprintf("member-%03d", i)}
	}
	return out
}

func requireEmptySet(t *testing.T, where string, value Value) {
	t.Helper()
	if value.Kind != ValueSymbols || value.Symbols == nil || len(value.Symbols) != 0 {
		t.Fatalf("%s: %#v is not the empty symbol set", where, value)
	}
	if err := value.Validate(); err != nil {
		t.Fatalf("%s: %v", where, err)
	}
}

func TestSymbolSetContractVectors(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve fixture path")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(source), "..", "..", "fixtures", "v1", "symbol-set-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Contract string `json:"contract"`
		Source   struct {
			Repository string `json:"repository"`
			Path       string `json:"path"`
			SHA256     string `json:"sha256"`
			Selection  string `json:"selection"`
			Count      int    `json:"count"`
		} `json:"source"`
		Vectors []struct {
			ID     string          `json:"id"`
			Input  json.RawMessage `json:"input"`
			Expect struct {
				Result        string  `json:"result"`
				ErrorID       ErrorID `json:"error_id"`
				CanonicalJSON string  `json:"canonical_json"`
			} `json:"expect"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if document.Contract != "helianthus.semantic.kernel.acceptance/v1" || document.Source.Repository != "Project-Helianthus/helianthus-docs-semantic" ||
		document.Source.Path != "api/v1/acceptance-vectors.json" || document.Source.Selection != "K-POS-028,K-NEG-075" ||
		document.Source.Count != 2 || len(document.Vectors) != 2 || Digest("sha256:"+document.Source.SHA256).Validate() != nil {
		t.Fatalf("unexpected fixture manifest: %+v", document.Source)
	}
	for i, id := range []string{"K-POS-028", "K-NEG-075"} {
		vector := document.Vectors[i]
		if vector.ID != id {
			t.Fatalf("vector %d = %s, want %s", i, vector.ID, id)
		}
		t.Run(id, func(t *testing.T) {
			value, err := DecodeValue(vector.Input)
			if vector.Expect.Result == "reject" {
				requireID(t, err, vector.Expect.ErrorID)
				return
			}
			if vector.Expect.Result != "accept" || err != nil {
				t.Fatalf("result %q: %v", vector.Expect.Result, err)
			}
			requireEmptySet(t, "decoded", value)
			encoded, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			canonical, err := canonicalize(encoded)
			if err != nil || string(canonical) != vector.Expect.CanonicalJSON {
				t.Fatalf("canonical JSON = %s, %v; want %s", canonical, err, vector.Expect.CanonicalJSON)
			}
		})
	}
}

func TestSymbolSetHoldsZeroThroughSixtyFourMembers(t *testing.T) {
	for _, count := range []int{0, 1, 64} {
		if err := (Value{Kind: ValueSymbols, Symbols: nativeSymbols(count)}).Validate(); err != nil {
			t.Fatalf("%d members: %v", count, err)
		}
	}
	requireID(t, Value{Kind: ValueSymbols, Symbols: nativeSymbols(65)}.Validate(), BoundsExceeded)
	requireID(t, Value{Kind: ValueSymbols}.Validate(), InvalidValue)
	// The empty set is a payload: a value of another kind cannot carry it.
	truth := true
	requireID(t, Value{Kind: ValueBoolean, Boolean: &truth, Symbols: []Symbol{}}.Validate(), InvalidValue)
}

func TestEmptySymbolSetSurvivesEncodingAndHookCopies(t *testing.T) {
	raw, err := json.Marshal(emptySymbolsValue())
	if err != nil || string(raw) != `{"kind":"symbols","symbols":[]}` {
		t.Fatalf("encoded = %s, %v", raw, err)
	}
	decoded, err := DecodeValue(raw)
	if err != nil {
		t.Fatal(err)
	}
	requireEmptySet(t, "decoded", decoded)

	// An absent payload stays absent, and is refused.
	raw, err = json.Marshal(Value{Kind: ValueSymbols})
	if err != nil || string(raw) != `{"kind":"symbols"}` {
		t.Fatalf("encoded without a set = %s, %v", raw, err)
	}
	_, err = DecodeValue(raw)
	requireID(t, err, InvalidValue)
	_, err = DecodeValue([]byte(`{"kind":"symbols","symbols":null}`))
	requireID(t, err, MissingMember)

	// A set with members keeps the encoding it had.
	raw, err = json.Marshal(Value{Kind: ValueSymbols, Symbols: nativeSymbols(1)})
	if err != nil || string(raw) != `{"kind":"symbols","symbols":[{"namespace":"native.test","token":"member-000","known":false}]}` {
		t.Fatalf("encoded = %s, %v", raw, err)
	}

	value := emptySymbolsValue()
	requireEmptySet(t, "hook value copy", copyHookValue(value))
	field := copyHookField(TypedField{ID: "field.test", Value: value})
	requireEmptySet(t, "hook field copy", field.Value)
	candidate := copyHookCandidate(FactCandidate{Value: &value})
	requireEmptySet(t, "hook candidate copy", *candidate.Value)

	// Every record that carries the value keeps the member.
	candidate = validCandidate("a", true)
	candidate.Value = &value
	encoded, err := CanonicalJSON(candidate)
	if err != nil {
		t.Fatal(err)
	}
	again, err := DecodeFactCandidate(encoded)
	if err != nil {
		t.Fatal(err)
	}
	requireEmptySet(t, "candidate record", *again.Value)
	if !reflect.DeepEqual(candidate, again) {
		t.Fatalf("candidate changed: %#v", again)
	}
}
