package semreg

import (
	"bytes"
	"errors"
	"testing"
)

// conditionalApplies are the two entries that ask before they commit.
var conditionalApplies = map[string]func(*PublicationKernel, PublicationBatch, func(Snapshot) error) (Snapshot, []byte, error){
	"ApplyIf": func(k *PublicationKernel, batch PublicationBatch, accept func(Snapshot) error) (Snapshot, []byte, error) {
		return k.ApplyIf(batch, publicationMonotonic, accept)
	},
	"ReplayAcceptedIf": func(k *PublicationKernel, batch PublicationBatch, accept func(Snapshot) error) (Snapshot, []byte, error) {
		return k.ReplayAcceptedIf(AcceptedPublication{Batch: batch, PublicationMonotonic: publicationMonotonic}, accept)
	},
}

func TestConditionalApplyCommitsOnlyWhatIsAccepted(t *testing.T) {
	for name, apply := range conditionalApplies {
		t.Run(name, func(t *testing.T) {
			kernel, accepted := publicationKernelAtSequence32(t)
			current, before := mustCurrent(t, kernel)
			next := publicationBatch("asset:site", "source:a", "epoch:a", "1", "33", current.Revisions.Semantic)
			candidate := candidateByID(t, current, "candidate:binding:a")
			candidate.Revision, candidate.Value = "2", pointerRecord(booleanValue(false))
			next.FactUpserts = []FactCandidate{candidate}
			sealPublicationBatch(t, &next)

			// The same batch applied without a condition says what it makes.
			plain, err := kernel.Fork()
			if err != nil {
				t.Fatal(err)
			}
			_, want, err := plain.Apply(next, publicationMonotonic)
			if err != nil {
				t.Fatal(err)
			}

			refusal := errors.New("refused")
			var offered Snapshot
			if _, _, err := apply(kernel, next, func(snapshot Snapshot) error { offered = snapshot; return refusal }); err != refusal {
				t.Fatalf("error = %v, want the one accept returned", err)
			}
			if !bytes.Equal(mustCanonical(t, offered), want) {
				t.Fatal("accept was not offered the snapshot the batch makes")
			}
			if _, raw := mustCurrent(t, kernel); !bytes.Equal(raw, before) {
				t.Fatal("a refused batch changed the current snapshot")
			}
			if _, raw, err := kernel.Apply(accepted, publicationMonotonic); err != nil || !bytes.Equal(raw, before) {
				t.Fatalf("a refused batch changed the replay result: %v", err)
			}

			var kept Snapshot
			returned, raw, err := apply(kernel, next, func(snapshot Snapshot) error { kept = snapshot; return nil })
			if err != nil || !bytes.Equal(raw, want) || returned.SnapshotID != kept.SnapshotID {
				t.Fatalf("an accepted batch made another snapshot: %v", err)
			}
			// What accept keeps, what the call returns, the current snapshot and
			// the replay result are detached from the kernel.
			mutateReturnedSnapshot(t, &kept, raw)
			read, currentRaw := mustCurrent(t, kernel)
			if !bytes.Equal(currentRaw, want) {
				t.Fatal("a change of the accepted snapshot reached the kernel")
			}
			mutateReturnedSnapshot(t, &read, currentRaw)
			calls := 0
			repeated, replayed, err := apply(kernel, next, func(Snapshot) error { calls++; return refusal })
			if err != nil || calls != 0 || !bytes.Equal(replayed, want) || !bytes.Equal(mustCanonical(t, repeated), want) {
				t.Fatalf("a repeated batch: %v, accept called %d times", err, calls)
			}
			mutateReturnedSnapshot(t, &repeated, replayed)
			if _, raw := mustCurrent(t, kernel); !bytes.Equal(raw, want) {
				t.Fatal("a change of the replay result reached the current snapshot")
			}
		})
	}
}
