package semreg

import (
	"bytes"
	"testing"
)

// A publication log that holds a value with and one without the
// direction-unstated mark is stored in its canonical bytes, decoded and
// restored into an empty kernel. The restored kernel holds the same bytes, for
// the current candidates and after a fence moved them to retained history.
func TestStoredPublicationKeepsDirectionMarkAfterRestart(t *testing.T) {
	const marked, converted CandidateID = "candidate:binding:a", "candidate:binding:a:converted"
	quantity := func() *Value {
		return &Value{Kind: ValueQuantity, Quantity: &Quantity{Number: Decimal{Coefficient: "-15", Exponent10: 2}, Unit: "unit.watt"}}
	}
	first := completePublicationBatch("asset:direction", "source:a", "epoch:a", "binding:a", "1", "1", "0")
	first.FactUpserts[0].Value = quantity()
	first.FactUpserts[0].Quality.Reasons = []DefinitionID{ReasonDirectionUnstated}
	other := publicationCandidate(converted, "fact.power.other", true, "source:a", "epoch:a", "binding:a", "1")
	other.Value = quantity()
	first.FactUpserts = append(first.FactUpserts, other)
	sealPublicationBatch(t, &first)
	fence := publicationBatch("asset:direction", "source:a", "epoch:a", "1", "2", "1")
	fence.GenerationFences = []GenerationFence{publicationFence("source:a", "epoch:a", "1", publicEvidence("9"))}
	sealPublicationBatch(t, &fence)

	kernel := newTestPublicationKernel(t, "asset:direction")
	var stored [][]byte
	check := func(candidates []FactCandidate) {
		t.Helper()
		found := map[CandidateID]bool{}
		for _, candidate := range candidates {
			found[candidate.CandidateID] = true
			if candidate.Quality.DirectionUnstated() != (candidate.CandidateID == marked) {
				t.Fatalf("%s reasons = %v", candidate.CandidateID, candidate.Quality.Reasons)
			}
			if candidate.Value == nil || *candidate.Value.Quantity != *quantity().Quantity {
				t.Fatalf("%s value = %+v", candidate.CandidateID, candidate.Value)
			}
		}
		if !found[marked] || !found[converted] {
			t.Fatalf("candidates = %v", found)
		}
	}
	for _, batch := range []PublicationBatch{first, fence} {
		if _, _, err := kernel.Apply(batch, publicationMonotonic); err != nil {
			t.Fatal(err)
		}
		raw, err := CanonicalJSON(batch)
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, raw)

		var log []AcceptedPublication
		for _, entry := range stored {
			decoded, err := Decode[PublicationBatch](entry)
			if err != nil {
				t.Fatal(err)
			}
			log = append(log, AcceptedPublication{decoded, publicationMonotonic})
		}
		restarted := newTestPublicationKernel(t, "asset:direction")
		if err := restarted.RestoreAccepted(log); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(mustCurrentBytes(t, kernel), mustCurrentBytes(t, restarted)) {
			t.Fatal("restored publication differs")
		}
		snapshot, _, _ := restarted.Current()
		var candidates []FactCandidate
		for _, envelope := range snapshot.Facts {
			candidates = append(candidates, envelope.Candidates...)
		}
		for _, retained := range snapshot.Retained {
			candidates = append(candidates, retained.Candidate)
		}
		check(candidates)
	}
}
