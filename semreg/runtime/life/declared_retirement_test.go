package life

import (
	"context"
	"errors"
	"reflect"
	"testing"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestTrackedPublisherPreservesOptionalDeclaredRetirement(t *testing.T) {
	ctx := context.Background()
	type retirement interface {
		RetireOwnedDeclaredCandidate(v1.FactKey, v1.CandidateID) error
	}

	t.Run("base transaction", func(t *testing.T) {
		inner := &testPublisher{}
		track := newTracker()
		tx, err := (trackedPublisher{inner: inner, track: track}).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := tx.(retirement); ok {
			t.Fatal("base transaction unexpectedly supports declared retirement")
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if inner.commits != 1 || track.open != 0 {
			t.Fatalf("commits = %d, open = %d", inner.commits, track.open)
		}
	})

	for _, finish := range []string{"commit", "abort"} {
		t.Run(finish, func(t *testing.T) {
			base := &testPublisher{}
			inner := &retirementTransaction{testTransaction: &testTransaction{pub: base}}
			track := newTracker()
			tx, err := (trackedPublisher{inner: retirementPublisher{inner}, track: track}).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			port, ok := tx.(retirement)
			if !ok {
				t.Fatal("tracked transaction lost declared retirement")
			}
			resource := "resource:test"
			key := v1.FactKey{
				PackID: "helianthus.pack.synthetic", PackVersion: "1.2.3", FactID: "synthetic.measurement",
				Dimensions: []v1.Dimension{{ID: "synthetic.dimension", Value: v1.Value{Kind: v1.ValueText, Text: &resource}}},
			}
			id := v1.CandidateID("candidate:committed@epoch")
			if err := port.RetireOwnedDeclaredCandidate(key, id); err != errStageRetirement {
				t.Fatalf("retirement error = %v, want inner error", err)
			}
			if !reflect.DeepEqual(inner.key, key) || inner.id != id || track.open != 1 {
				t.Fatalf("forwarded (%+v, %q), open = %d", inner.key, inner.id, track.open)
			}
			if finish == "commit" {
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if base.commits != 1 || base.aborts != 0 || track.open != 0 {
					t.Fatalf("commits = %d, aborts = %d, open = %d", base.commits, base.aborts, track.open)
				}
			}
			if err := tx.Abort(ctx); err != nil {
				t.Fatal(err)
			}
			if base.aborts != 1 || track.open != 0 {
				t.Fatalf("aborts = %d, open = %d", base.aborts, track.open)
			}
		})
	}
}

type retirementPublisher struct {
	tx *retirementTransaction
}

func (p retirementPublisher) Begin(context.Context) (driver.PublicationTransaction, error) {
	return p.tx, nil
}

var errStageRetirement = errors.New("synthetic retirement stage failure")

type retirementTransaction struct {
	*testTransaction
	key v1.FactKey
	id  v1.CandidateID
}

func (t *retirementTransaction) RetireOwnedDeclaredCandidate(key v1.FactKey, id v1.CandidateID) error {
	t.key, t.id = key, id
	return errStageRetirement
}
