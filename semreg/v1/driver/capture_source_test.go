package driver_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestOncePerCaptureOutsideTreeForwardsEveryCall(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	failed := errors.New("retained source failed")
	calls := 0
	source := driver.OncePerCapture(func(ctx context.Context) ([]int, error) {
		if ctx != parent {
			t.Fatalf("source received a different context: %v", ctx)
		}
		calls++
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []int{calls}, failed
	})

	for want := 1; want <= 2; want++ {
		value, err := source(parent)
		if len(value) != 1 || value[0] != want || err != failed {
			t.Fatalf("call %d returned %v, %v", want, value, err)
		}
	}
	cancel()
	if value, err := source(parent); value != nil || err != context.Canceled || calls != 3 {
		t.Fatalf("canceled call returned %v, %v after %d calls", value, err, calls)
	}
}
