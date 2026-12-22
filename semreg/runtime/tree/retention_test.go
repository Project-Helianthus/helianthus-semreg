package tree_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// probedCuts is fakeCuts with a lookup that can fail and that counts how often
// the alternate captures of a looked-up cut are loaded.
type probedCuts struct {
	*fakeCuts
	lookupErr error
	loads     int
}

func (p *probedCuts) Lookup(c context.Context, ref graph.CutRef) (tree.CutView, error) {
	if p.lookupErr != nil {
		return tree.CutView{}, p.lookupErr
	}
	view, err := p.fakeCuts.Lookup(c, ref)
	if err != nil {
		return view, err
	}
	view.LensAttempts = func() []tree.LensAttempt {
		p.loads++
		return nil
	}
	return view, nil
}

func probedWorld(t *testing.T) (*world, *probedCuts, *tree.Tree) {
	t.Helper()
	w := scopedWorld(t)
	probe := &probedCuts{fakeCuts: w.cuts}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: installation, Bridge: bridge, Incarnation: incarnation, Lifecycle: w.life},
		Cuts:       probe,
		Operations: w.ops,
	})
	if err != nil {
		t.Fatal(err)
	}
	return w, probe, api
}

// TestScopedReadsReturnARetentionLookupFailure pins a lookup that fails for a
// reason other than expiry. A lens and a sum of a captured cut return that
// failure, and the captured view is still there once the lookup works again.
func TestScopedReadsReturnARetentionLookupFailure(t *testing.T) {
	backend := errors.New("retention backend is unavailable")
	for _, failure := range []error{backend, context.Canceled, context.DeadlineExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			_, probe, api := probedWorld(t)
			input := api.SemanticInput(driver.Filter{})
			cut, err := input.Capture(ctx, driver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			probe.lookupErr = failure
			lens, err := input.RetrieveLens(ctx, cut.Ref, lensRequest(1))
			if !errors.Is(err, failure) || !reflect.DeepEqual(lens, graph.LensResult{}) {
				t.Fatalf("lens = %+v, %v, want %v", lens.Cut, err, failure)
			}
			sum, err := input.SumMembers(ctx, cut.Ref, lensRequest(5), powerFact, "res:site")
			if !errors.Is(err, failure) || !reflect.DeepEqual(sum, graph.MemberSum{}) {
				t.Fatalf("sum = %+v, %v, want %v", sum, err, failure)
			}
			// A reference this session never captured is still dangling.
			_, err = input.RetrieveLens(ctx, graph.CutRef{CutID: cut.Ref.CutID}, lensRequest(1))
			mustCode(t, err, semreg.DanglingReference)
			probe.lookupErr = nil
			if _, err := input.RetrieveLens(ctx, cut.Ref, lensRequest(1)); err != nil {
				t.Fatalf("the failed lookup dropped the captured view: %v", err)
			}
		})
	}
}

// TestPinnedReadsLoadAlternateCapturesOnlyForAContinuation pins which pinned
// reads ask the cut source for the other captures of the cut: a lens read that
// carries a page token, and no listing, traversal or first lens page.
func TestPinnedReadsLoadAlternateCapturesOnlyForAContinuation(t *testing.T) {
	_, probe, api := probedWorld(t)
	captured, err := probe.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	pin := captured.Ref.CutID
	if _, err := api.ListResources(ctx, graph.ListRequest{CutID: &pin, PageSize: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.Traverse(ctx, graph.TraversalRequest{
		CutID: &pin, Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy,
		Direction: graph.DirectionBoth, Depth: 4, PageSize: 1,
	}); err != nil {
		t.Fatal(err)
	}
	request := lensRequest(1)
	request.CutID = &pin
	first, err := api.RetrieveLens(ctx, request)
	if err != nil || first.NextPage == nil {
		t.Fatalf("first page %+v %v", first.Cut, err)
	}
	if probe.loads != 0 {
		t.Fatalf("reads without a page token loaded the alternate captures %d times", probe.loads)
	}
	request.PageToken = *first.NextPage
	if _, err := api.RetrieveLens(ctx, request); err != nil {
		t.Fatal(err)
	}
	if probe.loads != 1 {
		t.Fatalf("a continuation loaded the alternate captures %d times", probe.loads)
	}
}
