package tree_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestGroupedCaptureDoesNotUseSingleCaptureOnAnOrdinarySource(t *testing.T) {
	w := scopedWorld(t)
	input := w.tree.SemanticInput(driver.Filter{})
	if capture, err := input.CaptureGroups(context.Background(), []driver.Filter{{}, {}}); err == nil ||
		!reflect.DeepEqual(capture, driver.GroupedCapture{}) || w.cuts.captures != 0 {
		t.Fatalf("unsupported grouped capture = %+v, %v, ordinary captures %d", capture, err, w.cuts.captures)
	}
	if capture, err := input.CaptureGroups(context.Background(), nil); err != nil ||
		!reflect.DeepEqual(capture, driver.GroupedCapture{Groups: []driver.CapturedGroup{}}) || w.cuts.captures != 0 {
		t.Fatalf("empty grouped capture = %+v, %v, ordinary captures %d", capture, err, w.cuts.captures)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if capture, err := input.CaptureGroups(ctx, []driver.Filter{{}}); !errors.Is(err, context.Canceled) ||
		!reflect.DeepEqual(capture, driver.GroupedCapture{}) {
		t.Fatalf("cancelled grouped capture = %+v, %v", capture, err)
	}
	if _, err := input.Capture(context.Background(), driver.Filter{}); err != nil || w.cuts.captures != 1 {
		t.Fatalf("ordinary capture failed: %v, ordinary captures %d", err, w.cuts.captures)
	}
}

func TestRelationReadDoesNotUseCaptureOnAnOrdinarySource(t *testing.T) {
	w := scopedWorld(t)
	input := w.tree.SemanticInput(driver.Filter{})
	got, err := input.ReadRelations(context.Background(), driver.RelationQuery{})
	if err == nil || !reflect.DeepEqual(got, driver.RelationRead{}) || w.cuts.captures != 0 {
		t.Fatalf("unsupported relation read = %+v, %v, ordinary captures %d", got, err, w.cuts.captures)
	}
}
