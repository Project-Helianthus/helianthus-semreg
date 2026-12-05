package tree_test

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func threeResourceWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.cuts.add(siteAsset("asset.a", "res:site", "res:grid1", "res:grid2"))
	return w
}

func lensRequest(pageSize int) graph.LensRequest {
	return graph.LensRequest{
		Lens: lensHierarchy, Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionBoth, Depth: 4, PageSize: pageSize,
	}
}

func idsOf(page graph.ResourcePage) []string {
	out := []string{}
	for _, r := range page.Resources {
		out = append(out, string(r.ResourceID))
	}
	return out
}

func TestGraphReadsCallTheFrozenFunctionsUnchanged(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	view := w.cuts.views[mustDigest(t, cut)]

	listed, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	want, err := graph.ListResources(view.Cut, view.Members, view.Catalog, graph.ListRequest{PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(listed.Page, want) {
		t.Fatalf("listing differs from graph.ListResources:\n%+v\n%+v", listed.Page, want)
	}
	if got := idsOf(listed.Page); !reflect.DeepEqual(got, []string{"res:grid1", "res:grid2", "res:site"}) {
		t.Fatalf("listing = %v", got)
	}

	request := graph.TraversalRequest{Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy, Direction: graph.DirectionBoth, Depth: 4, PageSize: 10}
	traversed, err := cut.Traverse(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	wantTraversal, err := graph.Traverse(view.Cut, view.Members, view.Catalog, request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(traversed.Page, wantTraversal) {
		t.Fatalf("traversal differs from graph.Traverse")
	}

	lens, err := cut.RetrieveLens(ctx, lensRequest(10))
	if err != nil {
		t.Fatal(err)
	}
	direct := lensRequest(10)
	direct.Members = view.Members
	wantLens, err := graph.RetrieveLens(view.Store, view.Catalog, direct, view.Evaluation)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(lens, wantLens) {
		t.Fatal("lens differs from graph.RetrieveLens")
	}

	catalog, err := cut.Catalog(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Digest != view.Catalog.Digest() || !reflect.DeepEqual(catalog.Planes, view.Catalog.Planes()) || !reflect.DeepEqual(catalog.Lenses, view.Catalog.Lenses()) || len(catalog.Entries) != len(view.Catalog.Elements()) {
		t.Fatal("catalog differs from the frozen catalog")
	}
	unpinned, err := w.tree.ListResources(ctx, graph.ListRequest{PageSize: 10})
	if err != nil || !reflect.DeepEqual(unpinned.Page.Resources, listed.Page.Resources) {
		t.Fatalf("an unpinned read uses the newest cut: %v", err)
	}
	if _, err := cut.ListResources(ctx, graph.ListRequest{PageSize: graph.MaxPageSize + 1}); semreg.ErrorIdentifier(err) != semreg.BoundsExceeded {
		t.Fatalf("a bound of the frozen read = %v, want bounds_exceeded", err)
	}
}

func mustDigest(t *testing.T, cut *tree.TreeCut) semreg.Digest {
	t.Helper()
	id := string(cut.ID())
	return semreg.Digest(id[:strings.LastIndex(id, ":")])
}

func TestPinnedReadNamesTheRevisionWhenThePinnedCutIsGone(t *testing.T) {
	w := threeResourceWorld(t)
	missing := semreg.Digest("sha256:" + strings.Repeat("0", 64))
	_, err := w.tree.ListResources(ctx, graph.ListRequest{CutID: &missing, PageSize: 5})
	coded := mustCode(t, err, semreg.RevisionConflict)
	if !strings.Contains(coded.Detail, string(missing)) {
		t.Fatalf("revision_conflict does not name the pinned revision: %q", coded.Detail)
	}
	cut := w.capture()
	if _, err := cut.Traverse(ctx, graph.TraversalRequest{CutID: &missing, Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy, Direction: graph.DirectionBoth, Depth: 1, PageSize: 5}); semreg.ErrorIdentifier(err) != semreg.RevisionConflict {
		t.Fatalf("pinned traversal = %v", err)
	}
	lens := lensRequest(5)
	lens.CutID = &missing
	if _, err := cut.RetrieveLens(ctx, lens); semreg.ErrorIdentifier(err) != semreg.RevisionConflict {
		t.Fatalf("pinned lens = %v", err)
	}
	pinnedOther, err := w.tree.ListResources(ctx, graph.ListRequest{CutID: idPtr(cut), PageSize: 5})
	if err != nil || pinnedOther.Page.CutID != mustDigest(t, cut) {
		t.Fatalf("a pin that is retained is served: %v", err)
	}
}

func idPtr(cut *tree.TreeCut) *semreg.Digest {
	id := string(cut.ID())
	d := semreg.Digest(id[:strings.LastIndex(id, ":")])
	return &d
}

func TestExpiredPinnedReadThroughTheTreeEntryPoint(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	first := mustDigest(t, cut)
	page, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 1})
	if err != nil || page.Page.NextPage == "" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	w.cuts.add(equipmentAsset("asset.b", "res:eq-b"))
	w.capture()
	w.cuts.advance(graph.CutRetention + time.Second)
	w.capture()

	_, err = cut.ListResources(ctx, graph.ListRequest{PageSize: 1, PageToken: page.Page.NextPage})
	coded := mustCode(t, err, semreg.RevisionConflict)
	if !strings.Contains(coded.Detail, string(first)) {
		t.Fatalf("expired pin does not name the revision: %q", coded.Detail)
	}
	expiredAt := w.cuts.now
	w.cuts.expired[first] = expiredAt
	other := w.capture()
	pin := first
	_, err = other.ListResources(ctx, graph.ListRequest{CutID: &pin, PageSize: 1})
	coded = mustCode(t, err, semreg.RevisionConflict)
	if !strings.Contains(coded.Detail, string(first)) || !strings.Contains(coded.Detail, "expired at "+expiredAt.UTC().Format(time.RFC3339Nano)) {
		t.Fatalf("an expired pin names its revision and expiry: %q", coded.Detail)
	}
	_, err = w.tree.RetrieveLens(ctx, graph.LensRequest{CutID: &pin, Lens: lensHierarchy, Entry: graph.EntryPoint{Kind: graph.EntryLensRoots}, Direction: graph.DirectionBoth, Depth: 1, PageSize: 1})
	mustCode(t, err, semreg.RevisionConflict)
}

func TestPageContinuationThroughAnInterveningCommit(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	first, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 2})
	if err != nil || first.Page.NextPage == "" {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	w.cuts.add(equipmentAsset("asset.b", "res:eq-b"))
	newest := w.capture()
	if mustDigest(t, newest) == mustDigest(t, cut) {
		t.Fatal("the commit did not change the cut")
	}
	second, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 2, PageToken: first.Page.NextPage})
	if err != nil {
		t.Fatalf("page two after a commit: %v", err)
	}
	if second.Page.CutID != first.Page.CutID || second.Page.Catalog != first.Page.Catalog {
		t.Fatalf("page two comes from another cut or catalog: %+v %+v", second.Page.CutID, first.Page.CutID)
	}
	if got := append(idsOf(first.Page), idsOf(second.Page)...); !reflect.DeepEqual(got, []string{"res:grid1", "res:grid2", "res:site"}) {
		t.Fatalf("pages = %v", got)
	}
	fresh, err := w.tree.ListResources(ctx, graph.ListRequest{PageSize: 10})
	if err != nil || fresh.Page.CutID == first.Page.CutID {
		t.Fatalf("an unpinned read serves the newest cut: %v", err)
	}
	moved := mustDigest(t, newest)
	if _, err := cut.ListResources(ctx, graph.ListRequest{CutID: &moved, PageSize: 2, PageToken: first.Page.NextPage}); semreg.ErrorIdentifier(err) != semreg.RevisionConflict {
		t.Fatalf("a token used against another cut = %v", err)
	}
	if _, err := cut.Traverse(ctx, graph.TraversalRequest{Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy, Direction: graph.DirectionBoth, Depth: 4, PageSize: 1}); err != nil {
		t.Fatal(err)
	}
}

func TestLensPageTwoAfterClockAdvanceAndAfterPublication(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	first, err := cut.RetrieveLens(ctx, lensRequest(1))
	if err != nil || first.NextPage == nil {
		t.Fatalf("lens page one = %+v, %v", first.Resources, err)
	}
	w.cuts.advanceEvaluation()
	w.cuts.add(equipmentAsset("asset.b", "res:eq-b"))
	w.capture()
	w.cuts.advanceEvaluation()

	request := lensRequest(1)
	request.PageToken = *first.NextPage
	second, err := cut.RetrieveLens(ctx, request)
	if err != nil {
		t.Fatalf("lens page two after the clock advanced and a publication: %v", err)
	}
	if second.Cut.CutID != first.Cut.CutID || second.Catalog != first.Catalog {
		t.Fatal("page two was not answered from the first page's cut and catalog")
	}
	if len(second.Resources) != 1 || second.Resources[0].Resource.ResourceID == first.Resources[0].Resource.ResourceID {
		t.Fatalf("page two = %+v", second.Resources)
	}
}

// racedCuts returns one capture from Lookup while its store already holds a
// later body of the same digest. Capture returns a different digest, so an
// open cut that names the raced id goes through lookup.
type racedCuts struct {
	lookup tree.CutView
	other  tree.CutView
}

func (r racedCuts) Capture(context.Context, driver.Filter) (tree.CutView, error) {
	return r.other, nil
}

func (r racedCuts) Lookup(context.Context, graph.CutRef) (tree.CutView, error) {
	return r.lookup, nil
}

func (r racedCuts) Resume(context.Context, driver.Cursor, driver.Filter) (driver.Changes, error) {
	return driver.Changes{}, nil
}

// TestPinnedReadServesTheCaptureItLookedUp pins a list and a traversal whose
// lookup still names the earlier capture while the shared store has already
// retained a later body of that digest. Completeness and omissions are the
// earlier capture's, on the tree entry and through an open cut that names it.
func TestPinnedReadServesTheCaptureItLookedUp(t *testing.T) {
	w := threeResourceWorld(t)
	earlier, err := w.cuts.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if earlier.Ref.Completeness != graph.CutComplete || len(earlier.Ref.NotIncluded) != 0 || earlier.Cut == nil {
		t.Fatalf("earlier capture %+v", earlier.Ref)
	}
	w.cuts.declared["asset.pending"] = graph.NotIncludedSourceUnavailable
	later, err := w.cuts.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if later.Ref.CutID != earlier.Ref.CutID || later.Ref.Completeness != graph.CutPartial || len(later.Ref.NotIncluded) != 1 {
		t.Fatalf("later capture %+v, earlier %s", later.Ref, earlier.Ref.CutID)
	}
	stored, err := w.cuts.store.ListResources(graph.ListRequest{CutID: &earlier.Ref.CutID, PageSize: 10})
	if err != nil || stored.Completeness != graph.CutPartial {
		t.Fatalf("store completeness = %s %v", stored.Completeness, err)
	}
	w.cuts.add(equipmentAsset("asset.b", "res:eq-b"))
	other, err := w.cuts.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if other.Ref.CutID == earlier.Ref.CutID {
		t.Fatal("the open cut shares the raced digest")
	}
	// The looked-up view is the earlier capture. Its store is the shared one,
	// which now retains the later body under the same digest.
	if _, err := w.cuts.store.ListResources(graph.ListRequest{CutID: &earlier.Ref.CutID, PageSize: 10}); err != nil || earlier.Store != w.cuts.store {
		t.Fatal("the earlier view does not point at the shared store")
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: installation, Bridge: bridge, Incarnation: incarnation, Lifecycle: w.life},
		Cuts:       racedCuts{lookup: earlier, other: other},
		Operations: w.ops,
	})
	if err != nil {
		t.Fatal(err)
	}
	pin := earlier.Ref.CutID
	listed, err := api.ListResources(ctx, graph.ListRequest{CutID: &pin, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if listed.Page.Completeness != graph.CutComplete || len(listed.NotIncluded) != 0 || listed.Page.CutID != pin {
		t.Fatalf("pinned list %s omissions %+v", listed.Page.Completeness, listed.NotIncluded)
	}
	traversal := graph.TraversalRequest{
		Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy,
		Direction: graph.DirectionBoth, Depth: 4, PageSize: 10, CutID: &pin,
	}
	traversed, err := api.Traverse(ctx, traversal)
	if err != nil {
		t.Fatal(err)
	}
	if traversed.Page.Completeness != graph.CutComplete || len(traversed.NotIncluded) != 0 || traversed.Page.CutID != pin {
		t.Fatalf("pinned traversal %s omissions %+v", traversed.Page.Completeness, traversed.NotIncluded)
	}
	opened, err := api.Capture(ctx, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if mustDigest(t, opened) == pin {
		t.Fatal("the open cut is the raced digest")
	}
	through, err := opened.ListResources(ctx, graph.ListRequest{CutID: &pin, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if through.Page.Completeness != graph.CutComplete || len(through.NotIncluded) != 0 {
		t.Fatalf("open cut naming the pin listed %s omissions %+v", through.Page.Completeness, through.NotIncluded)
	}
	traversedThrough, err := opened.Traverse(ctx, traversal)
	if err != nil {
		t.Fatal(err)
	}
	if traversedThrough.Page.Completeness != graph.CutComplete || len(traversedThrough.NotIncluded) != 0 {
		t.Fatalf("open cut naming the pin traversed %s omissions %+v", traversedThrough.Page.Completeness, traversedThrough.NotIncluded)
	}
}

func TestPartialCutNamesTheOmittedAssetAndItsReason(t *testing.T) {
	w := threeResourceWorld(t)
	w.cuts.add(equipmentAsset("asset.stopped", "res:eq-stopped"))
	w.cuts.stopped["asset.stopped"] = true
	cut := w.capture()

	want := []graph.NotIncludedAsset{{AssetID: "asset.stopped", Reason: graph.NotIncludedSourceUnavailable}}
	listed, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 10})
	if err != nil || !reflect.DeepEqual(listed.NotIncluded, want) || listed.Page.Completeness != graph.CutPartial {
		t.Fatalf("list = %+v %v", listed.NotIncluded, err)
	}
	traversed, err := cut.Traverse(ctx, graph.TraversalRequest{Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy, Direction: graph.DirectionBoth, Depth: 4, PageSize: 10})
	if err != nil || !reflect.DeepEqual(traversed.NotIncluded, want) {
		t.Fatalf("traverse = %+v %v", traversed.NotIncluded, err)
	}
	lens, err := cut.RetrieveLens(ctx, lensRequest(10))
	if err != nil || !reflect.DeepEqual(lens.Cut.NotIncluded, want) || lens.Cut.Completeness != graph.CutPartial {
		t.Fatalf("lens = %+v %v", lens.Cut, err)
	}
	for _, id := range idsOf(listed.Page) {
		if id == "res:eq-stopped" {
			t.Fatal("the stopped asset's resource is listed")
		}
	}
	complete := threeResourceWorld(t).capture()
	again, err := complete.ListResources(ctx, graph.ListRequest{PageSize: 10})
	if err != nil || len(again.NotIncluded) != 0 || again.Page.Completeness != graph.CutComplete {
		t.Fatalf("a complete cut has no omissions: %+v %v", again.NotIncluded, err)
	}
}

func TestTreeCutKeepsItsCapturedBodyWhenTheSameDigestIsRetainedAgain(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	listFirst, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 1})
	if err != nil || listFirst.Page.NextPage == "" {
		t.Fatalf("list page one = %+v, %v", listFirst.Page, err)
	}
	traverseRequest := graph.TraversalRequest{Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy, Direction: graph.DirectionBoth, Depth: 4, PageSize: 1}
	traverseFirst, err := cut.Traverse(ctx, traverseRequest)
	if err != nil || traverseFirst.Page.NextPage == "" {
		t.Fatalf("traverse page one = %+v, %v", traverseFirst.Page, err)
	}
	lensFirst, err := cut.RetrieveLens(ctx, lensRequest(1))
	if err != nil || lensFirst.NextPage == nil {
		t.Fatalf("lens page one = %+v, %v", lensFirst.Resources, err)
	}

	// A later capture of the same snapshots that adds an omitted asset keeps the
	// digest and is retained under it again.
	w.cuts.declared["asset.pending"] = graph.NotIncludedSourceUnavailable
	later := w.capture()
	if mustDigest(t, later) != mustDigest(t, cut) {
		t.Fatal("the later capture was meant to share the first capture's digest")
	}

	listSecond, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 1, PageToken: listFirst.Page.NextPage})
	if err != nil {
		t.Fatalf("list page two: %v", err)
	}
	if listSecond.Page.Completeness != graph.CutComplete || len(listSecond.NotIncluded) != 0 {
		t.Fatalf("an earlier capture listed the later capture's body: %+v beside %+v", listSecond.Page.Completeness, listSecond.NotIncluded)
	}
	traverseRequest.PageToken = traverseFirst.Page.NextPage
	traverseSecond, err := cut.Traverse(ctx, traverseRequest)
	if err != nil || traverseSecond.Page.Completeness != graph.CutComplete || len(traverseSecond.NotIncluded) != 0 {
		t.Fatalf("traverse page two = %+v %+v, %v", traverseSecond.Page.Completeness, traverseSecond.NotIncluded, err)
	}
	request := lensRequest(1)
	request.PageToken = *lensFirst.NextPage
	lensSecond, err := cut.RetrieveLens(ctx, request)
	if err != nil {
		t.Fatalf("lens page two: %v", err)
	}
	if lensSecond.Cut.Completeness != graph.CutComplete || len(lensSecond.Cut.NotIncluded) != 0 {
		t.Fatalf("an earlier capture served the later capture's lens body: %+v", lensSecond.Cut)
	}
	fresh, err := later.ListResources(ctx, graph.ListRequest{PageSize: 10})
	if err != nil || fresh.Page.Completeness != graph.CutPartial || len(fresh.NotIncluded) != 1 {
		t.Fatalf("the later capture serves its own body: %+v %+v, %v", fresh.Page.Completeness, fresh.NotIncluded, err)
	}

	// Once the source no longer retains the cut, the read is revision_conflict
	// naming the revision.
	w.cuts.add(equipmentAsset("asset.b", "res:eq-b"))
	w.capture()
	w.cuts.advance(graph.CutRetention + time.Second)
	_, err = cut.ListResources(ctx, graph.ListRequest{PageSize: 1, PageToken: listFirst.Page.NextPage})
	coded := mustCode(t, err, semreg.RevisionConflict)
	if !strings.Contains(coded.Detail, string(mustDigest(t, cut))) {
		t.Fatalf("an expired capture does not name its revision: %q", coded.Detail)
	}
	if _, err := cut.RetrieveLens(ctx, request); semreg.ErrorIdentifier(err) != semreg.RevisionConflict {
		t.Fatalf("an expired capture's lens = %v", err)
	}
}

// TestCapacityEvictionBetweenLookupAndContinuationIsRevisionConflict pins a
// list and a traversal whose lookup still returns the capture after capacity
// eviction has removed that cut from the store. PageSize 1 yields a
// continuation. Recording it fails, and the read is revision_conflict rather
// than a page whose continuation already fails.
func TestCapacityEvictionBetweenLookupAndContinuationIsRevisionConflict(t *testing.T) {
	w := threeResourceWorld(t)
	earlier, err := w.cuts.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if earlier.Cut == nil || earlier.Catalog == nil || earlier.Store == nil {
		t.Fatal("the capture has no cut to read")
	}
	listed, err := graph.ListResources(earlier.Cut, earlier.Members, earlier.Catalog, graph.ListRequest{PageSize: 1})
	if err != nil || listed.NextPage == "" {
		t.Fatalf("list page = %+v %v", listed, err)
	}
	traversal := graph.TraversalRequest{
		Entry: graph.EntryPoint{Kind: graph.EntrySites}, Lens: lensHierarchy,
		Direction: graph.DirectionBoth, Depth: 4, PageSize: 1,
	}
	walked, err := graph.Traverse(earlier.Cut, earlier.Members, earlier.Catalog, traversal)
	if err != nil || walked.NextPage == "" {
		t.Fatalf("traversal page = %+v %v", walked, err)
	}
	for i := 0; i < graph.MaxRetainedCuts; i++ {
		w.cuts.advance(time.Nanosecond)
		name := strconv.Itoa(i)
		w.cuts.add(equipmentAsset(semreg.AssetID("asset.cap"+name), "res:cap"+name))
		if _, err := w.cuts.build(driver.Filter{}); err != nil {
			t.Fatal(err)
		}
	}
	pin := earlier.Ref.CutID
	if _, err := w.cuts.Lookup(ctx, graph.CutRef{CutID: pin}); err != nil {
		t.Fatalf("lookup after capacity eviction = %v", err)
	}
	if _, err := w.cuts.store.ListResources(graph.ListRequest{CutID: &pin, PageSize: 1}); err == nil {
		t.Fatal("capacity eviction did not remove the cut")
	}
	if _, err := w.tree.ListResources(ctx, graph.ListRequest{CutID: &pin, PageSize: 1}); err == nil {
		t.Fatal("pinned list returned a page after the cut was evicted")
	} else {
		coded := mustCode(t, err, semreg.RevisionConflict)
		if !strings.Contains(coded.Detail, string(pin)) {
			t.Fatal(err)
		}
	}
	if _, err := w.tree.Traverse(ctx, graph.TraversalRequest{
		Entry: traversal.Entry, Lens: traversal.Lens, Direction: traversal.Direction,
		Depth: traversal.Depth, PageSize: 1, CutID: &pin,
	}); err == nil {
		t.Fatal("pinned traversal returned a page after the cut was evicted")
	} else {
		coded := mustCode(t, err, semreg.RevisionConflict)
		if !strings.Contains(coded.Detail, string(pin)) {
			t.Fatal(err)
		}
	}
}

func TestCatalogOnACaptureWhoseCutExpiredIsRevisionConflict(t *testing.T) {
	w := threeResourceWorld(t)
	cut := w.capture()
	if _, err := cut.Catalog(ctx); err != nil {
		t.Fatalf("catalog of a retained cut: %v", err)
	}
	id := mustDigest(t, cut)
	expiredAt := w.cuts.now
	w.cuts.expired[id] = expiredAt
	if _, err := cut.ListResources(ctx, graph.ListRequest{PageSize: 1}); err == nil {
		t.Fatal("list on an expired cut succeeded")
	}
	_, err := cut.Catalog(ctx)
	coded := mustCode(t, err, semreg.RevisionConflict)
	if !strings.Contains(coded.Detail, string(id)) || !strings.Contains(coded.Detail, "expired at "+expiredAt.UTC().Format(time.RFC3339Nano)) {
		t.Fatalf("catalog on an expired cut names the revision and expiry: %q", coded.Detail)
	}
}

func TestScopedLensPageDetachesResourcesAndCandidates(t *testing.T) {
	w := threeResourceWorld(t)
	tariff := assetSpec{
		id: "asset.tariff",
		resources: []semreg.Resource{
			slotResource("res:tariff", "resource.tariff", semreg.AnchorFunction, "slot-tariff"),
		},
		facts: []semreg.FactKey{{
			PackID: "helianthus.pack.energy_management", PackVersion: "1.0.0",
			FactID: "energy.tariff.calendar_period_pattern",
			Dimensions: []semreg.Dimension{{
				ID:    "energy.dimension.tariff",
				Value: semreg.Value{Kind: semreg.ValueText, Text: text("res:tariff")},
			}},
		}},
	}
	w.cuts.add(tariff)
	w.cuts.declared["asset.pending"] = graph.NotIncludedSourceUnavailable
	filter := driver.Filter{Assets: []semreg.AssetID{tariff.id, "asset.pending"}}
	input := w.tree.SemanticInput(filter)
	capture, err := input.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	comparison, err := w.tree.Capture(ctx, tree.CutOptions{Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens:      "lens.energy_flow",
		Entry:     graph.EntryPoint{Kind: graph.EntryResource, Resource: "res:tariff"},
		Direction: graph.DirectionBoth, Depth: 1, PageSize: 1,
	}
	want, err := comparison.RetrieveLens(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	page, err := input.RetrieveLens(ctx, capture.Ref, request)
	if err != nil || !reflect.DeepEqual(page, want) {
		t.Fatalf("scoped page differs from the captured tree page: %v", err)
	}
	if len(page.Resources) != 1 || len(page.Facts) != 1 || len(page.Facts[0].Candidates) != 1 ||
		len(page.Cut.Members) != 1 || len(page.Cut.NotIncluded) != 1 {
		t.Fatalf("expected one resource, fact candidate, member and omission: %+v", page)
	}

	*page.Resources[0].Resource.Anchor.Slot = "slot-edited"
	page.Resources[0].Resource.Anchor.Evidence[0] = evidence("edited anchor")
	*page.Facts[0].Candidates[0].Value.Boolean = true
	page.Facts[0].Candidates[0].Evidence[0] = evidence("edited candidate")
	page.Cut.Members[0].AssetID = "asset.edited"
	page.Cut.NotIncluded[0].Reason = graph.NotIncludedExcluded

	again, err := input.RetrieveLens(ctx, capture.Ref, request)
	if err != nil || !reflect.DeepEqual(again, want) {
		t.Fatalf("scoped page changed after the caller edited its previous result: %v", err)
	}
}
