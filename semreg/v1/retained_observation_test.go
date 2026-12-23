package semreg

import (
	"bytes"
	"reflect"
	"testing"
)

func retainedResult(t *testing.T, view EvaluationView, id CandidateID) EvaluatedRetainedObservation {
	t.Helper()
	for _, record := range view.Retained {
		if record.Observation.Candidate.CandidateID == id {
			return record
		}
	}
	t.Fatalf("missing retained observation %s", id)
	return EvaluatedRetainedObservation{}
}

func TestRetainedObservationGenerationFenceLifecycle(t *testing.T) {
	kernel := newTestPublicationKernel(t, "asset:retained")
	initial := completePublicationBatch("asset:retained", "source:retained", "epoch:retained", "binding:old", "1", "1", "0")
	power := initial.FactUpserts[0]
	power.CandidateID, power.Key.FactID = "candidate:power:old", "fact.power"
	power.Times = Times{ReceivedAt: TimePoint{UnixNanoseconds: "1000", ClockID: "clock.utc", UncertaintyNS: "0"}, ReceiptMonotonic: MonotonicPoint{ClockEpochID: "clock-epoch:retained", Nanoseconds: "100"}, EvaluatedAt: TimePoint{UnixNanoseconds: "1000", ClockID: "clock.utc", UncertaintyNS: "0"}, EvaluateMonotonic: MonotonicPoint{ClockEpochID: "clock-epoch:retained", Nanoseconds: "100"}}
	power.FreshnessPolicy = FreshnessPolicy{PolicyID: "policy:retained", Version: "1.0.0", FreshForNS: "30", RetainForNS: "120", MaxWallUncertaintyNS: "0"}
	initial.FactUpserts = []FactCandidate{power}
	sealPublicationBatch(t, &initial)
	if _, _, err := kernel.Apply(initial, MonotonicPoint{ClockEpochID: "clock-epoch:retained", Nanoseconds: "100"}); err != nil {
		t.Fatal(err)
	}

	transition := publicationBatch("asset:retained", "source:retained", "epoch:retained", "2", "1", "1")
	transition.BindingUpserts = []NativeBinding{publicationBinding("asset:retained", "source:retained", "epoch:retained", "binding:new", "2")}
	transition.GenerationFences = []GenerationFence{publicationFence("source:retained", "epoch:retained", "1", publicEvidence("9"))}
	// A current independent field advances on the replacement path while the
	// failed power field is never rebound to that path.
	voltage := publicationCandidate("candidate:voltage:new", "fact.voltage", true, "source:retained", "epoch:retained", "binding:new", "2")
	transition.FactUpserts = []FactCandidate{voltage}
	sealPublicationBatch(t, &transition)
	result, raw, err := kernel.Apply(transition, MonotonicPoint{ClockEpochID: "clock-epoch:retained", Nanoseconds: "110"})
	if err != nil {
		t.Fatal(err)
	}
	if hasCandidate(result, power.CandidateID) || len(result.Retained) != 1 {
		t.Fatalf("fenced observation was not represented only as retained state: %+v", result)
	}
	retained := result.Retained[0]
	if retained.Contract != ContractRetainedObservationV1 || retained.Removal != RetainedRemovalGenerationFence || !reflect.DeepEqual(retained.Candidate, power) || retained.Candidate.BindingID == voltage.BindingID {
		t.Fatalf("retained observation changed its original binding/value/times/evidence: %+v", retained)
	}
	if !hasCandidate(result, voltage.CandidateID) || result.Revisions.Facts != "2" {
		t.Fatalf("independent replacement observation did not advance: %+v", result)
	}
	canonical, err := CanonicalJSON(result)
	if err != nil || !bytes.Equal(raw, canonical) || result.Validate() != nil {
		t.Fatalf("retained snapshot is not canonical/valid: %v", err)
	}
	view, err := EvaluateSnapshot(result, EvaluationContext{EvaluatedAt: TimePoint{UnixNanoseconds: "1030", ClockID: "clock.utc", UncertaintyNS: "0"}, EvaluateMonotonic: MonotonicPoint{ClockEpochID: "clock-epoch:retained", Nanoseconds: "130"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := retainedResult(t, view, power.CandidateID); got.Observation.Removal != RetainedRemovalGenerationFence || got.Freshness != FreshnessStale {
		t.Fatalf("retained evaluation: %+v", got)
	}
	if hasCandidate(result, power.CandidateID) {
		t.Fatal("retained observation became current operation/precondition input")
	}

	bad := publicationBatch("asset:retained", "source:retained", "epoch:retained", "2", "2", "2")
	bad.FactUpserts = []FactCandidate{publicationCandidate("candidate:bad", "fact.power", true, "source:retained", "epoch:retained", "binding:old", "1")}
	sealPublicationBatch(t, &bad)
	assertRejectedUnchanged(t, kernel, bad, InvalidValue)

	before, beforeBytes, _ := kernel.Current()
	expired, view, raw, _, err := kernel.CurrentAt(EvaluationContext{EvaluatedAt: TimePoint{UnixNanoseconds: "1120", ClockID: "clock.utc", UncertaintyNS: "0"}, EvaluateMonotonic: MonotonicPoint{ClockEpochID: "clock-epoch:retained", Nanoseconds: "220"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Retained) != 0 || !reflect.DeepEqual(expired, before) || !bytes.Equal(raw, beforeBytes) {
		t.Fatalf("current/readback expiry mutated snapshot or exposed retained state: %+v", view)
	}
}

func TestRetainedObservationSourceEpochRetirement(t *testing.T) {
	kernel := newTestPublicationKernel(t, "asset:retained-epoch")
	initial := completePublicationBatch("asset:retained-epoch", "source:retained-epoch", "epoch:old", "binding:old", "1", "1", "0")
	sealPublicationBatch(t, &initial)
	if _, _, err := kernel.Apply(initial, publicationMonotonic); err != nil {
		t.Fatal(err)
	}
	restart := publicationBatch("asset:retained-epoch", "source:retained-epoch", "epoch:new", "1", "1", "1")
	restart.SourceUpserts = []SourceDescriptor{publicationSource("source:retained-epoch", "epoch:new")}
	restart.SourceRetirements = []SourceEpochID{"epoch:old"}
	restart.BindingUpserts = []NativeBinding{publicationBinding("asset:retained-epoch", "source:retained-epoch", "epoch:new", "binding:new", "1")}
	restart.FactUpserts = []FactCandidate{publicationCandidate("candidate:new", "fact.voltage", true, "source:retained-epoch", "epoch:new", "binding:new", "1")}
	sealPublicationBatch(t, &restart)
	result, _, err := kernel.Apply(restart, publicationMonotonic)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Retained) != 1 || result.Retained[0].Candidate.SourceEpochID == nil || *result.Retained[0].Candidate.SourceEpochID != "epoch:old" || result.Retained[0].Removal != RetainedRemovalSourceRetirement || !hasCandidate(result, "candidate:new") {
		t.Fatalf("epoch retirement did not preserve original retained path and independent current fact: %+v", result)
	}
}

func TestRetainedObservationFenceThenRetirementPreservesRemoval(t *testing.T) {
	k := newTestPublicationKernel(t, "asset:sequential")
	initial := completePublicationBatch("asset:sequential", "source:sequential", "epoch:one", "binding:one", "1", "1", "0")
	sealPublicationBatch(t, &initial)
	if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
		t.Fatal(err)
	}
	fence := publicationBatch("asset:sequential", "source:sequential", "epoch:one", "2", "1", "1")
	fence.GenerationFences = []GenerationFence{publicationFence("source:sequential", "epoch:one", "1", publicEvidence("9"))}
	sealPublicationBatch(t, &fence)
	if _, _, err := k.Apply(fence, publicationMonotonic); err != nil {
		t.Fatal(err)
	}
	retire := publicationBatch("asset:sequential", "source:sequential", "epoch:two", "1", "1", "2")
	retire.SourceUpserts = []SourceDescriptor{publicationSource("source:sequential", "epoch:two")}
	retire.SourceRetirements = []SourceEpochID{"epoch:one"}
	sealPublicationBatch(t, &retire)
	s, _, err := k.Apply(retire, publicationMonotonic)
	if err != nil || len(s.Retained) != 1 || s.Retained[0].Removal != RetainedRemovalGenerationFence || s.Retained[0].Candidate.BindingID == nil || bindingByID(t, s, *s.Retained[0].Candidate.BindingID).State != BindingRetired {
		t.Fatalf("sequential retention: %v %+v", err, s.Retained)
	}
}

func TestRetainedObservationMultipleFencesThenRetirement(t *testing.T) {
	const asset = AssetID("asset:sequential-many")
	const source = SourceID("source:meter")
	const epoch = SourceEpochID("epoch:meter:1")
	k := newTestPublicationKernel(t, asset)
	initial := completePublicationBatch(asset, source, epoch, "binding:meter:2", "2", "1", "0")
	initial.FactUpserts[0].CandidateID = "candidate:meter:voltage"
	sealPublicationBatch(t, &initial)
	if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		generation Uint64
		prior      Uint64
		binding    NativeBindingID
		revision   Uint64
		expected   Uint64
		evidence   Uint64
	}{
		{"4", "2", "binding:meter:4", "2", "1", "7"},
		{"6", "4", "binding:meter:6", "3", "2", "8"},
		{"8", "6", "binding:meter:8", "4", "3", "9"},
	}
	for _, step := range steps {
		batch := publicationBatch(asset, source, epoch, step.generation, "1", step.expected)
		batch.BindingUpserts = []NativeBinding{publicationBinding(asset, source, epoch, step.binding, step.generation)}
		batch.GenerationFences = []GenerationFence{publicationFence(source, epoch, step.prior, publicEvidence(string(step.evidence)))}
		if step.generation != "8" {
			candidate := publicationCandidate("candidate:meter:voltage", "fact.power", true, source, epoch, step.binding, step.generation)
			candidate.Revision = step.revision
			batch.FactUpserts = []FactCandidate{candidate}
		}
		sealPublicationBatch(t, &batch)
		if _, _, err := k.Apply(batch, publicationMonotonic); err != nil {
			t.Fatalf("generation %s: %v", step.generation, err)
		}
	}

	retire := publicationBatch(asset, source, "epoch:meter:2", "1", "1", "4")
	retire.SourceUpserts = []SourceDescriptor{publicationSource(source, "epoch:meter:2")}
	retire.SourceRetirements = []SourceEpochID{epoch}
	retire.BindingUpserts = []NativeBinding{publicationBinding(asset, source, "epoch:meter:2", "binding:meter:new", "1")}
	retire.FactUpserts = []FactCandidate{publicationCandidate("candidate:meter:current", "fact.voltage", true, source, "epoch:meter:2", "binding:meter:new", "1")}
	sealPublicationBatch(t, &retire)
	snapshot, _, err := k.Apply(retire, publicationMonotonic)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Retained) != 3 || !hasCandidate(snapshot, "candidate:meter:current") || sourceByEpoch(t, snapshot, epoch).State != SourceRetired || retainedObservationOrderError(snapshot.Retained) != nil {
		t.Fatalf("multiple fence retirement: %+v", snapshot)
	}
	for _, record := range snapshot.Retained {
		if record.Removal != RetainedRemovalGenerationFence || record.Candidate.BindingID == nil || bindingByID(t, snapshot, *record.Candidate.BindingID).State != BindingRetired {
			t.Fatalf("retained transition changed: %+v", record)
		}
	}
}

func TestRetainedObservationStableCandidateIDHistoryAndOrdering(t *testing.T) {
	kernel := newTestPublicationKernel(t, "asset:retained-history")
	initial := completePublicationBatch("asset:retained-history", "source:retained-history", "epoch:retained-history", "binding:one", "1", "1", "0")
	stable := initial.FactUpserts[0]
	stable.CandidateID = "candidate:stable"
	initial.FactUpserts = []FactCandidate{stable}
	sealPublicationBatch(t, &initial)
	if _, _, err := kernel.Apply(initial, publicationMonotonic); err != nil {
		t.Fatal(err)
	}

	transition := func(generation, expected Uint64, oldBinding, newBinding NativeBindingID, revision Uint64) Snapshot {
		batch := publicationBatch("asset:retained-history", "source:retained-history", "epoch:retained-history", generation, "1", expected)
		batch.BindingUpserts = []NativeBinding{publicationBinding("asset:retained-history", "source:retained-history", "epoch:retained-history", newBinding, generation)}
		previous := Uint64("1")
		if generation == "3" {
			previous = "2"
		}
		batch.GenerationFences = []GenerationFence{publicationFence("source:retained-history", "epoch:retained-history", previous, publicEvidence("9"))}
		replacement := publicationCandidate("candidate:stable", "fact.power", true, "source:retained-history", "epoch:retained-history", newBinding, generation)
		replacement.Revision = revision
		batch.FactUpserts = []FactCandidate{replacement}
		sealPublicationBatch(t, &batch)
		if err := batch.Validate(); err != nil {
			t.Fatalf("replacement batch invalid: %v", err)
		}
		result, _, err := kernel.Apply(batch, publicationMonotonic)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	second := transition("2", "1", "binding:one", "binding:two", "2")
	if len(second.Retained) != 1 || !hasCandidate(second, "candidate:stable") || second.Retained[0].Candidate.BindingID == nil || *second.Retained[0].Candidate.BindingID != "binding:one" {
		t.Fatalf("same candidate ID did not retain immutable old observation beside current replacement: %+v", second)
	}
	view, err := EvaluateSnapshot(second, EvaluationContext{EvaluatedAt: TimePoint{UnixNanoseconds: "200", ClockID: "clock.utc", UncertaintyNS: "0"}, EvaluateMonotonic: publicationMonotonic})
	if err != nil || view.Validate() != nil || len(view.Retained) != 1 || view.Retained[0].Observation.Candidate.CandidateID != "candidate:stable" || !reflect.DeepEqual(view.Retained[0].Observation, second.Retained[0]) {
		t.Fatalf("same-ID retained evaluation/digest binding: view=%+v err=%v", view, err)
	}
	third := transition("3", "2", "binding:two", "binding:three", "3")
	if len(third.Retained) != 2 || !hasCandidate(third, "candidate:stable") || retainedObservationOrderError(third.Retained) != nil {
		t.Fatalf("repeated stable-ID replacements lost historical observations: %+v", third)
	}
	unordered := cloneSnapshot(third)
	unordered.Retained[0], unordered.Retained[1] = unordered.Retained[1], unordered.Retained[0]
	recomputeSnapshotID(t, &unordered)
	requireID(t, unordered.Validate(), NoncanonicalOrder)
	duplicate := cloneSnapshot(third)
	duplicate.Retained = append(duplicate.Retained, duplicate.Retained[0])
	recomputeSnapshotID(t, &duplicate)
	requireID(t, duplicate.Validate(), DuplicateKey)
}

func TestRetainedObservationExplicitWithdrawalRemovesHistoricalRecords(t *testing.T) {
	kernel := newTestPublicationKernel(t, "asset:retained-withdrawal")
	initial := completePublicationBatch("asset:retained-withdrawal", "source:retained-withdrawal", "epoch:retained-withdrawal", "binding:old", "1", "1", "0")
	old := initial.FactUpserts[0]
	sealPublicationBatch(t, &initial)
	if _, _, err := kernel.Apply(initial, publicationMonotonic); err != nil {
		t.Fatal(err)
	}
	fence := publicationBatch("asset:retained-withdrawal", "source:retained-withdrawal", "epoch:retained-withdrawal", "2", "1", "1")
	fence.GenerationFences = []GenerationFence{publicationFence("source:retained-withdrawal", "epoch:retained-withdrawal", "1", publicEvidence("9"))}
	sealPublicationBatch(t, &fence)
	retained, _, err := kernel.Apply(fence, publicationMonotonic)
	if err != nil || len(retained.Retained) != 1 {
		t.Fatalf("fence retained fixture: %+v %v", retained, err)
	}
	withdraw := publicationBatch("asset:retained-withdrawal", "source:retained-withdrawal", "epoch:retained-withdrawal", "2", "2", "2")
	withdraw.FactWithdrawals = []CandidateID{old.CandidateID}
	sealPublicationBatch(t, &withdraw)
	result, _, err := kernel.Apply(withdraw, publicationMonotonic)
	if err != nil || len(result.Retained) != 0 || len(result.Facts) != 0 || !reflect.DeepEqual(result.Sources, retained.Sources) || !reflect.DeepEqual(result.Fences, retained.Fences) {
		t.Fatalf("retained explicit withdrawal changed unrelated state: result=%+v err=%v", result, err)
	}
	// The fence ended the binding and the withdrawn observation was all that
	// held it, so it leaves; its current epoch keeps its descriptor and fence.
	if len(result.Bindings) != 0 || len(result.IdentityLinks) != 0 || len(result.Services) != 0 || len(result.Capabilities) != 0 {
		t.Fatalf("unheld fenced binding stayed: %+v", result)
	}
}

func TestRetainedObservationRetirementReplay(t *testing.T) {
	k := newTestPublicationKernel(t, "asset:sequential-replay")
	initial := completePublicationBatch("asset:sequential-replay", "source:meter", "epoch:meter:1", "binding:meter:1", "1", "1", "0")
	sealPublicationBatch(t, &initial)
	if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
		t.Fatal(err)
	}
	fence := publicationBatch("asset:sequential-replay", "source:meter", "epoch:meter:1", "2", "1", "1")
	fence.GenerationFences = []GenerationFence{publicationFence("source:meter", "epoch:meter:1", "1", publicEvidence("9"))}
	sealPublicationBatch(t, &fence)
	if _, _, err := k.Apply(fence, publicationMonotonic); err != nil {
		t.Fatal(err)
	}
	retire := publicationBatch("asset:sequential-replay", "source:meter", "epoch:meter:2", "1", "1", "2")
	retire.SourceUpserts = []SourceDescriptor{publicationSource("source:meter", "epoch:meter:2")}
	retire.SourceRetirements = []SourceEpochID{"epoch:meter:1"}
	sealPublicationBatch(t, &retire)
	before, beforeRaw, err := k.Apply(retire, publicationMonotonic)
	if err != nil {
		t.Fatal(err)
	}
	replayed, replayedRaw, err := k.Apply(retire, publicationMonotonic)
	if err != nil || !reflect.DeepEqual(replayed, before) || !bytes.Equal(replayedRaw, beforeRaw) {
		t.Fatalf("retirement replay changed retained state: %v", err)
	}
}

func TestRetainedObservationRetirementRejectsForeignAxes(t *testing.T) {
	t.Run("foreign-source", func(t *testing.T) {
		k := newTestPublicationKernel(t, "asset:foreign-source")
		initial := completePublicationBatch("asset:foreign-source", "source:meter", "epoch:meter:1", "binding:meter", "1", "1", "0")
		sealPublicationBatch(t, &initial)
		if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		other := publicationBatch("asset:foreign-source", "source:other", "epoch:other:1", "1", "1", "1")
		other.SourceUpserts = []SourceDescriptor{publicationSource("source:other", "epoch:other:1")}
		sealPublicationBatch(t, &other)
		if _, _, err := k.Apply(other, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		bad := publicationBatch("asset:foreign-source", "source:meter", "epoch:meter:1", "1", "2", "2")
		bad.SourceRetirements = []SourceEpochID{"epoch:other:1"}
		sealPublicationBatch(t, &bad)
		assertRejectedUnchanged(t, k, bad, StaleSourceEpoch)
	})

	t.Run("foreign-epoch", func(t *testing.T) {
		k := newTestPublicationKernel(t, "asset:foreign-epoch")
		initial := completePublicationBatch("asset:foreign-epoch", "source:meter", "epoch:meter:1", "binding:meter", "1", "1", "0")
		sealPublicationBatch(t, &initial)
		if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		bad := publicationBatch("asset:foreign-epoch", "source:meter", "epoch:meter:1", "1", "2", "1")
		bad.SourceRetirements = []SourceEpochID{"epoch:meter:other"}
		sealPublicationBatch(t, &bad)
		assertRejectedUnchanged(t, k, bad, StaleSourceEpoch)
	})

	t.Run("foreign-generation", func(t *testing.T) {
		k := newTestPublicationKernel(t, "asset:foreign-generation")
		initial := completePublicationBatch("asset:foreign-generation", "source:meter", "epoch:meter:1", "binding:meter", "7", "1", "0")
		sealPublicationBatch(t, &initial)
		if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		bad := publicationBatch("asset:foreign-generation", "source:meter", "epoch:meter:1", "6", "1", "1")
		bad.SourceRetirements = []SourceEpochID{"epoch:meter:1"}
		sealPublicationBatch(t, &bad)
		assertRejectedUnchanged(t, k, bad, StaleDriverGeneration)
	})

	t.Run("already-retired", func(t *testing.T) {
		k := newTestPublicationKernel(t, "asset:already-retired")
		initial := completePublicationBatch("asset:already-retired", "source:meter", "epoch:meter:1", "binding:meter", "1", "1", "0")
		sealPublicationBatch(t, &initial)
		if _, _, err := k.Apply(initial, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		retire := publicationBatch("asset:already-retired", "source:meter", "epoch:meter:2", "1", "1", "1")
		retire.SourceUpserts = []SourceDescriptor{publicationSource("source:meter", "epoch:meter:2")}
		retire.SourceRetirements = []SourceEpochID{"epoch:meter:1"}
		sealPublicationBatch(t, &retire)
		if _, _, err := k.Apply(retire, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		bad := publicationBatch("asset:already-retired", "source:meter", "epoch:meter:2", "1", "2", "2")
		bad.SourceRetirements = []SourceEpochID{"epoch:meter:1"}
		sealPublicationBatch(t, &bad)
		assertRejectedUnchanged(t, k, bad, StaleSourceEpoch)
	})
}
