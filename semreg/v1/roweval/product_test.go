package roweval

import (
	"encoding/binary"
	"reflect"
	"testing"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
)

func productFixture(t *testing.T, current int16) (Table[string], Acquired[string]) {
	t.Helper()
	defs := storage.New().Definitions()
	field := func(id v1.DefinitionID) v1.DefinitionRef {
		t.Helper()
		for _, f := range defs.Fields {
			if f.ID == id {
				return f
			}
		}
		t.Fatalf("missing storage field %s", id)
		return v1.DefinitionRef{}
	}
	service := v1.DefinitionRef{Pack: defs.Pack, ID: "storage.service.pack", Version: defs.Pack.Version}
	dims := map[v1.DefinitionID]string{"storage.dimension.pack": "pack"}
	read := func(id v1.DefinitionID, unit v1.DefinitionID) *ReadRow {
		return &ReadRow{Fact: field(id), Unit: unit, Policy: "policy.synthetic", Dimensions: dims}
	}
	q := [2]ProductOperand{
		{Fact: field("storage.pack.voltage"), Unit: "unit.volt"},
		{Fact: field("storage.pack.current"), Unit: "unit.ampere"},
	}
	product := read("storage.pack.power", "unit.watt")
	product.Product = &q
	native := []NativeRow[string]{
		{ID: "voltage", At: "voltage", Unit: "V", Wire: layout(0, 16, "u", "le"),
			Decode: Convert{Numeric: &Affine{Num: 1, Den: 10}}},
		{ID: "current", At: "current", Unit: "A", Wire: layout(16, 16, "s", "le"),
			Decode: Convert{Numeric: &Affine{Num: 1, Den: 100}}},
	}
	tab := Table[string]{Native: native, Bindings: []BindingRow{
		{NativeID: "current", SubjectRole: "pack", Service: service, Read: product},
	}}
	source := Table[string]{Native: native, Bindings: []BindingRow{
		{NativeID: "voltage", SubjectRole: "pack", Service: service, Read: read(q[0].Fact.ID, q[0].Unit)},
		{NativeID: "current", SubjectRole: "pack", Service: service, Read: read(q[1].Fact.ID, q[1].Unit)},
	}}
	observation := ev(t, "synthetic observation")
	template := inferredTemplate("policy.synthetic", observation)
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint16(payload, 523)
	binary.LittleEndian.PutUint16(payload[2:], uint16(current))
	a := Acquired[string]{
		Selector: "current", Payload: payload, Template: template,
		Receipt:     Receipt{template.Times.ReceivedAt, template.Times.ReceiptMonotonic},
		Roles:       Roles{Subjects: testRoles("pack").Subjects, Catalog: []v1.DefinitionIndex{defs}},
		Descriptors: testDescriptors(func(string) (int, bool) { return 4, true }),
		Observation: observation,
	}
	for i, selector := range []string{"voltage", "current"} {
		operand := a
		operand.Selector = selector
		operand.Template = observedTemplate("policy.synthetic", observation)
		operand.Template.CandidateID = v1.CandidateID("candidate." + selector)
		operand.Template.Revision = []v1.Uint64{"3", "7"}[i]
		got := mustEvaluate(t, source, operand)
		if got.Candidate == nil {
			t.Fatalf("no native read for %s: %+v", selector, got)
		}
		a.ProductInputs[i] = got.Candidate
	}
	return tab, a
}

func TestReadProductPower(t *testing.T) {
	for _, tc := range []struct {
		name    string
		current int16
		watts   string
	}{
		{"charging", 425, "222.275"}, {"discharging", -425, "-222.275"}, {"zero", 0, "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab, a := productFixture(t, tc.current)
			if err := ValidateTable(tab, a.Descriptors, a.Roles); err != nil {
				t.Fatal(err)
			}
			got := mustEvaluate(t, tab, a)
			if got.Reason != "" || got.Candidate == nil || got.Subject == nil || got.Native == nil {
				t.Fatalf("missing product: %+v", got)
			}
			candidate := got.Candidate
			key := v1.FactKey{PackID: "helianthus.pack.storage", PackVersion: "1.1.0", FactID: "storage.pack.power",
				Dimensions: []v1.Dimension{textDimension("storage.dimension.pack", "pack")}}
			if !reflect.DeepEqual(candidate.Key, key) || !reflect.DeepEqual(candidate.Value, quantity(dec(tc.watts), "unit.watt")) {
				t.Fatalf("product key %+v and value %+v", candidate.Key, candidate.Value)
			}
			if err := storage.New().ValidateFact(candidate.Key, candidate.Value); err != nil {
				t.Fatal(err)
			}
			path := v1.SourcePathRef{BindingID: "binding.synthetic", SourceID: "source.synthetic", SourceEpochID: "epoch.synthetic", DriverGeneration: "2"}
			want := &v1.Derivation{
				Algorithm: a.Template.Derivation.Algorithm, Version: a.Template.Derivation.Version,
				Inputs: []v1.DerivationInput{
					{CandidateID: "candidate.current", CandidateRevision: "7", SourcePaths: []v1.SourcePathRef{path}},
					{CandidateID: "candidate.voltage", CandidateRevision: "3", SourcePaths: []v1.SourcePathRef{path}},
				},
				Evidence: []v1.EvidenceRef{a.Observation},
			}
			if candidate.Origin.Kind != v1.OriginDerived || candidate.Quality.Assertion != v1.AssertionInferred ||
				!reflect.DeepEqual(candidate.Derivation, want) || !reflect.DeepEqual(candidate.Times, a.Template.Times) {
				t.Fatalf("product lineage: %+v, derivation %+v", candidate, candidate.Derivation)
			}
			if reflect.DeepEqual(a.Template.Derivation, want) || got.Native.RowID != "current" {
				t.Fatal("product overwrote its template or discarded the native result")
			}
		})
	}
}

func TestReadProductRejectsMissingOrMismatchedOperands(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Acquired[string])
	}{
		{"missing voltage", func(p *Acquired[string]) { p.ProductInputs[0] = nil }},
		{"missing current", func(p *Acquired[string]) { p.ProductInputs[1] = nil }},
		{"missing observation", func(p *Acquired[string]) { p.Observation = v1.EvidenceRef{} }},
		{"different observation with same receipt", func(p *Acquired[string]) {
			p.ProductInputs[1].Evidence = []v1.EvidenceRef{ev(t, "different observation")}
		}},
		{"observation owner", func(p *Acquired[string]) { p.ProductInputs[1].Evidence[0].Owner = "test.other" }},
		{"observation kind", func(p *Acquired[string]) { p.ProductInputs[1].Evidence[0].Kind = "test.other" }},
		{"observation contract", func(p *Acquired[string]) { p.ProductInputs[1].Evidence[0].Contract = "test.native/v2" }},
		{"observation access", func(p *Acquired[string]) { p.ProductInputs[1].Evidence[0].Access = v1.EvidenceAccessAuthorized }},
		{"observation redaction", func(p *Acquired[string]) { p.ProductInputs[1].Evidence[0].Redaction = v1.RedactionMetadataOnly }},
		{"both inputs from a different observation", func(p *Acquired[string]) {
			older := ev(t, "another observation with equal receipt")
			p.ProductInputs[0].Evidence[0], p.ProductInputs[1].Evidence[0] = older, older
		}},
		{"binding", func(p *Acquired[string]) {
			id := v1.NativeBindingID("binding.other")
			p.ProductInputs[1].BindingID, p.ProductInputs[1].Origin.BindingID = &id, &id
		}},
		{"source", func(p *Acquired[string]) { p.ProductInputs[1].Origin.SourceID = ptr(v1.SourceID("source.other")) }},
		{"source epoch", func(p *Acquired[string]) {
			id := v1.SourceEpochID("epoch.other")
			p.ProductInputs[1].SourceEpochID, p.ProductInputs[1].Origin.SourceEpochID = &id, &id
		}},
		{"generation", func(p *Acquired[string]) { p.ProductInputs[1].DriverGeneration = ptr(v1.Uint64("3")) }},
		{"wall receipt tick", func(p *Acquired[string]) { p.ProductInputs[1].Times.ReceivedAt.UnixNanoseconds = "101" }},
		{"wall receipt clock", func(p *Acquired[string]) { p.ProductInputs[1].Times.ReceivedAt.ClockID = "clock.other" }},
		{"wall receipt uncertainty", func(p *Acquired[string]) { p.ProductInputs[1].Times.ReceivedAt.UncertaintyNS = "5" }},
		{"monotonic receipt tick", func(p *Acquired[string]) { p.ProductInputs[1].Times.ReceiptMonotonic.Nanoseconds = "101" }},
		{"monotonic receipt epoch", func(p *Acquired[string]) { p.ProductInputs[1].Times.ReceiptMonotonic.ClockEpochID = "clock:other" }},
		{"operand pack", func(p *Acquired[string]) { p.ProductInputs[1].Key.PackID = "helianthus.pack.pv" }},
		{"operand pack version", func(p *Acquired[string]) { p.ProductInputs[1].Key.PackVersion = "1.0.0" }},
		{"operand fact", func(p *Acquired[string]) { p.ProductInputs[1].Key.FactID = "storage.state.soc" }},
		{"operand dimension id", func(p *Acquired[string]) { p.ProductInputs[1].Key.Dimensions[0].ID = "storage.dimension.interface" }},
		{"different pack subject", func(p *Acquired[string]) { p.ProductInputs[1].Key.Dimensions[0].Value.Text = ptr("other") }},
		{"operand dimension kind", func(p *Acquired[string]) {
			p.ProductInputs[1].Key.Dimensions[0].Value = v1.Value{Kind: v1.ValueBoolean, Boolean: ptr(false)}
		}},
		{"operand unit", func(p *Acquired[string]) { p.ProductInputs[1].Value.Quantity.Unit = "unit.volt" }},
		{"operand kind", func(p *Acquired[string]) {
			p.ProductInputs[1].Value = &v1.Value{Kind: v1.ValueBoolean, Boolean: ptr(false)}
		}},
		{"unavailable current", func(p *Acquired[string]) { p.ProductInputs[1].Quality.Availability = v1.AvailabilityUnavailable }},
		{"duplicate candidate", func(p *Acquired[string]) { p.ProductInputs[1].CandidateID = p.ProductInputs[0].CandidateID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab, a := productFixture(t, 425)
			tc.mutate(&a)
			got := mustEvaluate(t, tab, a)
			if got.Reason != ReasonProductOperand || got.Candidate != nil || got.Subject != nil || got.Native == nil {
				t.Fatalf("product was not withheld with its native result preserved: %+v", got)
			}
		})
	}
}

func TestReadProductRequiresProductInputs(t *testing.T) {
	tab, a := productFixture(t, 425)
	a.ProductInputs = [2]*v1.FactCandidate{}
	a.Inputs = []Input{{Payload: a.Payload, Receipt: a.Receipt}}
	got := mustEvaluate(t, tab, a)
	if got.Reason != ReasonProductOperand || got.Candidate != nil || got.Native == nil {
		t.Fatalf("extra payload replaced missing product inputs: %+v", got)
	}
}

func TestReadProductRejectsRetimedTemplate(t *testing.T) {
	tab, a := productFixture(t, 425)
	a.Template.Times.ReceiptMonotonic.Nanoseconds = "101"
	got, err := Evaluate(tab, a)
	if inputKind(err) != InputMissingMetadata || got.Candidate != nil || got.Native == nil {
		t.Fatalf("retimed product: %+v, error %v", got, err)
	}
}

func TestReadProductRejectsRounding(t *testing.T) {
	tab, a := productFixture(t, 425)
	a.ProductInputs[0].Value = quantity(dec("0.1"), "unit.volt")
	a.ProductInputs[1].Value = quantity(v1.Decimal{Coefficient: "1", Exponent10: -18}, "unit.ampere")
	got := mustEvaluate(t, tab, a)
	if got.Reason != ReasonConversion || got.Candidate != nil {
		t.Fatalf("sub-decimal product was not withheld: %+v", got)
	}
}

func TestReadProductChecksDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*ReadRow)
		reason Reason
	}{
		{"repeated fact", func(r *ReadRow) { r.Product[1].Fact = r.Product[0].Fact }, ReasonProductOperand},
		{"result as an input", func(r *ReadRow) { r.Product[1].Fact = r.Fact }, ReasonProductOperand},
		{"unknown fact version", func(r *ReadRow) { r.Product[1].Fact.Version = "2.0.0" }, ReasonUnresolvedDef},
		{"missing operand unit", func(r *ReadRow) { r.Product[1].Unit = "" }, ReasonUnit},
		{"single input rounding", func(r *ReadRow) { r.ToRegistry.Round = RoundHalfEven }, ReasonConversion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab, a := productFixture(t, 425)
			tc.mutate(tab.Bindings[0].Read)
			err := ValidateTable(tab, a.Descriptors, a.Roles)
			if te, ok := err.(*TableError); !ok || te.Reason != tc.reason {
				t.Fatalf("table error %v, want %s", err, tc.reason)
			}
			got := mustEvaluate(t, tab, a)
			if got.Reason != tc.reason || got.Candidate != nil {
				t.Fatalf("malformed declaration produced an evaluation %+v, want %s", got, tc.reason)
			}
		})
	}
}
