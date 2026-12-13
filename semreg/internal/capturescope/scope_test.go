package capturescope_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/internal/capturescope"
)

func TestScopeSharesConcurrentResultsAndExpiresWithDerivedContexts(t *testing.T) {
	parent := context.Background()
	readerContext, end := capturescope.Open(parent)
	scoped := readerContext("kind_a", "inst.1", 1)
	derived, cancel := context.WithCancel(scoped)
	defer cancel()
	failed := errors.New("retained source failed")
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	source := capturescope.Wrap(func(context.Context) (int32, error) {
		n := calls.Add(1)
		if n == 1 {
			close(started)
			<-release
		}
		return n, failed
	})

	var reads sync.WaitGroup
	for _, ctx := range []context.Context{scoped, derived, scoped, derived} {
		reads.Add(1)
		go func(ctx context.Context) {
			defer reads.Done()
			if got, err := source(ctx); got != 1 || err != failed {
				t.Errorf("shared result = %d, %v, want 1 and the original error", got, err)
			}
		}(ctx)
	}
	<-started
	close(release)
	reads.Wait()
	if calls.Load() != 1 {
		t.Fatalf("active scope performed %d source calls", calls.Load())
	}

	end()
	for i, ctx := range []context.Context{scoped, derived, parent} {
		want := int32(i + 2)
		if got, err := source(ctx); got != want || err != failed {
			t.Fatalf("call after scope ended = %d, %v, want %d and the original error", got, err, want)
		}
	}
}
