package semreg

import (
	"strings"
	"testing"
)

func TestRecordListWire(t *testing.T) {
	const first = `[{"id":"example.first","value":{"boolean":false,"kind":"boolean"}}]`
	const second = `[{"id":"example.second","value":{"kind":"text","text":""}}]`
	for _, tc := range []struct {
		name, records string
		valid         bool
	}{
		{"ordered records", `[` + first + `,` + second + `]`, true},
		{"empty list", `[]`, true},
		{"absent list", `null`, false},
		{"unordered fields", `[[{"id":"example.second","value":{"boolean":true,"kind":"boolean"}},{"id":"example.first","value":{"boolean":false,"kind":"boolean"}}]]`, false},
		{"duplicate field", `[[{"id":"example.first","value":{"boolean":true,"kind":"boolean"}},{"id":"example.first","value":{"boolean":false,"kind":"boolean"}}]]`, false},
		{"nested list", `[[{"id":"example.first","value":{"kind":"records","records":[]}}]]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"kind":"records","records":` + tc.records + `}`
			value, err := DecodeValue([]byte(raw))
			if !tc.valid {
				if err == nil {
					t.Fatal("accepted an invalid record list")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := CanonicalJSON(value)
			if err != nil || string(out) != raw {
				t.Fatalf("canonical encoding = %s, error %v", out, err)
			}
		})
	}
	t.Run("more than 64 records", func(t *testing.T) {
		raw := `{"kind":"records","records":[` + strings.Repeat(first+`,`, 1023) + first + `]}`
		if _, err := DecodeValue([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRecordListHookCopyDetachesScalarFields(t *testing.T) {
	value, err := DecodeValue([]byte(`{"kind":"records","records":[[{"id":"example.first","value":{"boolean":false,"kind":"boolean"}}]]}`))
	if err != nil {
		t.Fatal(err)
	}
	copied := copyHookValue(value)
	(*copied.Records)[0][0].ID = "example.changed"
	*(*copied.Records)[0][0].Value.Boolean = true
	if field := (*value.Records)[0][0]; field.ID != "example.first" || *field.Value.Boolean {
		t.Fatalf("copy changed original field: %+v", field)
	}
}

func TestRecordListBoundsNesting(t *testing.T) {
	list := []FieldRecord{}
	value := Value{Kind: ValueRecords, Records: &list}
	list = append(list, FieldRecord{{ID: "example.first", Value: value}})
	if err := value.Validate(); err == nil {
		t.Fatal("accepted cyclic record nesting")
	}
}

func TestRecordListHookCopyKeepsPresentEmptyValue(t *testing.T) {
	empty := []FieldRecord{}
	copy := copyHookValue(Value{Kind: ValueRecords, Records: &empty})
	if copy.Records == nil || *copy.Records == nil || len(*copy.Records) != 0 {
		t.Fatalf("copy lost explicit empty list: %+v", copy)
	}
	if err := copy.Validate(); err != nil {
		t.Fatal(err)
	}
}
