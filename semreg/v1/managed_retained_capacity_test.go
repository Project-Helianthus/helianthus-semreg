package semreg

import "testing"

func TestRetainedAdmissionPreservesManagedEndpointReplacement(t *testing.T) {
	const facts = 59
	k, err := testPublicationKernelWithOptions("asset:capacity", PublicationOptions{RetainedObservationCapacity: 2 * facts})
	if err != nil {
		t.Fatal(err)
	}
	applyAdmission(t, k, admissionSet(facts, "1", "1", "0"))
	next := admissionSet(facts, "2", "1", "1")
	next.GenerationFences = []GenerationFence{publicationFence(next.SourceID, next.SourceEpochID, "1", publicEvidence("9"))}
	fork, err := k.Fork()
	if err != nil {
		t.Fatal(err)
	}
	result := applyAdmission(t, fork, next)
	if len(result.Retained) != facts {
		t.Fatalf("replacement retained %d of %d observations", len(result.Retained), facts)
	}
	d, err := fork.RetainedCapacity()
	if err != nil || d.CurrentObserved != facts || d.RecoveryBlocked {
		t.Fatalf("replacement reservation: %+v (%v)", d, err)
	}
	over := admissionSet(1, "2", "2", result.Revisions.Semantic)
	over.FactUpserts[0].CandidateID = "candidate:capacity:2:extra"
	over.FactUpserts[0].Key.FactID = "fact.extra"
	sealPublicationBatch(t, &over)
	assertRejectedUnchanged(t, fork, over, BoundsExceeded)

	first := admissionSet(facts, "1", "1", "0")
	sealPublicationBatch(t, &first)
	sealPublicationBatch(t, &next)
	defaultKernel := newTestPublicationKernel(t, "asset:capacity")
	if err := defaultKernel.RestoreAccepted([]AcceptedPublication{{first, publicationMonotonic}, {next, publicationMonotonic}}); err != nil {
		t.Fatalf("restore accepted history under a smaller provision: %v", err)
	}
	d, err = defaultKernel.RetainedCapacity()
	if err != nil || d.CurrentObserved != facts || d.Retained != facts || !d.RecoveryBlocked {
		t.Fatalf("restored reservation: %+v (%v)", d, err)
	}
}

func TestRetainedObservationCapacityRejectsOutOfRangeOptions(t *testing.T) {
	for _, limit := range []int{-1, maxSnapshotRetained + 1} {
		_, err := testPublicationKernelWithOptions("asset:capacity", PublicationOptions{RetainedObservationCapacity: limit})
		if ErrorIdentifier(err) != BoundsExceeded {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
}
