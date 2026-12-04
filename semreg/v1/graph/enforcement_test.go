package graph_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/infrastructure"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/pv"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func acceptedValidators() []semreg.PackValidator {
	return []semreg.PackValidator{thermal.New(), pv.New(), storage.New(), energymanagement.New(), equipment.New(), evse.New(), infrastructure.New()}
}

// stubValidator registers a fixed definition index. Its hooks accept
// everything; only registration is exercised.
type stubValidator struct{ index semreg.DefinitionIndex }

func (v stubValidator) Pack() semreg.PackRef                             { return v.index.Pack }
func (v stubValidator) Definitions() semreg.DefinitionIndex              { return v.index }
func (stubValidator) ValidateFact(semreg.FactKey, *semreg.Value) error   { return nil }
func (stubValidator) ValidateService(semreg.ServiceInstance) error       { return nil }
func (stubValidator) ValidateCapability(semreg.CapabilityInstance) error { return nil }
func (stubValidator) ValidateField(semreg.DefinitionRef, semreg.TypedField) error {
	return nil
}
func (stubValidator) MatchConstraints(semreg.CapabilityInstance, []semreg.TypedField) error {
	return nil
}
func (stubValidator) EvaluatePredicate(semreg.FactCandidate, semreg.PredicateOp, semreg.Value) (bool, error) {
	return false, nil
}

func refByID(t *testing.T, refs []semreg.DefinitionRef, id semreg.DefinitionID) semreg.DefinitionRef {
	t.Helper()
	for _, ref := range refs {
		if ref.ID == id {
			return ref
		}
	}
	t.Fatalf("no definition %s", id)
	return semreg.DefinitionRef{}
}

func TestGraphEnforcementEmbeddedCatalogIsThePinnedCopy(t *testing.T) {
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Digest() != graph.PinnedDigest || catalog.Digest() != committedCatalog(t).Digest() {
		t.Fatalf("embedded catalog digest %s", catalog.Digest())
	}
	if string(catalog.Bytes()) != string(fixtureBytes(t)) {
		t.Fatal("embedded catalog bytes differ from the fixture")
	}
	again, err := graph.Embedded()
	if err != nil || again.Digest() != catalog.Digest() {
		t.Fatalf("second Embedded = %v", err)
	}
}

// ACT-1: Enforced builds a graph-enforced registry over the accepted packs and
// exposes the pinned digest.
func TestGraphEnforcementEnforcedAcceptsTheAcceptedPacks(t *testing.T) {
	registry, err := graph.Enforced(acceptedValidators()...)
	if err != nil {
		t.Fatal(err)
	}
	if !registry.GraphEnforced() {
		t.Fatal("Enforced registry is not graph-enforced")
	}
	if digest, ok := registry.CatalogDigest(); !ok || digest != graph.PinnedDigest {
		t.Fatalf("catalog digest %q %v", digest, ok)
	}
	for _, validator := range acceptedValidators() {
		single, err := graph.Enforced(validator)
		if err != nil {
			t.Fatalf("Enforced(%s) = %v", validator.Pack().ID, err)
		}
		if !single.GraphEnforced() {
			t.Fatal("single-pack registry is not graph-enforced")
		}
	}
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	kernel, err := semreg.NewGraphPublicationKernel("asset:site", catalog, acceptedValidators()...)
	if err != nil || kernel == nil {
		t.Fatalf("NewGraphPublicationKernel = %v", err)
	}
}

func TestGraphEnforcementStorageCouplingDisposition(t *testing.T) {
	const asset = "asset:energy"
	const inverter, storageInterface = "resource:inverter", "resource:storage-interface"
	ref := semreg.CoreElement("relation.storage_coupling", "1.0.0")
	key := semreg.RelationKey{Definition: ref, From: inverter, To: storageInterface}
	instance := semreg.RelationInstance{
		Definition: ref, From: inverter, To: storageInterface, State: semreg.LinkQualified,
		BasisClass: semreg.RelationConfiguration, Basis: []semreg.EvidenceRef{cutEvidence("storage coupling")},
		Origin: operatorOrigin("coupling"), Revision: "1",
	}

	for _, disposition := range []graph.Disposition{graph.DispositionMember, graph.DispositionUnknown} {
		t.Run(string(disposition), func(t *testing.T) {
			registry := &gvRegistry{ElementCatalog: "registered"}
			if disposition == graph.DispositionUnknown {
				registry.CatalogMutations = []map[string]json.RawMessage{{
					"set_disposition": gvMarshal(t, map[string]any{
						"ref": ref, "disposition": disposition, "reason": "catalog.reason.qualification_review",
						"tracking": "https://github.com/Project-Helianthus/helianthus-docs-semantic/issues/382",
					}),
				}}
			}
			c := &vectorCase{t: t, state: gvPriorState{Registry: registry}}
			p := c.publisher(asset, nil)
			batch := func(sequence, revision string) map[string]any {
				return map[string]any{
					"batch_id": "batch:configuration:" + sequence, "asset_id": asset,
					"source_id": "source:configuration", "source_epoch_id": "epoch:configuration",
					"driver_generation": "1", "sequence": sequence, "expected_semantic_revision": revision,
				}
			}
			initial := batch("1", "0")
			initial["resource_upserts"] = []semreg.Resource{
				slotResource(inverter, "resource.inverter", semreg.AnchorEquipment, "", "inverter"),
				slotResource(storageInterface, "resource.storage_interface", semreg.AnchorComponent, inverter, "storage"),
			}
			if _, err := p.apply(gvMarshal(t, initial), nil); err != nil {
				t.Fatal(err)
			}
			_, beforeBytes, _ := p.current()
			upsert := batch("2", "1")
			upsert["relation_upserts"] = []semreg.RelationInstance{instance}
			qualified, err := p.apply(gvMarshal(t, upsert), nil)
			if disposition == graph.DispositionUnknown {
				_, afterBytes, _ := p.current()
				if semreg.ErrorIdentifier(err) != semreg.MembershipMissing || !bytes.Equal(beforeBytes, afterBytes) {
					t.Fatalf("unknown catalog relation: apply = %v, committed snapshot changed = %t", err, !bytes.Equal(beforeBytes, afterBytes))
				}
				return
			}
			if err != nil || !reflect.DeepEqual(qualified.Relations, []semreg.RelationInstance{instance}) {
				t.Fatalf("member catalog relation: apply = %v, relations = %+v", err, qualified.Relations)
			}
			withdrawal := batch("3", "2")
			withdrawal["relation_withdrawals"] = []semreg.RelationKey{key}
			withdrawn, err := p.apply(gvMarshal(t, withdrawal), nil)
			if err != nil {
				t.Fatal(err)
			}
			result := applyResult{before: qualified, after: withdrawn, batch: p.last}
			for _, name := range []string{"withdrawn_relation_key_absent", "resources_unaffected"} {
				if err := applyAssertions[name](c, result); err != nil {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
}

// G-NEG-ACT-2: a registered pack the catalog does not cover is refused with
// membership_missing, whether its reference is unknown to the catalog or a
// real pack reference carries definitions the catalog does not list.
func TestGraphEnforcementRejectsAnUncoveredPack(t *testing.T) {
	synthetic := semreg.PackRef{ID: "pack.synthetic", Version: "1.0.0"}
	empty := func(pack semreg.PackRef) semreg.DefinitionIndex {
		return semreg.DefinitionIndex{Pack: pack, Fields: []semreg.DefinitionRef{}, Services: []semreg.DefinitionRef{}, Capabilities: []semreg.DefinitionRef{}, Operations: []semreg.DefinitionRef{}, EffectRules: []semreg.DefinitionRef{}}
	}
	unknownPack := empty(synthetic)
	unknownPack.Services = []semreg.DefinitionRef{{Pack: synthetic, ID: "synthetic.service.thing", Version: "1.0.0"}}

	// Synthetic definitions under the EVSE pack reference, as the kernel
	// vectors use them, are not covered.
	syntheticUnderReal := empty(evsePack)
	syntheticUnderReal.Capabilities = []semreg.DefinitionRef{{Pack: evsePack, ID: "evse.capability.synthetic", Version: "1.0.0"}}

	// The accepted index with one definition removed leaves a catalog entry
	// the registered pack does not declare.
	partial := evse.New().Definitions()
	partial.Capabilities = partial.Capabilities[1:]

	// The accepted index with a definition of the wrong kind.
	wrongKind := evse.New().Definitions()
	wrongKind.Services = append([]semreg.DefinitionRef{}, wrongKind.Services...)
	moved := wrongKind.Capabilities[0]
	wrongKind.Capabilities = wrongKind.Capabilities[1:]
	wrongKind.Services = append(wrongKind.Services, moved)
	sortRefs(wrongKind.Services)

	emptyKnown := empty(evsePack)

	for name, index := range map[string]semreg.DefinitionIndex{
		"unknown pack":                 unknownPack,
		"empty unknown pack":           empty(synthetic),
		"synthetic under a real pack":  syntheticUnderReal,
		"empty real pack":              emptyKnown,
		"declared subset of real pack": partial,
		"definition of the wrong kind": wrongKind,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := graph.Enforced(thermal.New(), stubValidator{index: index})
			if semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
				t.Fatalf("Enforced = %v, want membership_missing", err)
			}
			catalog, err := graph.Embedded()
			if err != nil {
				t.Fatal(err)
			}
			if err := catalog.Covers(index); semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
				t.Fatalf("Covers = %v, want membership_missing", err)
			}
		})
	}
}

func sortRefs(refs []semreg.DefinitionRef) {
	for i := 1; i < len(refs); i++ {
		for j := i; j > 0 && string(refs[j].ID) < string(refs[j-1].ID); j-- {
			refs[j], refs[j-1] = refs[j-1], refs[j]
		}
	}
}

// ACT-1: a decoded catalog whose bytes are not the pinned copy is refused,
// even when it holds the same entries.
func TestGraphEnforcementRejectsAnotherCatalog(t *testing.T) {
	reencoded, err := graph.Decode(encode(t, decodeDocument(t)))
	if err != nil {
		t.Fatal(err)
	}
	if reencoded.Digest() == graph.PinnedDigest {
		t.Fatal("re-encoded catalog kept the pinned digest")
	}
	_, err = semreg.NewGraphRegistry(reencoded, thermal.New())
	if semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("NewGraphRegistry(other catalog) = %v, want membership_missing", err)
	}
	_, err = semreg.NewGraphPublicationKernel("asset:site", reencoded, thermal.New())
	if semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("NewGraphPublicationKernel(other catalog) = %v, want membership_missing", err)
	}
	var none *graph.Catalog
	if _, err := semreg.NewGraphRegistry(none, thermal.New()); semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("NewGraphRegistry(nil catalog) = %v, want membership_missing", err)
	}
}

// ACT-4 and G-NEG-ACT-3: under the committed catalog every thermal operation
// and effect rule is a member and admissible. With the temperature operation
// and its effect rule set to unknown by a stated catalog mutation, as a prior
// state of the graph vectors registers it, they are inadmissible and the mode
// operation stays a member.
func TestGraphEnforcementRecordsUnknownOperationsInadmissible(t *testing.T) {
	index := thermal.New().Definitions()
	setTemperature := refByID(t, index.Operations, "thermal.operation.set_temperature")
	temperatureEffect := refByID(t, index.EffectRules, "thermal.effect.set_temperature")
	setMode := refByID(t, index.Operations, "thermal.operation.set_mode")
	modeEffect := refByID(t, index.EffectRules, "thermal.effect.set_mode")
	committed, err := graph.Enforced(acceptedValidators()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]semreg.DefinitionRef{{setTemperature, temperatureEffect}, {setMode, modeEffect}} {
		if disposition, _ := committedCatalog(t).DispositionOf(graph.PackElement(pair[0])); disposition != graph.DispositionMember {
			t.Fatalf("%s disposition %s in the committed catalog", pair[0].ID, disposition)
		}
		if err := committed.GraphAdmissionError(pair[0], pair[1]); err != nil {
			t.Fatalf("%s admission under the committed catalog = %v", pair[0].ID, err)
		}
	}

	doc := decodeDocument(t)
	setUnknown(element(t, doc, "thermal.operation.set_temperature"))
	setUnknown(element(t, doc, "thermal.effect.set_temperature"))
	catalog, err := graph.Decode(encode(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []semreg.DefinitionRef{setTemperature, temperatureEffect} {
		if disposition, _ := catalog.DispositionOf(graph.PackElement(ref)); disposition != graph.DispositionUnknown {
			t.Fatalf("%s disposition %s; the vector needs an unknown operation", ref.ID, disposition)
		}
	}
	registry, err := semreg.NewGraphRegistry(gvMutatedCatalog{catalog}, acceptedValidators()...)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.GraphAdmissionError(setTemperature, temperatureEffect); semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("set_temperature admission = %v", err)
	}
	if err := registry.GraphAdmissionError(setTemperature, modeEffect); semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("unknown operation with a member effect rule = %v", err)
	}
	if err := registry.GraphAdmissionError(setMode, temperatureEffect); semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("member operation with an unknown effect rule = %v", err)
	}
	if err := registry.GraphAdmissionError(setMode, modeEffect); err != nil {
		t.Fatalf("set_mode admission = %v", err)
	}
	for _, validator := range acceptedValidators() {
		definitions := validator.Definitions()
		for _, operationRef := range definitions.Operations {
			for _, effectRef := range definitions.EffectRules {
				want := semreg.ErrorID("")
				for _, ref := range []semreg.DefinitionRef{operationRef, effectRef} {
					if disposition, _ := catalog.DispositionOf(graph.PackElement(ref)); disposition != graph.DispositionMember {
						want = semreg.MembershipMissing
					}
				}
				err := registry.GraphAdmissionError(operationRef, effectRef)
				if (want == "" && err != nil) || (want != "" && semreg.ErrorIdentifier(err) != want) {
					t.Fatalf("%s / %s admission = %v, want %q", operationRef.ID, effectRef.ID, err, want)
				}
			}
		}
	}

	plain, err := semreg.NewRegistry(acceptedValidators()...)
	if err != nil {
		t.Fatal(err)
	}
	if err := plain.GraphAdmissionError(setTemperature, temperatureEffect); err != nil {
		t.Fatalf("registry without the catalog refuses set_temperature: %v", err)
	}

	// The operation kernel refuses the intent before any route is resolved.
	options := operation.KernelOptions{MaxRetainedOperations: operation.DefaultMaxRetainedOperations}
	enforced, err := operation.NewGraphKernel(options, gvMutatedCatalog{catalog}, thermal.New())
	if err != nil {
		t.Fatal(err)
	}
	intent := operation.Intent{Kind: setTemperature, ExpectedEffect: operation.ExpectedEffect{Rule: temperatureEffect}}
	_, err = enforced.Admit(semreg.Snapshot{}, semreg.EvaluationContext{}, intent, nil)
	if semreg.ErrorIdentifier(err) != semreg.MembershipMissing {
		t.Fatalf("enforced Admit = %v, want membership_missing", err)
	}
	unenforced, err := operation.NewKernel(thermal.New())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unenforced.Admit(semreg.Snapshot{}, semreg.EvaluationContext{}, intent, nil); semreg.ErrorIdentifier(err) == semreg.MembershipMissing {
		t.Fatal("kernel without the catalog refused with membership_missing")
	}
}

// The GraphCatalog lookups agree with the catalog's own lookups for every
// entry and return detached copies.
func TestGraphEnforcementLookupsAgreeWithTheCatalog(t *testing.T) {
	catalog := committedCatalog(t)
	var asInterface semreg.GraphCatalog = catalog
	relations, kinds, members := 0, 0, 0
	for _, element := range catalog.Elements() {
		ref, packOwned := element.Ref.DefinitionRef()
		if packOwned {
			members++
			membership, ok := asInterface.Membership(ref)
			if !ok || string(membership.Disposition) != string(element.Disposition) || !samePlaneNames(membership.Planes, element.Planes) {
				t.Fatalf("Membership(%s) = %#v %v", element.Ref, membership, ok)
			}
			if len(membership.Planes) > 0 {
				membership.Planes[0] = "mutated"
				again, _ := asInterface.Membership(ref)
				if again.Planes[0] == "mutated" {
					t.Fatal("Membership returned shared planes")
				}
			}
			kind, ok := asInterface.DimensionKind(ref)
			wantKind, wantOK := catalog.DimensionKind(ref)
			if kind != wantKind || ok != wantOK {
				t.Fatalf("DimensionKind(%s) = %s %v", element.Ref, kind, ok)
			}
			subject, ok := asInterface.ServiceSubjectKind(ref)
			wantSubject, wantSubjectOK := catalog.ServiceSubjectKind(ref)
			if subject != wantSubject || ok != wantSubjectOK {
				t.Fatalf("ServiceSubjectKind(%s) = %s %v", element.Ref, subject, ok)
			}
		}
		definition, ok := asInterface.RelationDefinition(element.Ref)
		if (element.Relation != nil) != ok {
			t.Fatalf("RelationDefinition(%s) found %v", element.Ref, ok)
		}
		if ok {
			relations++
			want := element.Relation
			if definition.CoreType != string(want.CoreType) || !reflect.DeepEqual(definition.FromKinds, want.FromKinds) || !reflect.DeepEqual(definition.ToKinds, want.ToKinds) ||
				definition.Cardinality != string(want.Cardinality) || definition.OverTime != want.OverTime || definition.Medium != string(want.Medium) ||
				!reflect.DeepEqual(definition.BasisClasses, want.BasisClasses) || string(definition.Membership.Disposition) != string(element.Disposition) ||
				!samePlaneNames(definition.Membership.Planes, element.Planes) {
				t.Fatalf("RelationDefinition(%s) = %#v", element.Ref, definition)
			}
			definition.FromKinds[0] = "mutated"
			again, _ := asInterface.RelationDefinition(element.Ref)
			if again.FromKinds[0] == "mutated" {
				t.Fatal("RelationDefinition returned shared kinds")
			}
		}
		if element.ElementKind == graph.KindResourceKind {
			kinds++
			membership, ok := asInterface.ResourceKindMembership(element.Ref.ID)
			if !ok || string(membership.Disposition) != string(element.Disposition) || !samePlaneNames(membership.Planes, element.Planes) {
				t.Fatalf("ResourceKindMembership(%s) = %#v %v", element.Ref.ID, membership, ok)
			}
		}
	}
	if relations == 0 || kinds == 0 || members == 0 {
		t.Fatalf("lookups exercised %d relations, %d kinds, %d pack entries", relations, kinds, members)
	}

	// Each field of the pack reference is part of the key.
	field := thermal.New().Definitions().Fields[0]
	if _, ok := asInterface.Membership(field); !ok {
		t.Fatal("thermal field has no membership")
	}
	for name, variant := range map[string]semreg.DefinitionRef{
		"pack id":            {Pack: semreg.PackRef{ID: "helianthus.pack.other", Version: field.Pack.Version}, ID: field.ID, Version: field.Version},
		"pack version":       {Pack: semreg.PackRef{ID: field.Pack.ID, Version: "9.0.0"}, ID: field.ID, Version: field.Version},
		"definition id":      {Pack: field.Pack, ID: "thermal.other.field", Version: field.Version},
		"definition version": {Pack: field.Pack, ID: field.ID, Version: "9.0.0"},
	} {
		if _, ok := asInterface.Membership(variant); ok {
			t.Fatalf("%s variant has a membership", name)
		}
	}
	if _, ok := asInterface.ResourceKindMembership("resource.not_listed"); ok {
		t.Fatal("unlisted resource kind has a membership")
	}
	if _, ok := asInterface.ResourceKindMembership(semreg.DefinitionID(field.ID)); ok {
		t.Fatal("a pack definition is reported as a resource kind")
	}
	var nilCatalog *graph.Catalog
	if _, ok := nilCatalog.Membership(field); ok {
		t.Fatal("nil catalog has a membership")
	}
}

// SchemeListed answers from the identification scheme list only.
func TestGraphEnforcementSchemeListed(t *testing.T) {
	catalog := committedCatalog(t)
	for _, scheme := range catalog.IdentificationSchemes() {
		if !catalog.SchemeListed(scheme.ID) {
			t.Fatalf("scheme %s is not listed", scheme.ID)
		}
	}
	if catalog.SchemeListed("scheme.not_listed") {
		t.Fatal("unlisted scheme is listed")
	}
	doc := decodeDocument(t)
	doc["identification_schemes"] = []any{document{
		"id": "scheme.synthetic", "issuer_registry": graph.IssuerNone, "token_form": "opaque token",
		"admission": document{"arm": "owner_decision", "evidence": []any{"https://example.org/scheme"}},
	}}
	withScheme, err := graph.Decode(encode(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	if !withScheme.SchemeListed("scheme.synthetic") || withScheme.SchemeListed("scheme.synthetic.other") {
		t.Fatal("SchemeListed does not follow the scheme list")
	}
}

func samePlaneNames(got []semreg.GraphPlane, want []graph.PlaneID) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if string(got[i]) != string(want[i]) {
			return false
		}
	}
	return true
}

// The resource lookups answer from the catalog's own entries: the anchor
// class of every resource kind, the subject and disposition of every pack
// fact and the role of every pack dimension, keyed without a version. Any
// other key, an entry of another kind and a nil catalog answer false.
func TestGraphEnforcementResourceLookupsAgreeWithTheCatalog(t *testing.T) {
	catalog := committedCatalog(t)
	var asInterface semreg.GraphResourceCatalog = catalog
	kinds, facts, dimensions, unknown := 0, 0, 0, 0
	for _, element := range catalog.Elements() {
		switch {
		case element.ElementKind == graph.KindResourceKind:
			kinds++
			class, ok := asInterface.ResourceKindClass(element.Ref.ID)
			if !ok || class != element.ResourceKind.AnchorClass {
				t.Fatalf("ResourceKindClass(%s) = %s %v", element.Ref.ID, class, ok)
			}
		case element.ElementKind == graph.KindFact:
			facts++
			subject, ok := asInterface.FactSubject(element.Ref.Owner.Pack, element.Ref.ID)
			want := element.Fact.Subject
			if !ok || string(subject.Disposition) != string(element.Disposition) || subject.Resolved != (want.Status == graph.SubjectResolved) || subject.Kind != want.Kind {
				t.Fatalf("FactSubject(%s) = %#v %v", element.Ref, subject, ok)
			}
			if want.Dimension != nil && subject.Dimension != want.Dimension.ID || want.Dimension == nil && subject.Dimension != "" {
				t.Fatalf("FactSubject(%s) dimension %s", element.Ref, subject.Dimension)
			}
			wantIDs := make([]semreg.DefinitionID, 0, len(element.Fact.Qualifiers)+1)
			for _, qualifier := range element.Fact.Qualifiers {
				wantIDs = append(wantIDs, qualifier.ID)
			}
			if want.QualifierDimension != nil {
				unknown++
				wantIDs = append(wantIDs, want.QualifierDimension.ID)
			}
			if len(wantIDs) > 0 {
				if !reflect.DeepEqual(subject.Qualifiers, wantIDs) {
					t.Fatalf("FactSubject(%s) qualifiers %v, want %v", element.Ref, subject.Qualifiers, wantIDs)
				}
				subject.Qualifiers[0] = "mutated"
				if again, _ := asInterface.FactSubject(element.Ref.Owner.Pack, element.Ref.ID); again.Qualifiers[0] == "mutated" {
					t.Fatal("FactSubject returned shared qualifiers")
				}
			} else if len(subject.Qualifiers) != 0 {
				t.Fatalf("FactSubject(%s) qualifiers %v", element.Ref, subject.Qualifiers)
			}
			if _, ok := asInterface.PackDimension(element.Ref.Owner.Pack, element.Ref.ID); ok {
				t.Fatalf("PackDimension answered for fact %s", element.Ref)
			}
		case element.ElementKind == graph.KindDimension && element.Ref.Owner.Kind == graph.OwnerPack:
			dimensions++
			role, ok := asInterface.PackDimension(element.Ref.Owner.Pack, element.Ref.ID)
			resource := element.Dimension.Role == graph.RoleResource
			if !ok || role.Resource != resource || role.Kind != element.Dimension.ResourceKind {
				t.Fatalf("PackDimension(%s) = %#v %v", element.Ref, role, ok)
			}
			if _, ok := asInterface.FactSubject(element.Ref.Owner.Pack, element.Ref.ID); ok {
				t.Fatalf("FactSubject answered for dimension %s", element.Ref)
			}
		}
	}
	if kinds == 0 || facts == 0 || dimensions == 0 || unknown != 0 {
		t.Fatalf("catalog exercised %d kinds, %d facts, %d dimensions, %d unresolved subjects", kinds, facts, dimensions, unknown)
	}
	// The committed catalog resolves every subject. An unresolved subject
	// with a qualifier dimension, set by a mutation, answers its disposition
	// and a detached qualifier list.
	doc := decodeDocument(t)
	entry := element(t, doc, "thermal.demand.level")
	setUnknown(entry)
	entry["attributes"].(document)["subject"] = document{
		"status":              "unresolved",
		"qualifier_dimension": elementRef(packOwner(semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}), "thermal.dimension.ventilation"),
	}
	mutated, err := graph.Decode(encode(t, doc))
	if err != nil {
		t.Fatal(err)
	}
	thermalPack := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	subject, ok := mutated.FactSubject(thermalPack, "thermal.demand.level")
	if !ok || subject.Resolved || subject.Dimension != "" || subject.Kind != "" || subject.Disposition != semreg.GraphUnknown ||
		!reflect.DeepEqual(subject.Qualifiers, []semreg.DefinitionID{"thermal.dimension.ventilation"}) {
		t.Fatalf("FactSubject(unresolved) = %#v %v", subject, ok)
	}
	subject.Qualifiers[0] = "mutated"
	if again, _ := mutated.FactSubject(thermalPack, "thermal.demand.level"); again.Qualifiers[0] == "mutated" {
		t.Fatal("FactSubject returned shared qualifiers")
	}
	pv := semreg.PackRef{ID: "helianthus.pack.pv", Version: "1.0.0"}
	otherVersion := semreg.PackRef{ID: "helianthus.pack.pv", Version: "9.0.0"}
	for name, ok := range map[string]bool{
		"class of an unlisted kind":       func() bool { _, ok := asInterface.ResourceKindClass("resource.unlisted"); return ok }(),
		"class of a dimension identifier": func() bool { _, ok := asInterface.ResourceKindClass("pv.dimension.inverter"); return ok }(),
		"subject of an unlisted fact":     func() bool { _, ok := asInterface.FactSubject(pv, "pv.unlisted"); return ok }(),
		"subject in another pack version": func() bool { _, ok := asInterface.FactSubject(otherVersion, "pv.ac.frequency"); return ok }(),
		"dimension in another version":    func() bool { _, ok := asInterface.PackDimension(otherVersion, "pv.dimension.inverter"); return ok }(),
	} {
		if ok {
			t.Fatalf("%s answered", name)
		}
	}
	var nilCatalog *graph.Catalog
	if _, ok := nilCatalog.ResourceKindClass("resource.inverter"); ok {
		t.Fatal("nil catalog has a resource kind")
	}
	if _, ok := nilCatalog.FactSubject(pv, "pv.ac.frequency"); ok {
		t.Fatal("nil catalog has a fact subject")
	}
	if _, ok := nilCatalog.PackDimension(pv, "pv.dimension.inverter"); ok {
		t.Fatal("nil catalog has a dimension")
	}
}

// replayErrorID is the stable identifier of err, or nil when there is no error.
func replayErrorID(err error) string {
	if err == nil {
		return "nil"
	}
	return string(semreg.ErrorIdentifier(err))
}

// TestMoveReplayEmbeddedAndEnforced prints the outputs of graph.Embedded and
// graph.Enforced and of the admission lookups, for the replay of the move
// against the old binary.
func TestMoveReplayEmbeddedAndEnforced(t *testing.T) {
	catalog, err := graph.Embedded()
	if err != nil {
		fmt.Printf("replay embedded %s nil nil\n", replayErrorID(err))
	} else {
		sum := sha256.Sum256(catalog.Bytes())
		fmt.Printf("replay embedded nil %s %s\n", catalog.Digest(), hex.EncodeToString(sum[:]))
	}
	validators := acceptedValidators()
	registry, err := graph.Enforced(validators...)
	if err != nil {
		fmt.Printf("replay enforced %s nil false nil false\n", replayErrorID(err))
	} else {
		digest, ok := registry.CatalogDigest()
		fmt.Printf("replay enforced nil %t %s %t\n", registry.GraphEnforced(), digest, ok)
	}
	for _, validator := range validators {
		index := validator.Definitions()
		for _, ref := range index.Operations {
			err := registry.GraphAdmissionError(ref, semreg.DefinitionRef{})
			fmt.Printf("replay admission operation %s %s %s\n", ref.Pack.ID, ref.ID, replayErrorID(err))
		}
		for _, ref := range index.EffectRules {
			err := registry.GraphAdmissionError(semreg.DefinitionRef{}, ref)
			fmt.Printf("replay admission effect %s %s %s\n", ref.Pack.ID, ref.ID, replayErrorID(err))
		}
	}
}

// TestMoveEmbeddedFileIsThePinnedFixtureCopy checks that the embedded data file
// is byte-identical to the fixture and hashes to the pinned digest.
func TestMoveEmbeddedFileIsThePinnedFixtureCopy(t *testing.T) {
	embeddedFile, err := os.ReadFile("embedded/element-catalog-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../../fixtures/v1/element-catalog-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(embeddedFile) != string(fixture) {
		t.Fatal("embedded data file differs from the fixture")
	}
	sum := sha256.Sum256(embeddedFile)
	if digest := semreg.Digest("sha256:" + hex.EncodeToString(sum[:])); digest != graph.PinnedDigest {
		t.Fatalf("embedded data file digest %s", digest)
	}
}
