package semreg

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

// The vectors are the contract's epoch-removal acceptance file. A row of the
// host party is covered by the host tests of semreg/runtime.

type removalScenario struct {
	ID        string          `json:"id"`
	Operation string          `json:"operation"`
	Input     json.RawMessage `json:"input"`
	Expect    json.RawMessage `json:"expect"`
}

type removalEpoch struct {
	Source SourceID      `json:"source_id"`
	Epoch  SourceEpochID `json:"source_epoch_id"`
}

type removalInput struct {
	Epochs []struct {
		removalEpoch
		State SourceState `json:"state"`
		Now   bool        `json:"ended_by_this_batch"`
	} `json:"epochs"`
	Bindings []struct {
		removalEpoch
		Binding NativeBindingID `json:"binding_id"`
		State   string          `json:"state"`
		Link    string          `json:"link"`
		Now     bool            `json:"ended_by_this_batch"`
	} `json:"bindings"`
	Holders []struct {
		removalEpoch
		Kind    string           `json:"kind"`
		State   string           `json:"state"`
		Binding *NativeBindingID `json:"binding_id"`
	} `json:"holders"`
}

type removalResult struct {
	Epochs   []removalEpoch    `json:"removed_epochs"`
	Bindings []NativeBindingID `json:"removed_bindings"`
}

func removalScenarios(t *testing.T) []removalScenario {
	t.Helper()
	raw, err := os.ReadFile("testdata/epoch-removal-acceptance.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Counts    map[string]int    `json:"scenario_counts"`
		Scenarios []removalScenario `json:"scenarios"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Scenarios) == 0 || len(file.Scenarios) != file.Counts["total"] {
		t.Fatalf("%d scenarios, want %d", len(file.Scenarios), file.Counts["total"])
	}
	return file.Scenarios
}

func emptyRemovalState() *applyState {
	return &applyState{
		sources: map[sourceKey]SourceDescriptor{}, bindings: map[NativeBindingID]NativeBinding{}, links: map[NativeBindingID]IdentityLink{},
		services: map[ServiceInstanceID]ServiceInstance{}, capabilities: map[CapabilityInstanceID]CapabilityInstance{},
		fences: map[cursorKey]GenerationFence{}, cursors: map[cursorKey]PublicationCursor{}, candidates: map[CandidateID]FactCandidate{},
		retained: map[string]RetainedObservationRecord{}, resources: map[ResourceID]Resource{},
		relations: map[string]RelationInstance{}, absences: map[string]RelationAbsence{},
		originalSources: map[sourceKey]SourceDescriptor{}, originalBindings: map[NativeBindingID]NativeBinding{}, originalLinks: map[NativeBindingID]IdentityLink{},
	}
}

// runRemoval stages one vector as the post-state of a batch and runs the
// kernel's expiry pruning and removal on it.
func runRemoval(t *testing.T, input removalInput) removalResult {
	t.Helper()
	s := emptyRemovalState()
	// The publication evaluation point of the batch: receipt 900 is within the
	// retention of 300, receipt 0 is beyond it.
	s.publicationMonotonic = MonotonicPoint{ClockEpochID: "clock:a", Nanoseconds: "1000"}
	s.batch.ObservedAt = validTimes().EvaluatedAt
	for _, row := range input.Epochs {
		key := sourceKey{row.Source, row.Epoch}
		descriptor := SourceDescriptor{SourceID: row.Source, SourceEpochID: row.Epoch, State: row.State}
		s.sources[key] = descriptor
		if row.Now {
			descriptor.State = SourceCurrent
		}
		s.originalSources[key] = descriptor
	}
	for _, row := range input.Bindings {
		binding := NativeBinding{BindingID: row.Binding, SourceID: row.Source, SourceEpochID: row.Epoch, State: BindingState(row.State)}
		link := IdentityLink{BindingID: row.Binding, State: LinkState(row.Link)}
		s.bindings[row.Binding] = binding
		if row.Link != "none" {
			s.links[row.Binding] = link
		}
		if row.Now {
			binding.State, link.State = BindingCurrent, LinkQualified
		}
		s.originalBindings[row.Binding] = binding
		if row.Link != "none" {
			s.originalLinks[row.Binding] = link
		}
	}
	for i, row := range input.Holders {
		source, epoch := row.Source, row.Epoch
		origin := OriginRef{SourceID: &source, SourceEpochID: &epoch, BindingID: row.Binding}
		candidate := FactCandidate{CandidateID: CandidateID(fmt.Sprintf("candidate:%d", i)), BindingID: row.Binding, SourceEpochID: &epoch, Origin: origin,
			Times: validTimes(), FreshnessPolicy: validPolicy()}
		id := strconv.Itoa(i)
		switch row.Kind {
		case "retained_observation":
			candidate.Times.ReceiptMonotonic = MonotonicPoint{ClockEpochID: "clock:a", Nanoseconds: "900"}
			switch row.State {
			case "expired":
				candidate.Times.ReceiptMonotonic.Nanoseconds = "0"
			case "unknown":
				candidate.Times.ReceiptMonotonic.ClockEpochID = "clock:other"
				candidate.Times.ReceivedAt.ClockID = "clock.device"
			}
			candidate.Times.EvaluateMonotonic = MonotonicPoint{ClockEpochID: candidate.Times.ReceiptMonotonic.ClockEpochID, Nanoseconds: "1000"}
			s.retained[id] = RetainedObservationRecord{Candidate: candidate}
		case "fact_candidate":
			s.candidates[candidate.CandidateID] = candidate
		case "service":
			s.services[ServiceInstanceID(id)] = ServiceInstance{BindingID: *row.Binding, SourceEpochID: epoch, Availability: Availability(row.State)}
		case "capability":
			s.capabilities[CapabilityInstanceID(id)] = CapabilityInstance{BindingID: *row.Binding, SourceEpochID: epoch, Availability: Availability(row.State)}
		case "resource":
			s.resources[ResourceID(id)] = Resource{State: ResourceState(row.State), Origin: origin}
		case "relation":
			s.relations[id] = RelationInstance{Origin: origin}
		case "relation_absence":
			s.absences[id] = RelationAbsence{Origin: origin}
		default:
			t.Fatalf("unknown holder kind %q", row.Kind)
		}
	}
	s.expireRetainedObservations()
	if s.failure != nil {
		t.Fatal(s.failure)
	}
	s.removeEndedRecords()
	result := removalResult{Epochs: []removalEpoch{}, Bindings: []NativeBindingID{}}
	for _, row := range input.Epochs {
		if _, ok := s.sources[sourceKey{row.Source, row.Epoch}]; !ok {
			result.Epochs = append(result.Epochs, row.removalEpoch)
		}
	}
	for _, row := range input.Bindings {
		if _, ok := s.bindings[row.Binding]; !ok {
			result.Bindings = append(result.Bindings, row.Binding)
		}
		if _, ok := s.links[row.Binding]; ok != (row.Link != "none" && !slices.Contains(result.Bindings, row.Binding)) {
			t.Fatalf("identity link of %s did not follow its binding", row.Binding)
		}
	}
	return result
}

func TestEndedRecordRemovalContractVectors(t *testing.T) {
	ran := map[string]int{}
	for _, scenario := range removalScenarios(t) {
		t.Run(scenario.ID, func(t *testing.T) {
			switch scenario.Operation {
			case "apply_next_batch":
				var input removalInput
				var want removalResult
				decodeRemoval(t, scenario, &input, &want)
				if got := runRemoval(t, input); !reflect.DeepEqual(got, want) {
					t.Fatalf("removed %+v, want %+v", got, want)
				}
			case "repeated_restart":
				runRepeatedRestart(t, scenario)
			case "late_batch":
				runLateBatch(t, scenario)
			case "restart_from_kept_state":
				runKeptState(t, scenario)
			default:
				t.Fatalf("unknown operation %q", scenario.Operation)
			}
			ran[scenario.Operation]++
		})
	}
	if ran["apply_next_batch"] != 23 || ran["repeated_restart"] != 3 || ran["late_batch"] != 4 || ran["restart_from_kept_state"] != 1 {
		t.Fatalf("scenarios run: %v", ran)
	}
}

func decodeRemoval(t *testing.T, scenario removalScenario, input, expect any) {
	t.Helper()
	if err := json.Unmarshal(scenario.Input, input); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(scenario.Expect, expect); err != nil {
		t.Fatal(err)
	}
}

const (
	restartAsset  = AssetID("asset:restart")
	restartSource = SourceID("source:restart")
)

// restartBatch is the first batch of epoch start: it retires the epoch of the
// start before and publishes one observation received at the given time.
func restartBatch(t *testing.T, start int, expected Uint64, at uint64, retain string) (PublicationBatch, MonotonicPoint) {
	t.Helper()
	epoch := SourceEpochID(fmt.Sprintf("epoch:%d", start))
	binding := NativeBindingID(fmt.Sprintf("binding:%d", start))
	batch := publicationBatch(restartAsset, restartSource, epoch, "1", "1", expected)
	batch.SourceUpserts = []SourceDescriptor{publicationSource(restartSource, epoch)}
	if start > 1 {
		batch.SourceRetirements = []SourceEpochID{SourceEpochID(fmt.Sprintf("epoch:%d", start-1))}
	}
	batch.BindingUpserts = []NativeBinding{publicationBinding(restartAsset, restartSource, epoch, binding, "1")}
	batch.IdentityLinkUpserts = []IdentityLink{publicationLink(restartAsset, binding)}
	monotonic := MonotonicPoint{ClockEpochID: publicationMonotonic.ClockEpochID, Nanoseconds: Uint64(strconv.FormatUint(at, 10))}
	fact := publicationCandidate(CandidateID(fmt.Sprintf("candidate:%d", start)), "fact.power", true, restartSource, epoch, binding, "1")
	fact.Times.ReceiptMonotonic = monotonic
	fact.FreshnessPolicy.FreshForNS, fact.FreshnessPolicy.RetainForNS = "1", Uint64(retain)
	batch.FactUpserts = []FactCandidate{fact}
	sealPublicationBatch(t, &batch)
	return batch, monotonic
}

func runRepeatedRestart(t *testing.T, scenario removalScenario) {
	var input struct {
		Limit    int  `json:"source_limit"`
		Starts   int  `json:"starts"`
		Retained bool `json:"retained_within_retention"`
		Resource bool `json:"resource_published_once"`
	}
	var want struct {
		Admitted int      `json:"admitted_starts"`
		Most     int      `json:"most_sources"`
		Error    *ErrorID `json:"error_id"`
	}
	decodeRemoval(t, scenario, &input, &want)
	if input.Limit != maxSnapshotSources {
		t.Fatalf("source limit %d, kernel %d", input.Limit, maxSnapshotSources)
	}
	admitted, most := 0, 0
	var failed *ErrorID
	if input.Resource {
		// One resource with a native origin, published by the first epoch only.
		kernel := newResourceKernel(t, nil)
		config := resourceConfigBatch("1", "0")
		config.ResourceUpserts = []Resource{operatorResource("resource:inverter:01", "resource.inverter", AnchorEquipment, "inverter-1", nil)}
		revision := applyResourceBatch(t, kernel, config).Revisions.Semantic
		for start := 1; start <= input.Starts; start++ {
			epoch := SourceEpochID(fmt.Sprintf("epoch:pv:%d", start))
			batch := publicationBatch("asset:pv", resourceDriverSource, epoch, "1", "1", revision)
			batch.SourceUpserts = []SourceDescriptor{publicationSource(resourceDriverSource, epoch)}
			binding := NativeBindingID(fmt.Sprintf("binding:pv:%d", start))
			batch.BindingUpserts = []NativeBinding{publicationBinding("asset:pv", resourceDriverSource, epoch, binding, "1")}
			if start == 1 {
				resource := nativeSlotResource("resource:dc-input:01", "resource.dc_input", AnchorComponent, "resource:inverter:01", "1")
				resource.Origin = nativeOrigin(binding, resourceDriverSource, epoch)
				batch.ResourceUpserts = []Resource{resource}
			} else {
				batch.SourceRetirements = []SourceEpochID{SourceEpochID(fmt.Sprintf("epoch:pv:%d", start-1))}
			}
			snapshot := applyResourceBatch(t, kernel, batch)
			revision, admitted = snapshot.Revisions.Semantic, start
			// The configuration source is not a restarting one.
			most = max(most, len(snapshot.Sources)-1)
		}
	} else {
		kernel := newTestPublicationKernel(t, restartAsset)
		retain := "5"
		if input.Retained {
			retain = "1000000000"
		}
		revision := Uint64("0")
		for start := 1; start <= input.Starts; start++ {
			batch, monotonic := restartBatch(t, start, revision, uint64(start*10), retain)
			snapshot, _, err := kernel.Apply(batch, monotonic)
			if err != nil {
				id := ErrorIdentifier(err)
				failed = &id
				break
			}
			revision, admitted, most = snapshot.Revisions.Semantic, start, max(most, len(snapshot.Sources))
		}
		if held := len(kernel.replays); held > most {
			t.Fatalf("%d replay results for at most %d cursors", held, most)
		}
	}
	if admitted != want.Admitted || most != want.Most || !reflect.DeepEqual(failed, want.Error) {
		t.Fatalf("admitted %d, most %d, error %v; want %d, %d, %v", admitted, most, failed, want.Admitted, want.Most, want.Error)
	}
}

func runLateBatch(t *testing.T, scenario removalScenario) {
	var input struct {
		Party string `json:"refusing_party"`
		Batch struct {
			Descriptor bool   `json:"carries_descriptor"`
			Expected   string `json:"expected_semantic_revision"`
		} `json:"batch"`
		Revision string `json:"asset_semantic_revision"`
	}
	var want struct {
		Error     *ErrorID `json:"error_id"`
		Unchanged bool     `json:"state_unchanged"`
	}
	decodeRemoval(t, scenario, &input, &want)
	if input.Party == "host" {
		// TestHostRefusesALateBatchOfARemovedEpoch in semreg/runtime.
		return
	}
	kernel := newTestPublicationKernel(t, restartAsset)
	revision := Uint64("0")
	for start := 1; start <= 3; start++ {
		batch, monotonic := restartBatch(t, start, revision, uint64(start*10), "5")
		snapshot, _, err := kernel.Apply(batch, monotonic)
		if err != nil {
			t.Fatal(err)
		}
		revision = snapshot.Revisions.Semantic
	}
	before, raw, _ := kernel.Current()
	if namesEpoch(before.Sources, restartSource, "epoch:1") {
		t.Fatal("epoch:1 did not leave")
	}
	expected := revision
	if input.Batch.Expected != input.Revision {
		expected = "1"
	}
	batch, monotonic := restartBatch(t, 1, expected, 40, "5")
	if input.Batch.Descriptor {
		// A declared epoch replaces the current one.
		batch.SourceRetirements = []SourceEpochID{"epoch:3"}
	} else {
		batch.SourceUpserts = []SourceDescriptor{}
	}
	sealPublicationBatch(t, &batch)
	_, _, err := kernel.Apply(batch, monotonic)
	if want.Error == nil {
		if err != nil {
			t.Fatal(err)
		}
	} else {
		requireID(t, err, *want.Error)
	}
	_, after, _ := kernel.Current()
	if unchanged := string(after) == string(raw); unchanged != want.Unchanged {
		t.Fatalf("state unchanged %v, want %v", unchanged, want.Unchanged)
	}
}

func runKeptState(t *testing.T, scenario removalScenario) {
	var input struct {
		Retain  Uint64 `json:"retain_for_ns"`
		Entries []struct {
			At Uint64 `json:"evaluated_at_ns"`
		} `json:"entries"`
	}
	var want struct {
		Equal bool            `json:"equal_at_every_kept_point"`
		Final []SourceEpochID `json:"final_source_epoch_ids"`
	}
	decodeRemoval(t, scenario, &input, &want)
	retain, err := strconv.Atoi(string(input.Retain))
	if err != nil {
		t.Fatal(err)
	}
	// The vector counts the retention from the batch that ends an epoch; the
	// kernel counts from receipt, one interval of ten earlier.
	kernel := newTestPublicationKernel(t, restartAsset)
	var log []AcceptedPublication
	revision := Uint64("0")
	for i, entry := range input.Entries {
		at, err := strconv.ParseUint(string(entry.At), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		batch, monotonic := restartBatch(t, i+1, revision, at, strconv.Itoa(retain+10))
		snapshot, _, err := kernel.Apply(batch, monotonic)
		if err != nil {
			t.Fatal(err)
		}
		revision = snapshot.Revisions.Semantic
		log = append(log, AcceptedPublication{Batch: batch, PublicationMonotonic: monotonic})
	}
	final, raw, _ := kernel.Current()
	var epochs []SourceEpochID
	for _, source := range final.Sources {
		epochs = append(epochs, source.SourceEpochID)
	}
	if !reflect.DeepEqual(epochs, want.Final) {
		t.Fatalf("final epochs %v, want %v", epochs, want.Final)
	}
	for cut := 1; cut <= len(log); cut++ {
		restored := newTestPublicationKernel(t, restartAsset)
		if err := restored.RestoreAccepted(log[:cut]); err != nil {
			t.Fatal(err)
		}
		for _, entry := range log[cut:] {
			if _, _, err := restored.ReplayAccepted(entry); err != nil {
				t.Fatal(err)
			}
		}
		_, got, _ := restored.Current()
		if equal := string(got) == string(raw); equal != want.Equal {
			t.Fatalf("kept at %d: equal %v, want %v", cut, equal, want.Equal)
		}
		if !reflect.DeepEqual(restored.replays, kernel.replays) {
			t.Fatalf("kept at %d: replay results differ", cut)
		}
	}
}

// Every member that names a binding or an epoch holds it, and each part of an
// epoch's identity counts: the other source's epoch of the same name and the
// same source's other epoch are not held by it.
func TestEndedRecordRemovalHoldsByEveryReference(t *testing.T) {
	source, epoch, binding := SourceID("source:a"), SourceEpochID("epoch:1"), NativeBindingID("binding:a")
	path := SourcePathRef{BindingID: "binding:other", SourceID: source, SourceEpochID: epoch, DriverGeneration: "1"}
	derived := func(path SourcePathRef) FactCandidate {
		return FactCandidate{Derivation: &Derivation{Inputs: []DerivationInput{{SourcePaths: []SourcePathRef{path}}}}}
	}
	for name, test := range map[string]struct {
		candidate FactCandidate
		held      []string
	}{
		"candidate binding":        {FactCandidate{BindingID: &binding}, []string{"a/1"}},
		"candidate epoch":          {FactCandidate{SourceEpochID: &epoch, Origin: OriginRef{SourceID: &source}}, []string{"a/1"}},
		"origin binding":           {FactCandidate{Origin: OriginRef{BindingID: &binding}}, []string{"a/1"}},
		"origin epoch":             {FactCandidate{Origin: OriginRef{SourceID: &source, SourceEpochID: &epoch}}, []string{"a/1"}},
		"origin epoch alone":       {FactCandidate{Origin: OriginRef{SourceEpochID: &epoch}}, []string{"a/1", "b/1"}},
		"causal origin binding":    {FactCandidate{Causal: &CausalContext{Origin: OriginRef{BindingID: &binding}}}, []string{"a/1"}},
		"causal origin epoch":      {FactCandidate{Causal: &CausalContext{Origin: OriginRef{SourceID: &source, SourceEpochID: &epoch}}}, []string{"a/1"}},
		"derivation path epoch":    {derived(path), []string{"a/1"}},
		"derivation path binding":  {derived(SourcePathRef{BindingID: binding, SourceID: "source:none", SourceEpochID: "epoch:none"}), []string{"a/1"}},
		"no reference":             {FactCandidate{}, nil},
		"another source's binding": {FactCandidate{BindingID: pointerTo(NativeBindingID("binding:b"))}, []string{"b/1"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := emptyRemovalState()
			for label, key := range map[string]sourceKey{"a/1": {source, epoch}, "a/2": {source, "epoch:2"}, "b/1": {"source:b", epoch}} {
				descriptor := SourceDescriptor{SourceID: key.source, SourceEpochID: key.epoch, State: SourceRetired}
				s.sources[key], s.originalSources[key] = descriptor, descriptor
				s.cursors[cursorKey{key.source, key.epoch, "1"}] = PublicationCursor{}
				s.cursors[cursorKey{key.source, key.epoch, "2"}] = PublicationCursor{}
				s.fences[cursorKey{key.source, key.epoch, "1"}] = GenerationFence{}
				id := NativeBindingID("binding:" + label[:1])
				if label == "a/2" {
					id = "binding:a2"
				}
				bound := NativeBinding{BindingID: id, SourceID: key.source, SourceEpochID: key.epoch, State: BindingRetired}
				s.bindings[id], s.originalBindings[id] = bound, bound
			}
			s.candidates["candidate:x"] = test.candidate
			s.removeEndedRecords()
			var held []string
			for label, key := range map[string]sourceKey{"a/1": {source, epoch}, "a/2": {source, "epoch:2"}, "b/1": {"source:b", epoch}} {
				_, stays := s.sources[key]
				if stays {
					held = append(held, label)
				}
				// Cursors of every generation and fences leave and stay with
				// their epoch.
				for _, generation := range []Uint64{"1", "2"} {
					if _, ok := s.cursors[cursorKey{key.source, key.epoch, generation}]; ok != stays {
						t.Fatalf("%s: cursor of generation %s", label, generation)
					}
				}
				if _, ok := s.fences[cursorKey{key.source, key.epoch, "1"}]; ok != stays {
					t.Fatalf("%s: fence", label)
				}
			}
			slices.Sort(held)
			if !slices.Equal(held, test.held) {
				t.Fatalf("held %v, want %v", held, test.held)
			}
		})
	}
}

// A withdrawn or retired resource keeps its recorded origin after that binding
// left; a current one needs a binding the snapshot holds.
func TestEndedRecordRemovalLeavesAResourcesRecordedOrigin(t *testing.T) {
	kernel := pvBaseKernel(t, nil)
	fence := publicationBatch("asset:pv", resourceDriverSource, resourceDriverEpoch, "2", "1", "2")
	fence.GenerationFences = []GenerationFence{publicationFence(resourceDriverSource, resourceDriverEpoch, "1", publicEvidence("9"))}
	held := applyResourceBatch(t, kernel, fence)
	if len(held.Bindings) != 1 {
		t.Fatalf("current resources hold the fenced binding: %+v", held.Bindings)
	}
	inactive := func(id ResourceID, state ResourceState, revision Uint64) Resource {
		resource := currentResource(t, kernel, id)
		resource.State, resource.Revision = state, revision
		return resource
	}
	withdraw := publicationBatch("asset:pv", resourceDriverSource, resourceDriverEpoch, "2", "2", held.Revisions.Semantic)
	withdraw.ResourceUpserts = []Resource{inactive("resource:dc-input:01", ResourceWithdrawn, "2"), inactive("resource:dc-input:02", ResourceWithdrawn, "2")}
	left := applyResourceBatch(t, kernel, withdraw)
	if len(left.Bindings) != 0 || len(left.IdentityLinks) != 0 || len(left.Fences) != 1 || left.Revisions.Identity == held.Revisions.Identity {
		t.Fatalf("the unheld binding stayed: %+v", left)
	}
	retire := publicationBatch("asset:pv", resourceDriverSource, resourceDriverEpoch, "2", "3", left.Revisions.Semantic)
	retire.ResourceUpserts = []Resource{inactive("resource:dc-input:01", ResourceRetired, "3")}
	retired := applyResourceBatch(t, kernel, retire)
	revive := publicationBatch("asset:pv", resourceDriverSource, resourceDriverEpoch, "2", "4", retired.Revisions.Semantic)
	revive.ResourceUpserts = []Resource{inactive("resource:dc-input:02", ResourceCurrent, "3")}
	rejectResourceBatch(t, kernel, revive, DanglingReference)
}

// An asset stored before ended records were removed can hold as many ended
// sources as the limit admits. Its next batch removes them and is admitted.
func TestEndedRecordRemovalAdmitsABatchOnAFullSetOfEndedSources(t *testing.T) {
	kernel := newTestPublicationKernel(t, restartAsset)
	batch, monotonic := restartBatch(t, 1, "0", 10, "5")
	if _, _, err := kernel.Apply(batch, monotonic); err != nil {
		t.Fatal(err)
	}
	full := cloneSnapshot(*kernel.current)
	full.Sources[0].State = SourceRetired
	for i := 1; i < maxSnapshotSources; i++ {
		ended := full.Sources[0]
		ended.SourceEpochID = SourceEpochID(fmt.Sprintf("epoch:ended:%02d", i))
		full.Sources = append(full.Sources, ended)
		cursor := full.Cursors[0]
		cursor.SourceEpochID = ended.SourceEpochID
		full.Cursors = append(full.Cursors, cursor)
	}
	slices.SortFunc(full.Sources, func(a, z SourceDescriptor) int { return compareSource(a, z) })
	slices.SortFunc(full.Cursors, compareCursor)
	// The facts and the link of the first epoch left when it was retired.
	full.Facts, full.Retained = []FactEnvelope{}, nil
	full.IdentityLinks[0].State = LinkWithdrawn
	full.Bindings[0].State = BindingRetired
	id, err := full.computedID()
	if err != nil {
		t.Fatal(err)
	}
	full.SnapshotID = id
	if err := full.Validate(); err != nil {
		t.Fatal(err)
	}
	kernel.current = &full

	next, monotonic := restartBatch(t, 2, full.Revisions.Semantic, 20, "5")
	next.SourceRetirements = []SourceEpochID{}
	sealPublicationBatch(t, &next)
	snapshot, _, err := kernel.Apply(next, monotonic)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Sources) != 1 || snapshot.Sources[0].SourceEpochID != "epoch:2" || len(snapshot.Bindings) != 1 || len(snapshot.Cursors) != 1 {
		t.Fatalf("snapshot holds %d sources, %d bindings, %d cursors", len(snapshot.Sources), len(snapshot.Bindings), len(snapshot.Cursors))
	}
}
