package graph_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/storage"
)

// graphVectorsPath is the graph acceptance document this module exercises.
const graphVectorsPath = "../../../fixtures/v1/graph-acceptance-vectors.json"

// graphVectorsDigest is the SHA-256 of that document, kept as bytes so that a
// changed file fails here before any vector runs.
var graphVectorsDigest = [sha256.Size]byte{
	0x05, 0x79, 0xbd, 0x4e, 0xe7, 0x63, 0xac, 0xaf,
	0xb1, 0xef, 0x8a, 0x23, 0x7d, 0x2e, 0xee, 0x04,
	0x16, 0x00, 0x21, 0x3e, 0x21, 0x8d, 0x0d, 0x4d,
	0xe6, 0x7c, 0x61, 0x56, 0x5e, 0xbc, 0x7c, 0xde,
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

// TestGraphEndpointMembershipRejection checks the premise and the outcome of
// G-NEG-CAT-2 on their own: the mutation adds one plane to a relation whose
// battery string end does not admit it, that is the only rule it breaks, and
// the refused registration leaves the registered catalog as it was. The same
// plane on a relation whose endpoints both admit it is accepted.
func TestGraphEndpointMembershipRejection(t *testing.T) {
	doc := gvDecodeDocument(t, gvReadFixture(t))
	var vector gvVector
	for _, candidate := range doc.Vectors {
		if candidate.ID == "G-NEG-CAT-2" {
			vector = candidate
		}
	}
	var input struct {
		Catalog   string                       `json:"catalog"`
		Mutations []map[string]json.RawMessage `json:"mutations"`
	}
	if err := gvStrict(vector.Input, &input); err != nil || len(input.Mutations) != 1 {
		t.Fatalf("G-NEG-CAT-2 input = %+v, %v", input, err)
	}
	var change struct {
		Ref    gvElementRef    `json:"ref"`
		Planes []graph.PlaneID `json:"planes"`
	}
	if err := gvStrict(input.Mutations[0]["set_planes"], &change); err != nil {
		t.Fatalf("set_planes: %v", err)
	}
	ref := change.Ref.element(t)

	// Premise, read from the pinned catalog: the core type allows the added
	// plane and only the battery string kind lacks it.
	registered := gvEmbedded(t)
	before := registered.Bytes()
	planes, ok := registered.PlanesOf(ref)
	if !ok {
		t.Fatalf("no catalog entry for %s", ref)
	}
	var added []string
	for _, plane := range gvPlaneStrings(change.Planes) {
		if !gvContains(gvPlaneStrings(planes), plane) {
			added = append(added, plane)
		}
	}
	if !gvEqualStrings(added, []string{"energy"}) {
		t.Fatalf("added planes = %v", added)
	}
	relation, ok := registered.Relation(ref)
	if !ok {
		t.Fatalf("%s is not a relation", ref)
	}
	allowed := false
	for _, core := range registered.CoreRelationTypes() {
		if core.ID == relation.CoreType {
			allowed = gvContains(gvPlaneStrings(core.AllowedPlanes), added[0])
		}
	}
	if !allowed {
		t.Fatalf("core type %s does not allow %s", relation.CoreType, added[0])
	}
	var lacking []string
	for _, kind := range append(append([]semreg.DefinitionID(nil), relation.FromKinds...), relation.ToKinds...) {
		entry, ok := registered.CoreEntry(kind)
		if !ok {
			t.Fatalf("no catalog entry for %s", kind)
		}
		if !gvContains(gvPlaneStrings(entry.Planes), added[0]) {
			lacking = append(lacking, string(kind))
		}
	}
	if !gvEqualStrings(lacking, []string{"resource.battery_string"}) {
		t.Fatalf("endpoint kinds without %s = %v", added[0], lacking)
	}

	register := func(mutation map[string]json.RawMessage) ([]graph.Finding, error) {
		t.Helper()
		mutated := gvObject(t, before)
		gvMutateCatalog(&vectorCase{t: t}, mutated, mutation)
		catalog, err := graph.Decode(gvMarshal(t, mutated))
		if err != nil {
			t.Fatalf("decode the mutated catalog: %v", err)
		}
		findings, err := graph.Check(catalog, graph.AcceptedPackMetadata())
		if err != nil {
			t.Fatal(err)
		}
		return findings, graph.Validate(catalog, graph.AcceptedPackMetadata())
	}

	findings, err := register(input.Mutations[0])
	if got := semreg.ErrorIdentifier(err); got != semreg.MembershipMissing {
		t.Fatalf("registration = %v, want %s", err, semreg.MembershipMissing)
	}
	if len(findings) != 1 || findings[0].Rule != "CAT-4" || findings[0].Clause != "PLN-5" ||
		findings[0].ID != semreg.MembershipMissing || findings[0].Entry != ref.String() ||
		!strings.Contains(findings[0].Detail, "not admitted by kind resource.battery_string ") {
		t.Fatalf("findings = %v", findings)
	}

	// State is unchanged: the committed copy, the registered catalog and the
	// relation's planes. The valid relation is still admitted.
	committed, err := os.ReadFile(gvCatalogPath)
	if err != nil {
		t.Fatal(err)
	}
	after := gvEmbedded(t)
	afterPlanes, ok := after.PlanesOf(ref)
	if !bytes.Equal(committed, before) || !bytes.Equal(after.Bytes(), before) ||
		after.Digest() != graph.PinnedDigest || !ok || !reflect.DeepEqual(afterPlanes, planes) {
		t.Fatalf("the refused registration changed the catalog: digest %s, planes %v", after.Digest(), afterPlanes)
	}
	if err := graph.Validate(after, graph.AcceptedPackMetadata()); err != nil {
		t.Fatalf("registration of the valid relation = %v", err)
	}
	if _, err := graph.Enforced(storage.New()); err != nil {
		t.Fatalf("graph-enforced storage registry = %v", err)
	}

	admitted := json.RawMessage(`{"ref":{"owner":{"kind":"pack","pack":{"id":"helianthus.pack.pv","version":"1.0.0"}},` +
		`"id":"pv.relation.array_string","version":"1.0.0"},"planes":["physical","energy"]}`)
	if findings, err := register(map[string]json.RawMessage{"set_planes": admitted}); err != nil || len(findings) != 0 {
		t.Fatalf("a relation whose endpoints admit the plane = %v, %v", findings, err)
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
	t.Parallel()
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
	gvCheckConformanceReport(t, outcomes, byRule, pinned)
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

const peerFactPrefix = "evse.coordination."
const peerRoleDimension = "evse.dimension.coordination_peer_role"

type peerSelector struct {
	Resource graph.CutResourceRef `json:"resource"`
	Role     string               `json:"role"`
}

func (s peerSelector) key(id semreg.DefinitionID) semreg.FactKey {
	key := factKey(string(id), "evse.dimension.vehicle", string(s.Resource.ResourceID))
	key.PackID, key.PackVersion = evsePack.ID, evsePack.Version
	role := semreg.Symbol{Namespace: peerRoleDimension, Token: s.Role, Known: true}
	key.Dimensions = append([]semreg.Dimension{{ID: peerRoleDimension, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &role}}}, key.Dimensions...)
	return key
}

type peerObservation struct {
	Selector peerSelector        `json:"selector"`
	Fields   []semreg.TypedField `json:"fields"`
}

func TestVehiclePeerDiagnosisCut(t *testing.T) {
	raw, err := os.ReadFile("../../../fixtures/v1/evse-pack-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []struct {
			ID          string                  `json:"id"`
			Selector    peerSelector            `json:"selector"`
			Observation peerObservation         `json:"observation"`
			Expect      map[string]semreg.Value `json:"expect"`
			Error       string                  `json:"error"`
		} `json:"coordination_peer_read_vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Vectors) != 13 {
		t.Fatalf("peer-read vectors = %d, want 13", len(fixture.Vectors))
	}

	observations := map[string]peerObservation{}
	for _, vector := range fixture.Vectors {
		observations[vector.ID] = vector.Observation
		t.Run(vector.ID, func(t *testing.T) {
			subject := vector.Observation.Selector.Resource
			p := newPeerPublisher(t, subject)
			snapshot, err := publishPeer(p, vector.Observation, subject.ResourceID, "0")
			if vector.Error != "" {
				expected := map[string]semreg.ErrorID{
					"coordination quantity outside declared bounds": semreg.BoundsExceeded,
					"undeclared or repeated coordination argument":  semreg.InvalidValue,
				}
				want, ok := expected[vector.Error]
				if !ok || semreg.ErrorIdentifier(err) != want {
					t.Fatalf("publish = %v, want %q (%s)", err, vector.Error, want)
				}
				if _, _, ok := p.current(); ok {
					t.Fatal("rejected observation committed a snapshot")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := peerValuesInCut(t, snapshot, vector.Selector)
			if !reflect.DeepEqual(got, vector.Expect) {
				t.Fatalf("cut values = %s, want %s", gvMarshal(t, got), gvMarshal(t, vector.Expect))
			}
		})
	}

	t.Run("three peers and partial updates", func(t *testing.T) {
		cem := observations["cem-code-supplied"]
		guard := observations["guard-code-supplied"]
		broker := observations["broker-code-supplied"]
		subject := cem.Selector.Resource
		p := newPeerPublisher(t, subject)
		var snapshot semreg.Snapshot
		for _, observation := range []peerObservation{cem, guard, broker,
			observations["guard-state-without-code"], observations["broker-state-without-code"]} {
			var err error
			revision := snapshot.Revisions.Semantic
			if revision == "" {
				revision = "0"
			}
			snapshot, err = publishPeer(p, observation, subject.ResourceID, revision)
			if err != nil {
				t.Fatal(err)
			}
		}
		expected := map[string]string{"cem": "fixture:CEM-C", "energy_guard": "fixture:Guard-A", "energy_broker": "fixture:Broker-B"}
		for _, observation := range []peerObservation{cem, guard, broker} {
			got := peerValuesInCut(t, snapshot, observation.Selector)
			code := got["peer.last_error_code"].Text
			if code == nil || *code != expected[observation.Selector.Role] {
				t.Fatalf("%s code after partial updates = %s", observation.Selector.Role, gvMarshal(t, got))
			}
			if observation.Selector.Role == "energy_broker" {
				state := got["peer.operating_state"].Symbol
				if state == nil || state.Token != "normal_operation" {
					t.Fatalf("Broker state after recovery = %s", gvMarshal(t, got))
				}
			}
		}
	})

	t.Run("binding cannot publish on another vehicle", func(t *testing.T) {
		guard := observations["guard-code-supplied"]
		subject := guard.Selector.Resource
		p := newPeerPublisher(t, subject)
		guard.Selector.Resource.ResourceID = "vehicle-2"
		_, err := publishPeer(p, guard, subject.ResourceID, "0")
		if semreg.ErrorIdentifier(err) != semreg.IdentityNotQualified {
			t.Fatalf("wrong binding subject = %v", err)
		}
	})
}

func newPeerPublisher(t *testing.T, subject graph.CutResourceRef) *gvPublisher {
	t.Helper()
	kernel, err := semreg.NewGraphPublicationKernel(subject.AssetID, gvEmbedded(t), evse.New())
	if err != nil {
		t.Fatal(err)
	}
	return &gvPublisher{c: &vectorCase{t: t}, kernel: kernel}
}

func publishPeer(p *gvPublisher, observation peerObservation, boundVehicle semreg.ResourceID, revision semreg.Uint64) (semreg.Snapshot, error) {
	t := p.c.t
	t.Helper()
	subject := observation.Selector.Resource
	role := observation.Selector.Role
	source, epoch, binding := "source:"+role, "epoch:"+role, "binding:"+role
	generation := semreg.Uint64("1")
	sequence := "1"
	if prior, _, ok := p.current(); ok {
		for _, cursor := range prior.Cursors {
			if string(cursor.SourceID) == source {
				previous, err := strconv.ParseUint(string(cursor.LastSequence), 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				sequence = strconv.FormatUint(previous+1, 10)
			}
		}
	}
	batch := map[string]any{
		"batch_id": "batch:" + role + ":" + sequence, "asset_id": subject.AssetID,
		"source_id": source, "source_epoch_id": epoch, "driver_generation": generation,
		"sequence": sequence, "expected_semantic_revision": revision,
	}
	if revision == "0" {
		var resources []semreg.Resource
		for _, vehicle := range []string{"vehicle-1", "vehicle-2"} {
			resources = append(resources, slotResource(vehicle, "resource.vehicle", semreg.AnchorEquipment, "", vehicle))
		}
		batch["resource_upserts"] = resources
	}
	if sequence == "1" {
		batch["binding_upserts"] = []any{map[string]any{
			"binding_id": binding, "asset_id": subject.AssetID, "source_id": source, "source_epoch_id": epoch,
			"driver_generation": generation, "native_resource": cutEvidence(binding), "state": "current", "revision": "1",
		}}
		batch["identity_link_upserts"] = []any{map[string]any{
			"asset_id": subject.AssetID, "binding_id": binding, "resource": boundVehicle, "state": "qualified",
			"basis": []semreg.EvidenceRef{cutEvidence(binding)}, "revision": "1",
		}}
		batch["service_upserts"] = []semreg.ServiceInstance{{
			InstanceID: semreg.ServiceInstanceID("service:" + role), AssetID: subject.AssetID, Definition: evseRef("evse.service.vehicle"),
			BindingID: semreg.NativeBindingID(binding), SourceEpochID: semreg.SourceEpochID(epoch), DriverGeneration: generation,
			Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1", Resource: &boundVehicle,
		}}
	}
	facts := make([]any, 0, len(observation.Fields))
	fields := append([]semreg.TypedField(nil), observation.Fields...)
	sort.Slice(fields, func(i, j int) bool { return fields[i].ID < fields[j].ID })
	for _, field := range fields {
		id := "candidate:" + role + ":" + string(field.ID)
		facts = append(facts, map[string]any{
			"candidate_id": id, "key": observation.Selector.key(field.ID), "value": field.Value,
			"binding_id": binding, "source_epoch_id": epoch, "driver_generation": generation, "revision": sequence,
			"quality": map[string]any{"assertion": "observed", "qualification": "qualified", "promotion": "promoted", "validity": "good"},
			"origin": map[string]any{
				"origin_id": "origin:" + id, "kind": "native_observation", "source_id": source,
				"source_epoch_id": epoch, "binding_id": binding, "evidence": []semreg.EvidenceRef{cutEvidence(source)},
			},
			"evidence": []semreg.EvidenceRef{cutEvidence(id)},
		})
	}
	batch["fact_upserts"] = facts
	return p.apply(gvMarshal(t, batch), nil)
}

func peerValuesInCut(t *testing.T, snapshot semreg.Snapshot, selector peerSelector) map[string]semreg.Value {
	t.Helper()
	cut, err := graph.AssembleCut([]semreg.Snapshot{snapshot}, gvEmbedded(t), graph.CutComplete)
	if err != nil {
		t.Fatal(err)
	}
	if result := cut.Result(); len(result.Findings) != 0 || len(result.Excluded) != 0 {
		t.Fatalf("cut findings or exclusions: %+v", result)
	}
	got := map[string]semreg.Value{}
	for _, name := range []string{"peer.counter", "peer.last_error_code", "peer.operating_state", "peer.timeout", "peer.timestamp"} {
		key := selector.key(semreg.DefinitionID(peerFactPrefix + name))
		planes := cut.PlanesOfFact(selector.Resource.AssetID, key)
		if len(planes) == 0 {
			continue
		}
		var candidates []semreg.FactCandidate
		for _, envelope := range snapshot.Facts {
			if reflect.DeepEqual(envelope.Key, key) {
				candidates = envelope.Candidates
				break
			}
		}
		if selector.Resource.AssetID != snapshot.AssetID || !reflect.DeepEqual(planes, []graph.PlaneID{graph.PlaneDiagnostic}) || len(candidates) != 1 {
			t.Fatalf("unexpected cut membership for %s: planes %v, candidates %v", name, planes, candidates)
		}
		candidate := candidates[0]
		if candidate.Value == nil || candidate.BindingID == nil || *candidate.BindingID != semreg.NativeBindingID("binding:"+selector.Role) {
			t.Fatalf("unexpected peer candidate %+v", candidate)
		}
		got[name] = *candidate.Value
	}
	return got
}
