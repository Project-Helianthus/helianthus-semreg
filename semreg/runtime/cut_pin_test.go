package runtime

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// TestCutIDPinResolvesTheLatestUnfilteredView pins each field that decides
// which stored view a lookup returns.
//
// CutID: an id-only ref of another digest conflicts, so dropping the cut-id
// comparison in unfiltered would return this cut's view.
// Completeness, Members, NotIncluded: a ref that carries any one of them is
// the full-reference lookup. Returning the unfiltered view for such a ref
// would mean idOnly ignored that field.
// Filter: the id-only ref returns the empty-filter view, not the filtered
// view stored under the same cut id. Returning the filtered view would mean
// unfiltered ignored the filter.
// Order: two unfiltered views of one cut id resolve to the later one. A
// full-reference lookup of the earlier view still returns that earlier view.
func TestCutIDPinResolvesTheLatestUnfilteredView(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref.Completeness != graph.CutPartial || len(first.Omissions) != 1 || first.Omissions[0].AssetID != "asset:held" || len(first.Filter.Assets) != 0 {
		t.Fatalf("unfiltered capture = %+v %+v", first.Ref, first.Omissions)
	}
	filtered, err := svc.CaptureView(ctx, driver.Filter{Assets: []v1.AssetID{installationAsset, "asset:unit.one"}})
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(filtered.Ref, first.Ref) || len(filtered.Filter.Assets) == 0 || len(filtered.Omissions) != 0 {
		t.Fatalf("filtered capture = %+v omissions %+v", filtered.Ref, filtered.Omissions)
	}
	// The pin still names the partial unfiltered view. The shared store is what
	// the host lists from, so its body has to be that view and not the complete
	// filtered capture of the same digest.
	pinned, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if err != nil {
		t.Fatal(err)
	}
	page, err := svc.store.ListResources(graph.ListRequest{CutID: &first.Ref.CutID, PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if page.CutID != first.Ref.CutID || page.Completeness != pinned.Ref.Completeness || page.Completeness == graph.CutComplete || len(pinned.Omissions) == 0 {
		t.Fatalf("pinned listing %s omissions %+v, unfiltered %s, filtered %s", page.Completeness, pinned.Omissions, pinned.Ref.Completeness, filtered.Ref.Completeness)
	}
	openPlain(t, svc, "unit.quiet", "asset:quiet", "source:quiet", "epoch:quiet", "1")
	second, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(second.Ref, first.Ref) || len(second.Filter.Assets) != 0 {
		t.Fatalf("later unfiltered capture = %+v", second.Ref)
	}

	got, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Ref, second.Ref) || len(got.Filter.Assets) != 0 {
		t.Fatalf("id-only lookup = %+v, want the later unfiltered view %+v", got.Ref, second.Ref)
	}
	if reflect.DeepEqual(got.Ref, filtered.Ref) || reflect.DeepEqual(got.Ref, first.Ref) {
		t.Fatal("id-only lookup returned another view of the same cut id")
	}

	heldFirst, err := svc.Lookup(ctx, first.Ref)
	if err != nil || !reflect.DeepEqual(heldFirst.Ref, first.Ref) || len(heldFirst.Filter.Assets) != 0 {
		t.Fatalf("full reference of the earlier unfiltered view = %+v %v", heldFirst.Ref, err)
	}
	heldFiltered, err := svc.Lookup(ctx, filtered.Ref)
	if err != nil || !reflect.DeepEqual(heldFiltered.Ref, filtered.Ref) || !reflect.DeepEqual(heldFiltered.Filter, filtered.Filter) {
		t.Fatalf("full reference of the filtered view = %+v %v", heldFiltered.Ref, err)
	}

	other := digestOf("pin.other")
	if _, err := svc.Lookup(ctx, graph.CutRef{CutID: other}); v1.ErrorIdentifier(err) != v1.RevisionConflict || !strings.Contains(err.Error(), string(other)) {
		t.Fatalf("another cut id = %v", err)
	}
	withCompleteness := graph.CutRef{CutID: filtered.Ref.CutID, Completeness: graph.CutComplete, Members: filtered.Ref.Members, NotIncluded: filtered.Ref.NotIncluded}
	if filtered.Ref.Completeness == graph.CutComplete {
		withCompleteness.Completeness = graph.CutPartial
	}
	if _, err := svc.Lookup(ctx, withCompleteness); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("a different completeness = %v", err)
	}
	if len(filtered.Ref.Members) < 2 {
		t.Fatalf("member vector = %+v", filtered.Ref.Members)
	}
	withMembers := filtered.Ref
	withMembers.Members = append([]graph.CutMember(nil), filtered.Ref.Members[:len(filtered.Ref.Members)-1]...)
	if _, err := svc.Lookup(ctx, withMembers); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("a shorter member vector = %v", err)
	}
	withOmission := filtered.Ref
	withOmission.NotIncluded = append([]graph.NotIncludedAsset{}, graph.NotIncludedAsset{AssetID: "asset:extra", Reason: graph.NotIncludedSourceUnavailable})
	if _, err := svc.Lookup(ctx, withOmission); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("a different omission vector = %v", err)
	}

	// A page token issued for the filtered capture must not be accepted by a
	// digest pin. That read would return the filtered completeness and omissions.
	lensReq := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	filteredPage, err := svc.RetrieveLens(ctx, filtered.Ref, lensReq)
	if err != nil || filteredPage.NextPage == nil || filteredPage.Cut.Completeness != filtered.Ref.Completeness || len(filteredPage.Cut.NotIncluded) != 0 {
		t.Fatalf("filtered token page %+v %v", filteredPage.Cut, err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := filtered.Ref.CutID
	lensReq.CutID = &shared
	lensReq.PageToken = *filteredPage.NextPage
	if got, err := api.RetrieveLens(ctx, lensReq); err == nil {
		t.Fatalf("digest pin served %+v for a token of the filtered capture %+v", got.Cut, filtered.Ref)
	} else {
		requireIdent(t, err, v1.RevisionConflict)
		if !strings.Contains(err.Error(), string(shared)) {
			t.Fatal(err)
		}
	}
}

// TestCutIDPinFollowsTheRestoredUnfilteredReference pins a complete capture,
// a later partial capture of the same digest, then a capture that restores
// the complete reference. The digest pin is that restored view. A listing
// from it reports the restored completeness and an empty omission vector.
func TestCutIDPinFollowsTheRestoredUnfilteredReference(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	complete, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if complete.Ref.Completeness != graph.CutComplete || len(complete.Omissions) != 0 || len(complete.Filter.Assets) != 0 {
		t.Fatalf("complete capture %+v omissions %+v", complete.Ref, complete.Omissions)
	}
	held := openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	partial, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if partial.Ref.CutID != complete.Ref.CutID || reflect.DeepEqual(partial.Ref, complete.Ref) || partial.Ref.Completeness != graph.CutPartial || len(partial.Omissions) != 1 || len(partial.Filter.Assets) != 0 {
		t.Fatalf("partial capture %+v omissions %+v, complete %+v", partial.Ref, partial.Omissions, complete.Ref)
	}
	commit(t, held, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(held.spec, "registry:held")}
	}, nil)
	svc.markFailed(held.id)
	restored, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Ref, complete.Ref) || len(restored.Filter.Assets) != 0 || len(restored.Omissions) != 0 {
		t.Fatalf("restored %+v omissions %+v, complete %+v", restored.Ref, restored.Omissions, complete.Ref)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := complete.Ref.CutID
	listed, err := api.ListResources(ctx, graph.ListRequest{CutID: &id, PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if listed.Page.CutID != id || listed.Page.Completeness != graph.CutComplete || len(listed.NotIncluded) != 0 {
		t.Fatalf("pinned listing %s omissions %+v, restored %+v, partial %+v", listed.Page.Completeness, listed.NotIncluded, restored.Ref, partial.Ref)
	}
	pinned, err := svc.Lookup(ctx, graph.CutRef{CutID: id})
	if err != nil || !reflect.DeepEqual(pinned.Ref, restored.Ref) || len(pinned.Omissions) != 0 || len(pinned.Filter.Assets) != 0 {
		t.Fatalf("digest pin %+v omissions %+v, want %+v, %v", pinned.Ref, pinned.Omissions, restored.Ref, err)
	}
	heldPartial, err := svc.Lookup(ctx, partial.Ref)
	if err != nil || !reflect.DeepEqual(heldPartial.Ref, partial.Ref) {
		t.Fatalf("partial full reference %+v %v", heldPartial.Ref, err)
	}
}

// TestCutIDPinRejectsAFilteredTokenOfTheSharedReference pins a lens page
// token issued from a filtered capture whose full reference is the
// unfiltered capture's. A digest continuation does not accept that token.
// The full reference does. A token issued from the unfiltered capture still
// continues.
func TestCutIDPinRejectsAFilteredTokenOfTheSharedReference(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Filter.Assets) != 0 || first.Ref.CutID == "" {
		t.Fatalf("unfiltered capture %+v", first.Ref)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	unfilteredPage, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: first.Ref.CutID}, request)
	if err != nil || unfilteredPage.NextPage == nil || unfilteredPage.Cut.CutID != first.Ref.CutID {
		t.Fatalf("unfiltered token page %+v %v", unfilteredPage.Cut, err)
	}
	clock.advance(time.Second)
	covered, err := svc.CaptureView(ctx, driver.Filter{Assets: assetsIn(first)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(covered.Ref, first.Ref) || len(covered.Filter.Assets) == 0 || reflect.DeepEqual(covered.Evaluation, first.Evaluation) {
		t.Fatalf("covering filter %+v %+v, unfiltered %+v", covered.Ref, covered.Filter, first.Ref)
	}
	filteredPage, err := svc.RetrieveLens(ctx, covered.Ref, request)
	if err != nil || filteredPage.NextPage == nil || filteredPage.Cut.CutID != covered.Ref.CutID || *filteredPage.NextPage == *unfilteredPage.NextPage {
		t.Fatalf("filtered token page %+v, capture %+v, %v", filteredPage.Cut, covered.Ref, err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := first.Ref.CutID
	request.CutID = &shared
	request.PageToken = *filteredPage.NextPage
	if got, err := api.RetrieveLens(ctx, request); err == nil {
		t.Fatalf("digest pin served %+v for a token of the filtered evaluation", got.Cut)
	} else {
		requireIdent(t, err, v1.RevisionConflict)
		if !strings.Contains(err.Error(), string(shared)) {
			t.Fatal(err)
		}
	}
	request.CutID = nil
	request.PageToken = *filteredPage.NextPage
	continued, err := svc.RetrieveLens(ctx, covered.Ref, request)
	if err != nil || continued.Cut.CutID != covered.Ref.CutID {
		t.Fatalf("full reference continuation %+v %v", continued.Cut, err)
	}
	request.PageToken = *unfilteredPage.NextPage
	held, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *unfilteredPage.NextPage,
	})
	if err != nil || held.Cut.CutID != first.Ref.CutID {
		t.Fatalf("unfiltered continuation %+v %v", held.Cut, err)
	}
}

// TestCutIDPinRejectsAFilteredTokenIssuedBeforeTheUnfilteredCapture is the
// other capture order. The filtered capture issues the token, then the
// unfiltered capture of that same reference is stored. A digest continuation
// still rejects the filtered token. The full reference still continues it,
// and a token issued from the unfiltered capture still continues. An empty
// reference continues the filtered token on either side of that recapture.
// A later unfiltered capture of the same digest with a different omission
// vector does not make the digest accept the filtered token.
func TestCutIDPinRejectsAFilteredTokenIssuedBeforeTheUnfilteredCapture(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	assets := installedAssets(t, svc)
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	filtered, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Filter.Assets) == 0 || filtered.Ref.CutID == "" {
		t.Fatalf("filtered capture %+v", filtered.Ref)
	}
	filteredPage, err := svc.RetrieveLens(ctx, graph.CutRef{}, request)
	if err != nil || filteredPage.NextPage == nil || filteredPage.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("filtered token page %+v %v", filteredPage.Cut, err)
	}
	before, err := svc.RetrieveLens(ctx, graph.CutRef{}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	})
	if err != nil || before.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("empty reference before the unfiltered capture %+v %v", before.Cut, err)
	}
	clock.advance(time.Second)
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unfiltered.Ref, filtered.Ref) || len(unfiltered.Filter.Assets) != 0 || reflect.DeepEqual(unfiltered.Evaluation, filtered.Evaluation) {
		t.Fatalf("unfiltered %+v %+v, filtered %+v", unfiltered.Ref, unfiltered.Filter, filtered.Ref)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := filtered.Ref.CutID
	rejected, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *filteredPage.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v for a token issued before the unfiltered capture", rejected.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	continued, err := svc.RetrieveLens(ctx, filtered.Ref, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	})
	if err != nil || continued.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("full reference continuation %+v %v", continued.Cut, err)
	}
	emptyAfter, err := svc.RetrieveLens(ctx, graph.CutRef{}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	})
	if err != nil || emptyAfter.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("empty reference after the unfiltered capture %+v %v", emptyAfter.Cut, err)
	}
	unfilteredPage, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared,
	})
	if err != nil || unfilteredPage.NextPage == nil || *unfilteredPage.NextPage == *filteredPage.NextPage {
		t.Fatalf("unfiltered token page %+v %v", unfilteredPage.Cut, err)
	}
	held, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *unfilteredPage.NextPage,
	})
	if err != nil || held.Cut.CutID != unfiltered.Ref.CutID {
		t.Fatalf("unfiltered continuation %+v %v", held.Cut, err)
	}
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	partial, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if partial.Ref.CutID != shared || reflect.DeepEqual(partial.Ref, filtered.Ref) || reflect.DeepEqual(partial.Omissions, filtered.Omissions) {
		t.Fatalf("partial recapture %+v omissions %+v, filtered %+v %+v", partial.Ref, partial.Omissions, filtered.Ref, filtered.Omissions)
	}
	again, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *filteredPage.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v after a partial recapture of the same digest", again.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	still, err := svc.RetrieveLens(ctx, filtered.Ref, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	})
	if err != nil || still.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("full reference after the partial recapture %+v %v", still.Cut, err)
	}
	unfilteredStill, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *unfilteredPage.NextPage,
	})
	if err != nil || unfilteredStill.Cut.CutID != unfiltered.Ref.CutID {
		t.Fatalf("unfiltered continuation after the partial recapture %+v %v", unfilteredStill.Cut, err)
	}
}

func installedAssets(t *testing.T, svc *Service) []v1.AssetID {
	t.Helper()
	svc.mu.Lock()
	defer svc.mu.Unlock()
	seen := map[v1.AssetID]bool{}
	var out []v1.AssetID
	add := func(id v1.AssetID) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for id := range svc.kernels {
		add(id)
	}
	for id := range svc.known {
		add(id)
	}
	if len(out) == 0 {
		t.Fatal("installation has no asset")
	}
	return out
}

// TestCutIDPinDoesNotRebuildAMissingUnfilteredView pins the case where the
// only stored views of a cut id are filtered. The id-only read is
// revision_conflict naming that revision. It does not capture, and a later
// unfiltered capture of a different cut is not used in its place. The full
// reference of the filtered view still resolves.
func TestCutIDPinDoesNotRebuildAMissingUnfilteredView(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	filtered, err := svc.CaptureView(ctx, driver.Filter{Assets: []v1.AssetID{installationAsset, "asset:unit.one"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Filter.Assets) == 0 {
		t.Fatal("the capture was unfiltered")
	}
	before := len(svc.views)
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: filtered.Ref.CutID})
	requireIdent(t, err, v1.RevisionConflict)
	if strings.Contains(err.Error(), "expired at") || !strings.Contains(err.Error(), string(filtered.Ref.CutID)) {
		t.Fatal(err)
	}
	if len(svc.views) != before {
		t.Fatalf("lookup stored %d views, had %d", len(svc.views), before)
	}
	held, err := svc.Lookup(ctx, filtered.Ref)
	if err != nil || !reflect.DeepEqual(held.Ref, filtered.Ref) || !reflect.DeepEqual(held.Filter, filtered.Filter) {
		t.Fatalf("filtered full reference = %+v %v", held.Ref, err)
	}

	publishRevision(t, session, device, "2", "32265", clock.Now())
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == filtered.Ref.CutID || len(newer.Filter.Assets) != 0 {
		t.Fatalf("later unfiltered capture = %+v", newer.Ref)
	}
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: filtered.Ref.CutID})
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(filtered.Ref.CutID)) {
		t.Fatal(err)
	}
	still, err := svc.Lookup(ctx, filtered.Ref)
	if err != nil || !reflect.DeepEqual(still.Ref, filtered.Ref) {
		t.Fatalf("filtered view after a later capture = %+v %v", still.Ref, err)
	}
	got, err := svc.Lookup(ctx, graph.CutRef{CutID: newer.Ref.CutID})
	if err != nil || !reflect.DeepEqual(got.Ref, newer.Ref) || len(got.Filter.Assets) != 0 {
		t.Fatalf("id-only lookup of the later cut = %+v %v", got.Ref, err)
	}
}

func TestCutIDPinNamesTheRevisionWhenTheCutIsGone(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	publishRevision(t, session, device, "2", "32265", clock.Now())
	second, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Ref.CutID == first.Ref.CutID {
		t.Fatal("the later publication did not change the cut")
	}
	got, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if err != nil || !reflect.DeepEqual(got.Ref, first.Ref) || len(got.Filter.Assets) != 0 {
		t.Fatalf("retained earlier cut = %+v %v", got.Ref, err)
	}
	if _, err := svc.Lookup(ctx, first.Ref); err != nil {
		t.Fatalf("full reference while retained: %v", err)
	}

	clock.advance(graph.CutRetention)
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(first.Ref.CutID)) || !strings.Contains(err.Error(), "expired at ") {
		t.Fatal(err)
	}
	_, err = svc.Lookup(ctx, first.Ref)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(first.Ref.CutID)) {
		t.Fatal(err)
	}
	missing := digestOf("pin.never")
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: missing})
	requireIdent(t, err, v1.RevisionConflict)
	if strings.Contains(err.Error(), "expired at") || !strings.Contains(err.Error(), string(missing)) {
		t.Fatal(err)
	}
	kept, err := svc.Lookup(ctx, graph.CutRef{CutID: second.Ref.CutID})
	if err != nil || !reflect.DeepEqual(kept.Ref, second.Ref) {
		t.Fatalf("the newest cut = %+v %v", kept.Ref, err)
	}
}

// TestCutIDPinKeepsTheUnfilteredViewWhenAFilterCoversIt pins a filtered
// capture whose member set and omissions are the unfiltered capture's. The
// two share one full reference. The pin of that cut id still returns the
// unfiltered view.
func TestCutIDPinKeepsTheUnfilteredViewWhenAFilterCoversIt(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref.Completeness != graph.CutPartial || len(first.Omissions) == 0 || len(first.Filter.Assets) != 0 {
		t.Fatalf("unfiltered capture = %+v %+v", first.Ref, first.Omissions)
	}
	clock.advance(time.Second)
	covered, err := svc.CaptureView(ctx, driver.Filter{Assets: assetsIn(first)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(covered.Ref, first.Ref) || len(covered.Filter.Assets) == 0 || reflect.DeepEqual(covered.Evaluation, first.Evaluation) {
		t.Fatalf("covering filter = %+v %+v, unfiltered %+v", covered.Ref, covered.Filter, first.Ref)
	}
	newest, err := svc.Lookup(ctx, graph.CutRef{})
	if err != nil || !reflect.DeepEqual(newest.Filter, covered.Filter) {
		t.Fatalf("empty-ref filter %+v, scoped capture %+v, %v", newest.Filter, covered.Filter, err)
	}
	got, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if err != nil || len(got.Filter.Assets) != 0 || !reflect.DeepEqual(got.Ref, first.Ref) {
		t.Fatalf("pin = %+v %v, want the unfiltered view %+v", got.Ref, err, first.Ref)
	}
	if !reflect.DeepEqual(got.Evaluation, first.Evaluation) || reflect.DeepEqual(got.Evaluation, covered.Evaluation) {
		t.Fatalf("pin evaluation %s, unfiltered %s, scoped %s", got.Evaluation.EvaluateMonotonic.Nanoseconds, first.Evaluation.EvaluateMonotonic.Nanoseconds, covered.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
}

// TestRecaptureDoesNotRegisterAPageTokenAtTheCutCap pins a second capture of
// one multi-resource cut, then eight later revisions inside the retention
// window and without a caller page. The oldest cut is the one that leaves.
// The next one stays. A page token taken by the retention check would keep
// the oldest cut and evict the newer one.
func TestRecaptureDoesNotRegisterAPageTokenAtTheCutCap(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	if n := currentResources(first); n < 2 {
		t.Fatalf("resources = %d", n)
	}
	again, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != first.Ref.CutID {
		t.Fatalf("recapture %s, first %s", again.Ref.CutID, first.Ref.CutID)
	}
	var second View
	for i := 2; i <= 9; i++ {
		clock.advance(time.Millisecond)
		view := publishAndCapture(t, svc, session, device, strconv.Itoa(i), strconv.Itoa(32000+i), clock.Now())
		if view.Ref.CutID == first.Ref.CutID {
			t.Fatalf("revision %d did not change the cut", i)
		}
		if i == 2 {
			second = view
		}
	}
	if _, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID}); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("oldest cut = %v", err)
	}
	if _, err := svc.store.ListResources(graph.ListRequest{CutID: &first.Ref.CutID, PageSize: graph.MaxPageSize}); err == nil {
		t.Fatal("store still retains the oldest cut")
	}
	got, err := svc.Lookup(ctx, graph.CutRef{CutID: second.Ref.CutID})
	if err != nil || got.Ref.CutID != second.Ref.CutID {
		t.Fatalf("second cut = %+v %v", got.Ref, err)
	}
	if _, err := svc.store.ListResources(graph.ListRequest{CutID: &second.Ref.CutID, PageSize: graph.MaxPageSize}); err != nil {
		t.Fatalf("store dropped the second cut: %v", err)
	}
}

// TestPinAndStoreAgreeBetweenDemotionSamples places a read between the
// runtime demotion deadline and the store demotion deadline. The two answers
// agree. A demotion time taken before the store indexes the replacement makes
// the runtime answer revision_conflict while the store still holds the cut.
func TestPinAndStoreAgreeBetweenDemotionSamples(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	clock.mu.Lock()
	step := &stepClock{now: clock.now, mono: clock.mono, step: time.Nanosecond, stepOn: true}
	clock.mu.Unlock()
	svc.clock = step
	svc.store = graph.NewCutStore(func() time.Time { return step.Now() })
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	publishRevision(t, session, device, "2", "32265", clock.Now())
	second, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Ref.CutID == first.Ref.CutID {
		t.Fatal("the later publication did not change the cut")
	}
	step.freeze()
	sampled := step.Now()
	step.set(sampled.Add(graph.CutRetention - time.Nanosecond))
	_, storeErr := svc.store.ListResources(graph.ListRequest{CutID: &first.Ref.CutID, PageSize: graph.MaxPageSize})
	_, runtimeErr := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if (storeErr == nil) != (runtimeErr == nil) {
		t.Fatalf("store %v, runtime %v", storeErr, runtimeErr)
	}
}

// stepClock advances on every wall read while it is armed, so two samples
// taken inside one capture are not the same instant.
type stepClock struct {
	mu     sync.Mutex
	now    time.Time
	mono   uint64
	step   time.Duration
	stepOn bool
}

func (c *stepClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stepOn {
		c.now = c.now.Add(c.step)
		c.mono += uint64(c.step)
	}
	return c.now
}

func (c *stepClock) freeze() {
	c.mu.Lock()
	c.stepOn = false
	c.mu.Unlock()
}

func (c *stepClock) set(at time.Time) {
	c.mu.Lock()
	c.now = at
	c.mu.Unlock()
}

func (c *stepClock) Sample() (uint64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono, nil
}

func (c *stepClock) Anchor(sample uint64) ([]byte, error) {
	return []byte(strconv.FormatUint(sample, 10)), nil
}

func (c *stepClock) Elapsed(anchor []byte, sample uint64) (uint64, error) {
	base, err := strconv.ParseUint(string(anchor), 10, 64)
	if err != nil {
		return 0, err
	}
	if sample < base {
		return 0, errors.New("backward sample")
	}
	return sample - base, nil
}

// TestCutIDPinKeepsTheLensContinuationAfterTheClockAdvances pins a lens page
// of one resource. After the clock advances and an unpinned capture records
// the same cut, the original cut id and continuation still read that page's
// evaluation.
func TestCutIDPinKeepsTheLensContinuationAfterTheClockAdvances(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	view, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	first, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: view.Ref.CutID}, request)
	if err != nil || first.NextPage == nil || first.Cut.CutID != view.Ref.CutID {
		t.Fatalf("first page %+v %v", first.Cut, err)
	}
	clock.advance(time.Second)
	again, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != view.Ref.CutID || reflect.DeepEqual(again.Evaluation, view.Evaluation) {
		t.Fatalf("later unfiltered capture %+v evaluation %+v", again.Ref, again.Evaluation)
	}
	request.PageToken = *first.NextPage
	second, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: view.Ref.CutID}, request)
	if err != nil || second.Cut.CutID != view.Ref.CutID {
		t.Fatalf("continuation = %+v %v", second.Cut, err)
	}
}

// TestCutIDPinContinuationUsesTheEvaluationThatIssuedTheToken pins a fresh
// lens page taken after the clock advances and no publication. The token is
// bound to that page's evaluation, and the pinned continuation of the token
// is served from that same evaluation. The earlier page's token still matches
// the evaluation the first capture stored.
func TestCutIDPinContinuationUsesTheEvaluationThatIssuedTheToken(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	view, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	first, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: view.Ref.CutID}, request)
	if err != nil || first.NextPage == nil || first.Cut.CutID != view.Ref.CutID {
		t.Fatalf("first page %+v %v", first.Cut, err)
	}
	clock.advance(time.Second)
	again, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != view.Ref.CutID || reflect.DeepEqual(again.Evaluation, view.Evaluation) {
		t.Fatalf("later capture %+v evaluation %+v", again.Ref, again.Evaluation)
	}
	fresh := lensPage(t, again, request)
	if fresh.NextPage == nil || fresh.Cut.CutID != again.Ref.CutID {
		t.Fatalf("fresh page %+v", fresh.Cut)
	}
	request.PageToken = *fresh.NextPage
	continued, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: again.Ref.CutID}, request)
	if err != nil || continued.Cut.CutID != again.Ref.CutID {
		t.Fatalf("continuation of the fresh token = %+v %v", continued.Cut, err)
	}
	request.PageToken = *first.NextPage
	held, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: view.Ref.CutID}, request)
	if err != nil || held.Cut.CutID != view.Ref.CutID {
		t.Fatalf("continuation of the first token = %+v %v", held.Cut, err)
	}
}

func lensPage(t *testing.T, view View, request graph.LensRequest) graph.LensResult {
	t.Helper()
	op := graph.NewCutStore(func() time.Time { return evaluationWall(view.Evaluation) })
	if err := op.Retain(view.Cut, view.graphMembers, view.Catalog); err != nil {
		t.Fatal(err)
	}
	id := view.Ref.CutID
	request.CutID = &id
	request.Members = view.graphMembers
	request.NotIncluded = append([]graph.NotIncludedAsset(nil), view.Omissions...)
	page, err := graph.RetrieveLens(op, view.Catalog, request, view.Evaluation)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

// TestFilteredRecaptureAfterCutRetentionIsFoundByItsReference pins a filtered
// capture of cut A after A expired because a newer cut added an asset. The
// filter excludes that asset. Lookup by the reference the capture returned
// finds it.
func TestFilteredRecaptureAfterCutRetentionIsFoundByItsReference(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == first.Ref.CutID || !snapHas(newer.Members, "asset:extra") {
		t.Fatalf("newer cut %s members %s", newer.Ref.CutID, assetList(newer.Members))
	}
	clock.advance(graph.CutRetention)
	assets := make([]v1.AssetID, 0, len(first.Ref.Members))
	for _, member := range first.Ref.Members {
		assets = append(assets, member.AssetID)
	}
	recaptured, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if recaptured.Ref.CutID != first.Ref.CutID || len(recaptured.Filter.Assets) == 0 {
		t.Fatalf("filtered recapture %+v, want %s", recaptured.Ref, first.Ref.CutID)
	}
	held, err := svc.Lookup(ctx, recaptured.Ref)
	if err != nil || !reflect.DeepEqual(held.Ref, recaptured.Ref) {
		t.Fatalf("lookup of the recaptured reference = %+v %v", held.Ref, err)
	}
}

// TestFilteredRecaptureOnTheExpiryBoundaryDoesNotRestoreTheUnfilteredPin is
// the same recapture when the retention probe still sees the unfiltered view
// and Retain runs at its expiry. The full reference resolves. The digest-only
// pin does not: that view had expired, and the recapture must not put it back.
// The store can demote the cut on an earlier sample than the runtime index.
// Retain in that gap must not put the expired body back either.
func TestFilteredRecaptureOnTheExpiryBoundaryDoesNotRestoreTheUnfilteredPin(t *testing.T) {
	t.Run("shared deadline", func(t *testing.T) {
		filteredRecaptureAtExpiry(t, false, false, false)
	})
	t.Run("between store expiry and runtime deadline", func(t *testing.T) {
		filteredRecaptureAtExpiry(t, true, false, false)
	})
	t.Run("two unfiltered references", func(t *testing.T) {
		filteredRecaptureAtExpiry(t, true, true, false)
	})
	t.Run("store read before retain", func(t *testing.T) {
		filteredRecaptureAtExpiry(t, false, false, true)
	})
}

func filteredRecaptureAtExpiry(t *testing.T, stepDemotion bool, twoUnfiltered bool, readBeforeRetain bool) {
	t.Helper()
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	var earlier graph.CutRef
	if twoUnfiltered {
		// Two unfiltered references of this digest, with different omission
		// vectors, before the cut is demoted. The filtered recapture below
		// matches neither of them.
		openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
		openPlain(t, svc, "unit.quiet", "asset:quiet", "source:quiet", "epoch:quiet", "1")
		partial, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if partial.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(partial.Ref, first.Ref) || len(partial.Omissions) < 2 || len(partial.Filter.Assets) != 0 {
			t.Fatalf("second unfiltered reference %+v omissions %+v, first %+v", partial.Ref, partial.Omissions, first.Ref)
		}
		earlier = first.Ref
	}
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	var storeExpiry, runtimeDeadline time.Time
	if stepDemotion {
		// The capture that demotes the first cut reads the clock for the
		// evaluation, the retention index, the probe, Retain, then the
		// runtime index. Retain is the fourth read and is the store's
		// demotion sample. The runtime index is the fifth, one nanosecond
		// later.
		clock.stepBy(time.Nanosecond)
		clock.startTrace()
	}
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == first.Ref.CutID {
		t.Fatal("the later publication did not change the cut")
	}
	if stepDemotion {
		clock.stepBy(0)
		demotion := clock.samples()
		if len(demotion) < 5 || !demotion[4].After(demotion[3]) || svc.demoted[first.Ref.CutID] != demotion[4] {
			t.Fatalf("demotion samples %v, runtime %s", demotion, svc.demoted[first.Ref.CutID].Format(time.RFC3339Nano))
		}
		storeExpiry = demotion[3].Add(graph.CutRetention)
		runtimeDeadline = demotion[4].Add(graph.CutRetention)
		if !storeExpiry.Before(runtimeDeadline) {
			t.Fatalf("store expiry %s, runtime deadline %s", storeExpiry.Format(time.RFC3339Nano), runtimeDeadline.Format(time.RFC3339Nano))
		}
	} else {
		storeExpiry = clock.Now().Add(graph.CutRetention)
		runtimeDeadline = storeExpiry
	}
	// CaptureView reads the clock for the evaluation, the retention index,
	// the retention probe, then Retain. The probe is the third read and
	// Retain the fourth, one nanosecond later, so the probe is still inside
	// the store retention and Retain is at the store expiry, before the
	// runtime deadline when the two differ. A store read between arming and
	// Retain is one sample earlier still, just before that expiry.
	lead := 4 * time.Nanosecond
	if readBeforeRetain {
		lead = 5 * time.Nanosecond
	}
	clock.set(storeExpiry.Add(-lead))
	clock.stepBy(time.Nanosecond)
	clock.startTrace()
	if readBeforeRetain {
		kind := v1.DefinitionID("resource.retention_probe")
		svc.beforeRetain = func() {
			if _, err := svc.store.ListResources(graph.ListRequest{CutID: &first.Ref.CutID, PageSize: 1, Kind: &kind}); err != nil {
				t.Errorf("store read before retain: %v", err)
			}
		}
		defer func() { svc.beforeRetain = nil }()
	}
	assets := make([]v1.AssetID, 0, len(first.Ref.Members)+1)
	for _, member := range first.Ref.Members {
		assets = append(assets, member.AssetID)
	}
	if twoUnfiltered {
		// One of the two unpublished assets stays in the filter, so this
		// reference is a third omission vector of the same digest.
		assets = append(assets, "asset:held")
	}
	recaptured, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	clock.stepBy(0)
	samples := clock.samples()
	var before, atOrAfter bool
	for _, sample := range samples {
		if sample.Before(storeExpiry) {
			before = true
			continue
		}
		atOrAfter = true
	}
	if !before || !atOrAfter {
		t.Fatalf("clock samples did not cross %s: %v", storeExpiry.Format(time.RFC3339Nano), samples)
	}
	retainAt := 3
	if readBeforeRetain {
		retainAt = 4
	}
	if len(samples) <= retainAt || !samples[2].Before(storeExpiry) || samples[retainAt].Before(storeExpiry) {
		t.Fatalf("probe and retain samples = %v, store expiry %s", samples, storeExpiry.Format(time.RFC3339Nano))
	}
	if readBeforeRetain && !samples[3].Before(storeExpiry) {
		t.Fatalf("store read before retain = %v, store expiry %s", samples, storeExpiry.Format(time.RFC3339Nano))
	}
	if stepDemotion && !samples[3].Before(runtimeDeadline) {
		t.Fatalf("retain %s is not before the runtime deadline %s", samples[3].Format(time.RFC3339Nano), runtimeDeadline.Format(time.RFC3339Nano))
	}
	if recaptured.Ref.CutID != first.Ref.CutID || len(recaptured.Filter.Assets) == 0 {
		t.Fatalf("filtered recapture %+v, want %s", recaptured.Ref, first.Ref.CutID)
	}
	held, err := svc.Lookup(ctx, recaptured.Ref)
	if err != nil || !reflect.DeepEqual(held.Ref, recaptured.Ref) {
		t.Fatalf("full reference = %+v %v", held.Ref, err)
	}
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: recaptured.Ref.CutID})
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(recaptured.Ref.CutID)) {
		t.Fatal(err)
	}
	if !twoUnfiltered {
		return
	}
	if reflect.DeepEqual(recaptured.Ref, earlier) || recaptured.Ref.CutID != earlier.CutID {
		t.Fatalf("filtered recapture %+v, earlier %+v", recaptured.Ref, earlier)
	}
	_, err = svc.Lookup(ctx, earlier)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(earlier.CutID)) {
		t.Fatal(err)
	}
}

// TestSameReferenceRecaptureRefreshesLookupCursors pins a capture, a
// publication to an asset outside the filter, and a recapture of that filter.
// The reference does not change. Lookup by that reference and lookup with an
// empty reference both return the recapture's cursor. Starting from an
// unfiltered capture, the full-reference cursor is the recapture's as well:
// a resume from it does not replay the publication from before that capture,
// and the digest pin keeps the unfiltered cursor.
func TestSameReferenceRecaptureRefreshesLookupCursors(t *testing.T) {
	t.Run("filtered", func(t *testing.T) {
		sameReferenceRecaptureCursors(t, false)
	})
	t.Run("unfiltered", func(t *testing.T) {
		sameReferenceRecaptureCursors(t, true)
	})
}

func sameReferenceRecaptureCursors(t *testing.T, unfilteredFirst bool) {
	t.Helper()
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	filter := driver.Filter{Assets: []v1.AssetID{"asset:unit.one"}}
	var first View
	var err error
	if unfilteredFirst {
		first, err = svc.CaptureView(ctx, driver.Filter{})
		filter = driver.Filter{Assets: assetsIn(first)}
	} else {
		first, err = svc.CaptureView(ctx, filter)
	}
	if err != nil {
		t.Fatal(err)
	}
	if unfilteredFirst {
		if len(first.Filter.Assets) != 0 || first.Cursor == (driver.Cursor{}) {
			t.Fatalf("unfiltered capture %+v cursor %+v", first.Ref, first.Cursor)
		}
	} else if len(first.Filter.Assets) == 0 || first.Cursor == (driver.Cursor{}) {
		t.Fatalf("filtered capture %+v cursor %+v", first.Ref, first.Cursor)
	}
	outside := openPlain(t, svc, "unit.outside", "asset:outside", "source:outside", "epoch:outside", "1")
	commit(t, outside, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(outside.spec, "registry:outside")}
	}, nil)
	again, err := svc.CaptureView(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Ref, first.Ref) || again.Cursor == first.Cursor {
		t.Fatalf("recapture %+v cursor %+v, first %+v cursor %+v", again.Ref, again.Cursor, first.Ref, first.Cursor)
	}
	byRef, err := svc.Lookup(ctx, again.Ref)
	if err != nil {
		t.Fatal(err)
	}
	byEmpty, err := svc.Lookup(ctx, graph.CutRef{})
	if err != nil {
		t.Fatal(err)
	}
	if byRef.Cursor != again.Cursor || byEmpty.Cursor != again.Cursor || !reflect.DeepEqual(byRef.Evaluation, again.Evaluation) {
		t.Fatalf("full cursor %+v, empty cursor %+v, recapture %+v", byRef.Cursor, byEmpty.Cursor, again.Cursor)
	}
	if !unfilteredFirst {
		return
	}
	byID, err := svc.Lookup(ctx, graph.CutRef{CutID: again.Ref.CutID})
	if err != nil || byID.Cursor != first.Cursor || !reflect.DeepEqual(byID.Evaluation, first.Evaluation) || len(byID.Filter.Assets) != 0 {
		t.Fatalf("digest pin cursor %+v filter %d, unfiltered cursor %+v, %v", byID.Cursor, len(byID.Filter.Assets), first.Cursor, err)
	}
	later := openPlain(t, svc, "unit.later", "asset:later", "source:later", "epoch:later", "1")
	commit(t, later, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(later.spec, "registry:later")}
	}, nil)
	replay, err := svc.Resume(ctx, byRef.Cursor, driver.Filter{})
	if err != nil || replay.Resync {
		t.Fatalf("resume from the looked-up cursor: %+v %v", replay, err)
	}
	if resumedOutsideOnly(replay) || !resumedAsset(replay, "asset:later") {
		t.Fatalf("resume from %+v replayed changes from before the recapture: %+v", byRef.Cursor, replay.Commits)
	}
	fromFirst, err := svc.Resume(ctx, first.Cursor, driver.Filter{})
	if err != nil || fromFirst.Resync || !resumedOutsideOnly(fromFirst) {
		t.Fatalf("resume from the unfiltered cursor: %+v %v", fromFirst, err)
	}
}

func resumedAsset(changes driver.Changes, asset v1.AssetID) bool {
	for _, commit := range changes.Commits {
		if snapHas(commit.Snapshots, asset) {
			return true
		}
	}
	return false
}

// resumedOutsideOnly reports a commit that carries the publication from before
// the recapture and not the publication from after it.
func resumedOutsideOnly(changes driver.Changes) bool {
	for _, commit := range changes.Commits {
		if snapHas(commit.Snapshots, "asset:outside") && !snapHas(commit.Snapshots, "asset:later") {
			return true
		}
	}
	return false
}

// TestHostLensContinuationKeepsTheFirstPageCut pins a host lens page of a
// complete cut, then an asset registered with no snapshot. The next capture
// keeps the digest and is partial. Resuming the original token returns the
// first page's cut reference, including its completeness.
func TestUnpinnedTreeLensContinuationAfterClockAdvance(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	first, err := api.RetrieveLens(ctx, request)
	if err != nil || first.NextPage == nil || len(first.Resources) != 1 {
		t.Fatalf("first page cut %+v, resources %d, error %v", first.Cut, len(first.Resources), err)
	}

	clock.advance(time.Second)
	continuation := request
	continuation.PageToken = *first.NextPage

	t.Run("unpinned tree", func(t *testing.T) {
		second, err := api.RetrieveLens(ctx, continuation)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(second.Cut, first.Cut) || len(second.Resources) != 1 ||
			reflect.DeepEqual(second.Resources, first.Resources) {
			t.Fatalf("first page %+v, second page %+v", first, second)
		}
	})
	t.Run("new scoped capture", func(t *testing.T) {
		scoped := api.SemanticInput(driver.Filter{})
		captured, err := scoped.Capture(ctx, driver.Filter{})
		if err != nil || !reflect.DeepEqual(captured.Ref, first.Cut) {
			t.Fatalf("scoped cut %+v, first page cut %+v, error %v", captured.Ref, first.Cut, err)
		}
		_, err = scoped.RetrieveLens(ctx, captured.Ref, continuation)
		requireIdent(t, err, v1.RevisionConflict)

		fresh, err := scoped.RetrieveLens(ctx, captured.Ref, request)
		if err != nil || fresh.NextPage == nil || *fresh.NextPage == continuation.PageToken {
			t.Fatalf("fresh scoped cut %+v, token %v, error %v", fresh.Cut, fresh.NextPage, err)
		}
		scopedContinuation := request
		scopedContinuation.PageToken = *fresh.NextPage
		if _, err := scoped.RetrieveLens(ctx, captured.Ref, scopedContinuation); err != nil {
			t.Fatalf("continuing the scoped token: %v", err)
		}
	})
}

func TestHostLensContinuationKeepsTheFirstPageCut(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	first, err := api.RetrieveLens(ctx, request)
	if err != nil || first.NextPage == nil || first.Cut.Completeness != graph.CutComplete {
		t.Fatalf("first page %+v %v", first.Cut, err)
	}
	opened := clock.Now()
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	again, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != first.Cut.CutID || again.Ref.Completeness != graph.CutPartial || reflect.DeepEqual(again.Ref, first.Cut) {
		t.Fatalf("partial recapture %+v, first page %+v", again.Ref, first.Cut)
	}
	pin := first.Cut.CutID
	request.CutID = &pin
	request.PageToken = *first.NextPage
	// The second page is issued after the first token, so its token outlives
	// the first. The omission change sends this continuation through a
	// temporary store. The next token still has to reach the shared store.
	clock.advance(time.Second)
	continued, err := api.RetrieveLens(ctx, request)
	if err != nil || continued.NextPage == nil || !reflect.DeepEqual(continued.Cut, first.Cut) {
		t.Fatalf("continuation %+v, first page %+v, %v", continued.Cut, first.Cut, err)
	}
	secondToken := *continued.NextPage
	clock.set(opened.Add(graph.CutRetention))
	if !clock.Now().Before(opened.Add(time.Second).Add(graph.CutRetention)) {
		t.Fatal("the second token is no longer live")
	}
	var fillers []v1.Digest
	previous := first.Cut.CutID
	for i := 0; i < graph.MaxRetainedCuts; i++ {
		// Distinct demotion times, so the oldest unpaged cut is this one
		// when its continuation token is not on the shared store.
		if i > 0 {
			clock.advance(time.Nanosecond)
		}
		name := strconv.Itoa(i)
		extra := openPlain(t, svc, "unit.cap"+name, "asset:cap"+name, "source:cap"+name, "epoch:cap"+name, "1")
		commit(t, extra, func(b *v1.PublicationBatch) {
			b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:cap"+name)}
		}, nil)
		filled, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if filled.Ref.CutID == previous {
			t.Fatalf("filler %d did not change the cut", i)
		}
		previous = filled.Ref.CutID
		fillers = append(fillers, filled.Ref.CutID)
	}
	request.PageToken = secondToken
	third, err := api.RetrieveLens(ctx, request)
	if err != nil || !reflect.DeepEqual(third.Cut, first.Cut) {
		t.Fatalf("third page %+v, first page %+v, %v", third.Cut, first.Cut, err)
	}
	dropped := 0
	for _, id := range fillers {
		probed := id
		if _, err := svc.store.ListResources(graph.ListRequest{CutID: &probed, PageSize: 1}); err != nil {
			dropped++
		}
	}
	if dropped == 0 {
		t.Fatal("the retention cap did not drop an unpaged cut")
	}
}

// TestCutIDPinIndexDropsCutsThatAreNoLongerRetained pins that a pinned lookup
// is answered from the cut-id index and that index does not keep cuts whose
// retention has passed. Repeating a capture of an unchanged graph does not
// add another index entry.
func TestCutIDPinIndexDropsCutsThatAreNoLongerRetained(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	var newest View
	for i := 1; i <= 6; i++ {
		newest = publishAndCapture(t, svc, session, device, strconv.Itoa(i), strconv.Itoa(32000+i), clock.Now())
		clock.advance(time.Nanosecond)
	}
	if len(svc.unfilteredByID) < 2 {
		t.Fatalf("pin index = %d", len(svc.unfilteredByID))
	}
	before := len(svc.unfilteredByID)
	for i := 0; i < 20; i++ {
		clock.advance(time.Millisecond)
		again, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if again.Ref.CutID != newest.Ref.CutID {
			t.Fatalf("unchanged capture %s, newest %s", again.Ref.CutID, newest.Ref.CutID)
		}
	}
	if len(svc.unfilteredByID) != before {
		t.Fatalf("unchanged captures grew the pin index from %d to %d", before, len(svc.unfilteredByID))
	}
	clock.advance(graph.CutRetention)
	got, err := svc.Lookup(ctx, graph.CutRef{CutID: newest.Ref.CutID})
	if err != nil || got.Ref.CutID != newest.Ref.CutID || len(got.Filter.Assets) != 0 {
		t.Fatalf("newest pin %+v %v", got.Ref, err)
	}
	if len(svc.unfilteredByID) != 1 || len(svc.views) != 1 {
		t.Fatalf("pin index holds %d cuts and %d views after retention", len(svc.unfilteredByID), len(svc.views))
	}
	if _, ok := svc.unfilteredByID[newest.Ref.CutID]; !ok {
		t.Fatal("the retained cut is not indexed by its id")
	}
}

// TestScopedInputDigestOnlyReadsTheSessionCapture pins a session scoped to
// one asset against a host-wide cut that also holds a second asset. A
// digest-only lens or sum reads the session's capture, and a digest-only read
// of the host-wide cut does not.
func TestScopedInputDigestOnlyReadsTheSessionCapture(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, _, _ := factService(t, clock)
	scoped, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.scoped", Asset: "asset:scoped",
		Source: "source:scoped", Epoch: "epoch:scoped", Generation: "1", Graph: true,
		Scope: driver.Filter{Assets: []v1.AssetID{"asset:scoped"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resource, err := svc.operatorResource("resource:scoped", "resource.equipment", "slot.scoped")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, scoped, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(scoped.spec, "registry:scoped")}
		b.ResourceUpserts = []v1.Resource{resource}
	}, nil)
	wide, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !snapHas(wide.Members, installationAsset) || !snapHas(wide.Members, "asset:scoped") {
		t.Fatalf("host-wide members = %s", assetList(wide.Members))
	}
	captured, err := scoped.Input().Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == wide.Ref.CutID || !snapHas(captured.Snapshots, "asset:scoped") || snapHas(captured.Snapshots, installationAsset) {
		t.Fatalf("session capture %+v wide %s", captured.Ref, wide.Ref.CutID)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 10,
	}
	got, err := scoped.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	if err != nil {
		t.Fatal(err)
	}
	want, err := scoped.Input().RetrieveLens(ctx, captured.Ref, request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("digest-only lens cut %+v, session capture %+v", got.Cut, want.Cut)
	}
	for _, resource := range got.Resources {
		if resource.AssetID != "asset:scoped" {
			t.Fatalf("session lens holds %s", resource.AssetID)
		}
	}
	wideLens, err := svc.RetrieveLens(ctx, wide.Ref, request)
	if err != nil || !lensHolds(wideLens, installationAsset) {
		t.Fatalf("host-wide lens %+v %v", wideLens.Cut, err)
	}
	if _, err := scoped.Input().RetrieveLens(ctx, graph.CutRef{CutID: wide.Ref.CutID}, request); v1.ErrorIdentifier(err) != v1.DanglingReference {
		t.Fatalf("host-wide cut id through the session = %v", err)
	}

	foreign, ok := currentResource(wide.Members, installationAsset)
	if !ok {
		t.Fatal("the host-wide cut has no second asset resource")
	}
	local, ok := currentResource(captured.Snapshots, "asset:scoped")
	if !ok {
		t.Fatal("the session capture has no resource")
	}
	fact := v1.DefinitionRef{Pack: labPack, ID: "thermal.measurement.dhw_temperature", Version: "1.0.0"}
	input := scoped.Input()
	if _, err := input.SumMembers(ctx, graph.CutRef{CutID: wide.Ref.CutID}, request, fact, foreign); v1.ErrorIdentifier(err) != v1.DanglingReference {
		t.Fatalf("sum of the host-wide cut = %v", err)
	}
	sum, err := input.SumMembers(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request, fact, local)
	if err != nil {
		t.Fatal(err)
	}
	full, err := input.SumMembers(ctx, captured.Ref, request, fact, local)
	if err != nil || !reflect.DeepEqual(sum, full) {
		t.Fatalf("digest-only sum %+v, session sum %+v, %v", sum, full, err)
	}
}

// TestScopedInputDigestOnlyDoesNotSubstituteTheUnfilteredView pins the case
// where the session's capture and the installation-wide capture share a
// digest and differ in omissions. A digest-only read returns the session's
// capture.
func TestScopedInputDigestOnlyDoesNotSubstituteTheUnfilteredView(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	wide, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	scoped, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.scoped", Asset: "asset:unit.one",
		Source: "source:scoped", Epoch: "epoch:scoped", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
		Scope:      driver.Filter{Assets: []v1.AssetID{installationAsset, "asset:unit.one"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	captured, err := scoped.Input().Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID != wide.Ref.CutID || len(captured.Ref.NotIncluded) != 0 || len(wide.Ref.NotIncluded) == 0 || reflect.DeepEqual(captured.Ref, wide.Ref) {
		t.Fatalf("session %+v wide %+v", captured.Ref, wide.Ref)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 2, PageSize: 10,
	}
	got, err := scoped.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	if err != nil {
		t.Fatal(err)
	}
	want, err := scoped.Input().RetrieveLens(ctx, captured.Ref, request)
	if err != nil || !reflect.DeepEqual(got, want) || len(got.Cut.NotIncluded) != 0 {
		t.Fatalf("digest-only %+v session %+v %v", got.Cut, want.Cut, err)
	}
	wideLens, err := svc.RetrieveLens(ctx, wide.Ref, request)
	if err != nil || len(wideLens.Cut.NotIncluded) == 0 || reflect.DeepEqual(got.Cut, wideLens.Cut) {
		t.Fatalf("installation-wide lens %+v %v", wideLens.Cut, err)
	}
}

// TestFilteredRecaptureKeepsBothIndexesOnTheRecapturedCut pins an unfiltered
// capture A, a later unfiltered capture B, then a filtered recapture of A.
// At A's original expiry the store and the runtime still agree: A is served
// and B is gone. A store that skipped the retention refresh would drop A and
// keep B.
func TestFilteredRecaptureKeepsBothIndexesOnTheRecapturedCut(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	second, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Ref.CutID == first.Ref.CutID || len(second.Filter.Assets) != 0 {
		t.Fatalf("later unfiltered capture %+v", second.Ref)
	}
	assets := make([]v1.AssetID, 0, len(first.Ref.Members))
	for _, member := range first.Ref.Members {
		assets = append(assets, member.AssetID)
	}
	recaptured, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if recaptured.Ref.CutID != first.Ref.CutID || len(recaptured.Filter.Assets) == 0 {
		t.Fatalf("filtered recapture %+v, want %s", recaptured.Ref, first.Ref.CutID)
	}
	clock.advance(graph.CutRetention)
	got, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if err != nil || got.Ref.CutID != first.Ref.CutID || len(got.Filter.Assets) != 0 {
		t.Fatalf("pin of the recaptured cut = %+v %v", got.Ref, err)
	}
	if _, err := svc.Lookup(ctx, first.Ref); err != nil {
		t.Fatalf("full reference of the recaptured cut: %v", err)
	}
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: second.Ref.CutID})
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(second.Ref.CutID)) {
		t.Fatal(err)
	}
	if _, err := svc.store.ListResources(graph.ListRequest{CutID: &first.Ref.CutID, PageSize: 1}); err != nil {
		t.Fatalf("store dropped the recaptured cut: %v", err)
	}
	if _, err := svc.store.ListResources(graph.ListRequest{CutID: &second.Ref.CutID, PageSize: 1}); err == nil {
		t.Fatal("store still retains the cut the recapture demoted")
	}
}

// TestRecaptureAfterFreshnessDeadlineIsWhatBothLookupsReturn pins a fact that
// goes stale with no publication. An unfiltered recapture and both lookups,
// the full reference and the cut id alone, carry that later evaluation, so a
// formula pin resolves the fact as stale. A covering filter that shares the
// unfiltered reference does the same for the full reference and the formula
// pin. The cut-id pin keeps the unfiltered evaluation.
func TestRecaptureAfterFreshnessDeadlineIsWhatBothLookupsReturn(t *testing.T) {
	t.Run("unfiltered", func(t *testing.T) {
		recaptureFreshness(t, false)
	})
	t.Run("covering filter", func(t *testing.T) {
		recaptureFreshness(t, true)
	})
}

func recaptureFreshness(t *testing.T, covering bool) {
	t.Helper()
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	node := memberNode(t, svc, "unit.one", "slot.one")
	session := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:one", "1")
	fact := keepFresh(observedFact(session.spec, "candidate:one", "binding:one", "1", "32165", clock.Now(), 1000))
	fact.Times.ReceiptMonotonic = monoNS(1000)
	fact.Times.EvaluateMonotonic = monoNS(1000)
	fact.FreshnessPolicy.FreshForNS = "1000"
	fact.FreshnessPolicy.RetainForNS = "5000"
	source := declareFact(node, node, "path.one", 30, fact)
	publishFact(t, session, "binding:one", source, fact)
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if freshnessAt(t, first, "asset:one", "candidate:one") != v1.FreshnessFresh {
		t.Fatalf("first evaluation %s", first.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	clock.advance(2000 * time.Nanosecond)
	filter := driver.Filter{}
	if covering {
		filter = driver.Filter{Assets: assetsIn(first)}
	}
	again, err := svc.CaptureView(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(again.Evaluation, first.Evaluation) {
		t.Fatalf("recapture %+v evaluation %+v", again.Ref.CutID, again.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	if covering && (!reflect.DeepEqual(again.Ref, first.Ref) || len(again.Filter.Assets) == 0) {
		t.Fatalf("covering filter = %+v %+v, unfiltered %+v", again.Ref, again.Filter, first.Ref)
	}
	if freshnessAt(t, again, "asset:one", "candidate:one") != v1.FreshnessStale {
		t.Fatal("the recapture still evaluates the fact as fresh")
	}
	byRef, err := svc.Lookup(ctx, again.Ref)
	if err != nil {
		t.Fatal(err)
	}
	byID, err := svc.Lookup(ctx, graph.CutRef{CutID: again.Ref.CutID})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(byRef.Evaluation, again.Evaluation) || freshnessAt(t, byRef, "asset:one", "candidate:one") != v1.FreshnessStale {
		t.Fatalf("full reference evaluation %s, recapture %s", byRef.Evaluation.EvaluateMonotonic.Nanoseconds, again.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	if covering {
		if !reflect.DeepEqual(byID.Evaluation, first.Evaluation) || freshnessAt(t, byID, "asset:one", "candidate:one") != v1.FreshnessFresh || len(byID.Filter.Assets) != 0 {
			t.Fatalf("cut id pin evaluation %s, unfiltered %s", byID.Evaluation.EvaluateMonotonic.Nanoseconds, first.Evaluation.EvaluateMonotonic.Nanoseconds)
		}
	} else if !reflect.DeepEqual(byID.Evaluation, again.Evaluation) || freshnessAt(t, byID, "asset:one", "candidate:one") != v1.FreshnessStale {
		t.Fatalf("cut id evaluation %s, recapture %s", byID.Evaluation.EvaluateMonotonic.Nanoseconds, again.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	session.Pin(again.Ref)
	resolved, ok := session.resolveInput(driver.InputRef{At: again.Ref, Subject: node, Candidate: "candidate:one", Revision: "1"})
	if !ok || resolved.Evaluation.Freshness != v1.FreshnessStale {
		t.Fatalf("formula pin found %v freshness %+v", ok, resolved.Evaluation.Freshness)
	}
}

// TestPageTokenEvaluationSurvivesARecaptureInsideStoreRetention pins a lens
// page token issued from a later evaluation of an unchanged cut. After that
// evaluation's wall time passes the cut retention, and before the token
// leaves the store retention window, a recapture still serves the token.
func TestPageTokenEvaluationSurvivesARecaptureInsideStoreRetention(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	clock.advance(time.Second)
	again, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(again.Evaluation, first.Evaluation) {
		t.Fatalf("later capture %+v", again.Ref.CutID)
	}
	clock.advance(graph.CutRetention - time.Second)
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	page, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: again.Ref.CutID}, request)
	if err != nil || page.NextPage == nil || page.Cut.CutID != again.Ref.CutID {
		t.Fatalf("page from the later evaluation %+v %v", page.Cut, err)
	}
	token := *page.NextPage
	clock.advance(2 * time.Second)
	if _, err := svc.CaptureView(ctx, driver.Filter{}); err != nil {
		t.Fatal(err)
	}
	request = graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1, PageToken: token,
	}
	continued, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: again.Ref.CutID}, request)
	if err != nil || continued.Cut.CutID != again.Ref.CutID {
		t.Fatalf("continuation = %+v %v", continued.Cut, err)
	}
}

// TestConcurrentCapturesOfAnUnchangedCutDoNotRace pins captures of one
// unchanged graph. Each capture returns its view after the service has
// finished recording it, so two captures do not share the evaluation list.
func TestConcurrentCapturesOfAnUnchangedCutDoNotRace(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	const racers = 4
	const rounds = 10
	var wg sync.WaitGroup
	errCh := make(chan error, racers)
	kept := make(chan View, racers*rounds)
	wg.Add(racers)
	for i := 0; i < racers; i++ {
		go func() {
			defer wg.Done()
			for n := 0; n < rounds; n++ {
				// Distinct evaluation contexts on an unchanged graph, so one
				// capture copies the view it returns while another stores it.
				clock.advance(time.Nanosecond)
				view, err := svc.CaptureView(ctx, driver.Filter{})
				if err != nil {
					errCh <- err
					return
				}
				kept <- view
			}
		}()
	}
	wg.Wait()
	close(errCh)
	close(kept)
	for err := range errCh {
		t.Fatal(err)
	}
	if n := len(kept); n != racers*rounds {
		t.Fatalf("captures = %d", n)
	}
	if n := heldEvaluations(svc); n != 0 {
		t.Fatalf("unpaged captures retained %d evaluations", n)
	}
}

// TestLensPageTokenSurvivesAnOmissionOnTheSameDigest pins a one-item lens
// page, then an asset registered with no snapshot. The next unfiltered
// capture keeps the digest and changes the omission vector. The original
// page token still continues against that digest.
func TestLensPageTokenSurvivesAnOmissionOnTheSameDigest(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	page, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: first.Ref.CutID}, request)
	if err != nil || page.NextPage == nil || page.Cut.CutID != first.Ref.CutID {
		t.Fatalf("page %+v %v", page.Cut, err)
	}
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	again, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if again.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(again.Ref, first.Ref) || reflect.DeepEqual(again.Omissions, first.Omissions) {
		t.Fatalf("later capture %+v omissions %+v, first %+v %+v", again.Ref.CutID, again.Omissions, first.Ref, first.Omissions)
	}
	request.PageToken = *page.NextPage
	continued, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: first.Ref.CutID}, request)
	if err != nil || continued.Cut.CutID != first.Ref.CutID {
		t.Fatalf("continuation = %+v %v", continued.Cut, err)
	}
}

// TestUnpagedCapturesDoNotGrowEvaluationHistory pins repeated captures of an
// unchanged graph. No page token was issued, so the retained evaluation list
// stays empty. A lens page token keeps the evaluation it bound until that
// token's retention passes, and a later capture drops it after that.
func TestUnpagedCapturesDoNotGrowEvaluationHistory(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		clock.advance(time.Millisecond)
		if _, err := svc.CaptureView(ctx, driver.Filter{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := heldEvaluations(svc); n != 0 {
		t.Fatalf("unpaged captures retained %d evaluations", n)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	view, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	page, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: view.Ref.CutID}, request)
	if err != nil || page.NextPage == nil {
		t.Fatalf("page %+v %v", page.Cut, err)
	}
	clock.advance(time.Second)
	if _, err := svc.CaptureView(ctx, driver.Filter{}); err != nil {
		t.Fatal(err)
	}
	if n := heldEvaluations(svc); n != 1 {
		t.Fatalf("token-bound evaluations = %d", n)
	}
	request.PageToken = *page.NextPage
	if _, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: view.Ref.CutID}, request); err != nil {
		t.Fatalf("continuation inside token retention: %v", err)
	}
	clock.advance(graph.CutRetention)
	if _, err := svc.CaptureView(ctx, driver.Filter{}); err != nil {
		t.Fatal(err)
	}
	if n := heldEvaluations(svc); n != 0 {
		t.Fatalf("expired token evaluations = %d", n)
	}
}

// TestSessionLensStaysOnTheCaptureEvaluation pins a session capture, moves
// the clock past freshness, and lets another caller recapture the same
// reference. The session's digest lens stays on the evaluation of its own
// capture. The other caller's lens is the later evaluation.
func TestSessionLensStaysOnTheCaptureEvaluation(t *testing.T) {
	t.Run("unfiltered recapture", func(t *testing.T) {
		sessionLensAfterRecapture(t, false)
	})
	t.Run("covering filter", func(t *testing.T) {
		sessionLensAfterRecapture(t, true)
	})
}

func sessionLensAfterRecapture(t *testing.T, covering bool) {
	t.Helper()
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	node := memberNode(t, svc, "unit.one", "slot.one")
	publisher := openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:one", "1")
	fact := keepFresh(observedFact(publisher.spec, "candidate:one", "binding:one", "1", "32165", clock.Now(), 1000))
	fact.Times.ReceiptMonotonic = monoNS(1000)
	fact.Times.EvaluateMonotonic = monoNS(1000)
	fact.FreshnessPolicy.FreshForNS = "1000"
	fact.FreshnessPolicy.RetainForNS = "5000"
	publishFact(t, publisher, "binding:one", declareFact(node, node, "path.one", 30, fact), fact)
	// Two equipment resources make the lens page token carry the evaluation.
	// One resource fits on the page, and the two evaluations then return the
	// same document.
	equipment, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.equipment", Asset: "asset:equipment",
		Source: "source:equipment", Epoch: "epoch:equipment", Generation: "1", Graph: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	one, err := svc.operatorResource("resource:one", "resource.equipment", "slot.resource.one")
	if err != nil {
		t.Fatal(err)
	}
	two, err := svc.operatorResource("resource:two", "resource.equipment", "slot.resource.two")
	if err != nil {
		t.Fatal(err)
	}
	commit(t, equipment, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(equipment.spec, "registry:equipment")}
		b.ResourceUpserts = []v1.Resource{one, two}
	}, nil)
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.reader", Asset: "asset:reader",
		Source: "source:reader", Epoch: "epoch:reader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	captured, err := reader.Input().Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == "" || len(captured.Ref.NotIncluded) == 0 {
		t.Fatalf("session capture %+v", captured.Ref)
	}
	original, err := svc.Lookup(ctx, captured.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if freshnessAt(t, original, "asset:one", "candidate:one") != v1.FreshnessFresh {
		t.Fatal("the session capture is already stale")
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	before, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	if err != nil || before.Cut.CutID != captured.Ref.CutID || before.NextPage == nil {
		t.Fatalf("session lens %+v %v", before.Cut, err)
	}
	clock.advance(2000 * time.Nanosecond)
	filter := driver.Filter{}
	if covering {
		filter = driver.Filter{Assets: assetsIn(original)}
	}
	again, err := svc.CaptureView(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Ref, captured.Ref) || reflect.DeepEqual(again.Evaluation, original.Evaluation) {
		t.Fatalf("recapture %+v evaluation %s, session %+v evaluation %s", again.Ref, again.Evaluation.EvaluateMonotonic.Nanoseconds, captured.Ref, original.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	if covering && len(again.Filter.Assets) == 0 {
		t.Fatal("the other caller was unfiltered")
	}
	if freshnessAt(t, again, "asset:one", "candidate:one") != v1.FreshnessStale {
		t.Fatal("the other capture is still fresh")
	}
	after, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("session lens %+v, own capture %+v", after.Cut, before.Cut)
	}
	later, err := svc.RetrieveLens(ctx, again.Ref, request)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(later, before) {
		t.Fatal("the later evaluation produced the same lens as the session capture")
	}
	if freshnessAt(t, original, "asset:one", "candidate:one") != v1.FreshnessFresh {
		t.Fatal("saving the session view did not keep its evaluation")
	}
}

// TestSessionDigestStaysConflictedWhenTheReferenceIsRecreated expires a
// session capture, checks that the digest read is revision_conflict, then
// stores that same reference again from outside the session. The digest read
// stays revision_conflict. The new capture is a different slot.
func TestSessionDigestStaysConflictedWhenTheReferenceIsRecreated(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.reader", Asset: "asset:reader",
		Source: "source:reader", Epoch: "epoch:reader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	captured, err := reader.Input().Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	original, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || original.seq == 0 {
		t.Fatalf("session capture %+v seq %d %v", captured.Ref, original.seq, err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 10,
	}
	if _, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request); err != nil {
		t.Fatal(err)
	}
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == captured.Ref.CutID {
		t.Fatal("the later capture did not demote the session cut")
	}
	clock.advance(graph.CutRetention)
	_, err = reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(captured.Ref.CutID)) {
		t.Fatal(err)
	}
	if svc.sessionCut[reader].body != nil {
		t.Fatal("expired session still retains a cut body")
	}

	again, err := svc.CaptureView(ctx, driver.Filter{Assets: assetsIn(original)})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Ref, captured.Ref) || again.seq == original.seq {
		t.Fatalf("recreated %+v seq %d, session %+v seq %d", again.Ref, again.seq, captured.Ref, original.seq)
	}
	if _, err := svc.Lookup(ctx, again.Ref); err != nil {
		t.Fatalf("the recreated reference is retained: %v", err)
	}
	_, err = reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(captured.Ref.CutID)) {
		t.Fatal(err)
	}
}

func TestSessionCutBodyReleasedAtRetentionCap(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	captured, err := session.Input().Capture(ctx, driver.Filter{})
	if err != nil || svc.sessionCut[session].body == nil {
		t.Fatalf("initial session capture: %+v %v", captured.Ref, err)
	}
	for i := 2; i <= graph.MaxRetainedCuts+1; i++ {
		clock.advance(time.Nanosecond)
		publishRevision(t, session, device, strconv.Itoa(i), "32165", clock.Now())
		if _, err := svc.CaptureView(ctx, driver.Filter{}); err != nil {
			t.Fatal(err)
		}
	}
	if svc.retained(captured.Ref.CutID) {
		t.Fatal("the session cut is still in the store")
	}
	if svc.sessionCut[session].body != nil {
		t.Fatal("the evicted session cut still has a frozen body")
	}
	_, err = session.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, graph.LensRequest{})
	requireIdent(t, err, v1.RevisionConflict)
}

// TestCutIDPinKeepsEachDiscriminatorAlone pins idOnly one field at a time.
// CutID alone is the graph pin. Completeness, a member vector, or an omission
// vector, each with nothing else beside the cut id, is a full reference.
// Dropping any one of those three checks would serve the pin for that ref.
func TestCutIDPinKeepsEachDiscriminatorAlone(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	first, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref.CutID == "" || first.Ref.Completeness == "" || len(first.Ref.Members) == 0 || len(first.Ref.NotIncluded) == 0 {
		t.Fatalf("capture %+v", first.Ref)
	}
	idOnlyRef := graph.CutRef{CutID: first.Ref.CutID}
	if !idOnly(idOnlyRef) {
		t.Fatal("cut id alone is not the graph pin")
	}
	got, err := svc.Lookup(ctx, idOnlyRef)
	if err != nil || !reflect.DeepEqual(got.Ref, first.Ref) {
		t.Fatalf("cut id alone = %+v %v", got.Ref, err)
	}
	// Completeness: a ref that carries only this field is not id-only.
	// Removing the completeness check from idOnly serves the pin here.
	completeness := graph.CutRef{CutID: first.Ref.CutID, Completeness: first.Ref.Completeness}
	if first.Ref.Completeness == graph.CutComplete {
		completeness.Completeness = graph.CutPartial
	}
	if idOnly(completeness) {
		t.Fatal("completeness alone was treated as a cut id")
	}
	if _, err := svc.Lookup(ctx, completeness); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("completeness alone = %v", err)
	}
	// Members: one member and no completeness or omission.
	// Removing the member check from idOnly serves the pin here.
	members := graph.CutRef{CutID: first.Ref.CutID, Members: []graph.CutMember{first.Ref.Members[0]}}
	if idOnly(members) {
		t.Fatal("a member vector alone was treated as a cut id")
	}
	if _, err := svc.Lookup(ctx, members); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("member vector alone = %v", err)
	}
	// NotIncluded: one omission and no completeness or member.
	// Removing the omission check from idOnly serves the pin here.
	omission := graph.CutRef{CutID: first.Ref.CutID, NotIncluded: []graph.NotIncludedAsset{first.Ref.NotIncluded[0]}}
	if idOnly(omission) {
		t.Fatal("an omission vector alone was treated as a cut id")
	}
	if _, err := svc.Lookup(ctx, omission); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("omission vector alone = %v", err)
	}
}

// TestFilteredRecaptureBeforeExpiryKeepsThePinWhenAReadSamplesLater is the
// expiry decision with one clock sample. Retain runs before the unfiltered
// pin's deadline. A store read in the gap after Retain samples the clock at
// that deadline. The pin still resolves: the read's sample is not Retain's.
func TestFilteredRecaptureBeforeExpiryKeepsThePinWhenAReadSamplesLater(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	first := publishAndCapture(t, svc, session, device, "1", "32165", clock.Now())
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == first.Ref.CutID {
		t.Fatal("the later publication did not change the cut")
	}
	storeExpiry := clock.Now().Add(graph.CutRetention)
	// evaluation, retention index, probe, then Retain. Retain is the fourth
	// sample and is one nanosecond before the store expiry. The probe is
	// earlier, so the unfiltered body is still retained.
	clock.set(storeExpiry.Add(-5 * time.Nanosecond))
	clock.stepBy(time.Nanosecond)
	clock.startTrace()
	svc.afterRetain = func() {
		clock.stepBy(0)
		clock.set(storeExpiry)
		if _, err := svc.store.ListResources(graph.ListRequest{CutID: &first.Ref.CutID, PageSize: 1}); err != nil {
			t.Errorf("store read in the retain gap: %v", err)
		}
	}
	defer func() { svc.afterRetain = nil }()
	assets := make([]v1.AssetID, 0, len(first.Ref.Members))
	for _, member := range first.Ref.Members {
		assets = append(assets, member.AssetID)
	}
	recaptured, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	samples := clock.samples()
	if len(samples) < 5 || !samples[3].Before(storeExpiry) || samples[4].Before(storeExpiry) {
		t.Fatalf("retain sample and the later read = %v, store expiry %s", samples, storeExpiry.Format(time.RFC3339Nano))
	}
	if recaptured.Ref.CutID != first.Ref.CutID || len(recaptured.Filter.Assets) == 0 {
		t.Fatalf("filtered recapture %+v, want %s", recaptured.Ref, first.Ref.CutID)
	}
	pinned, err := svc.Lookup(ctx, graph.CutRef{CutID: first.Ref.CutID})
	if err != nil || pinned.Ref.CutID != first.Ref.CutID || len(pinned.Filter.Assets) != 0 {
		t.Fatalf("digest pin %+v %v", pinned.Ref, err)
	}
	held, err := svc.Lookup(ctx, recaptured.Ref)
	if err != nil || !reflect.DeepEqual(held.Ref, recaptured.Ref) {
		t.Fatalf("full reference %+v %v", held.Ref, err)
	}
}

// TestCutIDPinRejectsAFilteredTokenAtTheSameClockSample is the filtered
// token issued before the unfiltered capture when both captures share one
// clock sample. Both scopes can continue the tokens they issue, and the
// graph pin still rejects the filtered token.
func TestCutIDPinRejectsAFilteredTokenAtTheSameClockSample(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	assets := installedAssets(t, svc)
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	filtered, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered.Filter.Assets) == 0 || filtered.Ref.CutID == "" {
		t.Fatalf("filtered capture %+v", filtered.Ref)
	}
	filteredPage, err := svc.RetrieveLens(ctx, graph.CutRef{}, request)
	if err != nil || filteredPage.NextPage == nil || filteredPage.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("filtered token page %+v %v", filteredPage.Cut, err)
	}
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unfiltered.Ref, filtered.Ref) || len(unfiltered.Filter.Assets) != 0 || !reflect.DeepEqual(unfiltered.Evaluation, filtered.Evaluation) {
		t.Fatalf("unfiltered %+v evaluation %s, filtered %+v evaluation %s", unfiltered.Ref, unfiltered.Evaluation.EvaluateMonotonic.Nanoseconds, filtered.Ref, filtered.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := filtered.Ref.CutID
	rejected, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *filteredPage.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v for a filtered token at the same clock sample", rejected.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	if _, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	}); err == nil {
		t.Fatal("service digest read continued the filtered token")
	} else {
		requireIdent(t, err, v1.RevisionConflict)
	}
	continued, err := svc.RetrieveLens(ctx, filtered.Ref, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	})
	if err != nil || continued.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("full reference continuation %+v %v", continued.Cut, err)
	}
	// The pin issues a distinct token even for the same request.
	pinPage, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared,
	})
	if err != nil || pinPage.NextPage == nil || *pinPage.NextPage == *filteredPage.NextPage {
		t.Fatalf("pin first page %+v token %v, filtered %v, %v", pinPage.Cut, pinPage.NextPage, filteredPage.NextPage, err)
	}
	if err := pinPage.Validate(); err != nil {
		t.Fatalf("pin lens result: %v", err)
	}
	if err := filteredPage.Validate(); err != nil {
		t.Fatalf("filtered lens result: %v", err)
	}
	pinRequest := request
	pinRequest.CutID = &shared
	pinRequest.PageToken = *pinPage.NextPage
	pinNext, err := api.RetrieveLens(ctx, pinRequest)
	if err != nil || pinNext.Cut.CutID != shared {
		t.Fatalf("pin continuation of its own token %+v %v", pinNext.Cut, err)
	}
	if _, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, pinRequest); err != nil {
		t.Fatalf("service continuation of the tree pin token: %v", err)
	}
	retried, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *filteredPage.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v for a filtered token after the pin read the same page", retried.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	if _, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *filteredPage.NextPage,
	}); err == nil {
		t.Fatal("service digest read continued the filtered token after the pin read the same page")
	} else {
		requireIdent(t, err, v1.RevisionConflict)
	}
	// A different request of the same evaluation mints a different token. The
	// pin continues that token. The filtered token stays rejected.
	otherDepth := request.Depth - 1
	pinOther, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: otherDepth,
		PageSize: request.PageSize, CutID: &shared,
	})
	if err != nil || pinOther.NextPage == nil || *pinOther.NextPage == *filteredPage.NextPage {
		t.Fatalf("pin token %v, filtered %v, %v", pinOther.NextPage, filteredPage.NextPage, err)
	}
	continuedPin, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: otherDepth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *pinOther.NextPage,
	})
	if err != nil || continuedPin.Cut.CutID != shared {
		t.Fatalf("pin continuation %+v %v", continuedPin.Cut, err)
	}
	continuedSvc, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: otherDepth,
		PageSize: request.PageSize, PageToken: *pinOther.NextPage,
	})
	if err != nil || continuedSvc.Cut.CutID != shared {
		t.Fatalf("service pin continuation %+v %v", continuedSvc.Cut, err)
	}

	scoped := api.SemanticInput(driver.Filter{Assets: assets})
	captured, err := scoped.Capture(ctx, driver.Filter{})
	if err != nil || !reflect.DeepEqual(captured.Ref, filtered.Ref) {
		t.Fatalf("scoped capture: %+v %v", captured.Ref, err)
	}
	scopedPage, err := scoped.RetrieveLens(ctx, captured.Ref, request)
	if err != nil || scopedPage.NextPage == nil || *scopedPage.NextPage != *filteredPage.NextPage {
		t.Fatalf("scoped first page: %+v %v", scopedPage.Cut, err)
	}
	scopedNext := request
	scopedNext.PageToken = *scopedPage.NextPage
	if _, err := scoped.RetrieveLens(ctx, captured.Ref, scopedNext); err != nil {
		t.Fatalf("scoped continuation: %v", err)
	}
	scopedNext.CutID = &shared
	_, err = api.RetrieveLens(ctx, scopedNext)
	requireIdent(t, err, v1.RevisionConflict)
}

// TestGraphPinRejectsAFilteredSessionTokenPagedAfterReplacement takes two
// filtered captures of one reference at distinct times, then pages the first
// session after the second capture has replaced its evaluation. An unfiltered
// capture of that reference, then one with different omissions, must not let
// the graph pin continue the session's token.
func TestGraphPinRejectsAFilteredSessionTokenPagedAfterReplacement(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.reader", Asset: "asset:reader",
		Source: "source:reader", Epoch: "epoch:reader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	filter := driver.Filter{Assets: installedAssets(t, svc)}
	first, err := reader.Input().Capture(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref.CutID == "" || len(filter.Assets) == 0 {
		t.Fatalf("session capture %+v", first.Ref)
	}
	saved, err := svc.Lookup(ctx, first.Ref)
	if err != nil || len(saved.Filter.Assets) == 0 {
		t.Fatalf("session view %+v %v", saved.Ref, err)
	}
	clock.advance(time.Second)
	second, err := svc.CaptureView(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(second.Ref, first.Ref) || len(second.Filter.Assets) == 0 || reflect.DeepEqual(second.Evaluation, saved.Evaluation) {
		t.Fatalf("second filtered capture %+v filter %d, session %+v", second.Ref, len(second.Filter.Assets), first.Ref)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	page, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: first.Ref.CutID}, request)
	if err != nil || page.NextPage == nil || page.Cut.CutID != first.Ref.CutID {
		t.Fatalf("session token page %+v %v", page.Cut, err)
	}
	clock.advance(time.Second)
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unfiltered.Ref, first.Ref) || len(unfiltered.Filter.Assets) != 0 {
		t.Fatalf("unfiltered recapture %+v, session %+v", unfiltered.Ref, first.Ref)
	}
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	partial, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if partial.Ref.CutID != first.Ref.CutID || reflect.DeepEqual(partial.Omissions, unfiltered.Omissions) {
		t.Fatalf("partial %+v omissions %+v, unfiltered %+v", partial.Ref, partial.Omissions, unfiltered.Omissions)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := first.Ref.CutID
	rejected, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *page.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v for a filtered session token", rejected.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	owned, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	if err != nil || owned.Cut.CutID != first.Ref.CutID {
		t.Fatalf("session continuation %+v %v", owned.Cut, err)
	}
	t.Run("same clock before the session pages", graphPinRejectsFilteredSessionTokenPagedAtSameClock)
}

// graphPinRejectsFilteredSessionTokenPagedAtSameClock holds the clock fixed.
// An unfiltered caller recaptures the session's reference, and only then does
// the session take its first page. The stored view is the unfiltered
// evaluation, which compares equal. The pin still rejects the session token.
// The session continues it.
func graphPinRejectsFilteredSessionTokenPagedAtSameClock(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.reader", Asset: "asset:reader",
		Source: "source:reader", Epoch: "epoch:reader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	filter := driver.Filter{Assets: installedAssets(t, svc)}
	first, err := reader.Input().Capture(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if first.Ref.CutID == "" || len(filter.Assets) == 0 {
		t.Fatalf("session capture %+v", first.Ref)
	}
	saved, err := svc.Lookup(ctx, first.Ref)
	if err != nil || len(saved.Filter.Assets) == 0 {
		t.Fatalf("session view %+v %v", saved.Ref, err)
	}
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unfiltered.Ref, first.Ref) || len(unfiltered.Filter.Assets) != 0 || !reflect.DeepEqual(unfiltered.Evaluation, saved.Evaluation) {
		t.Fatalf("unfiltered %+v evaluation %s, session %+v evaluation %s", unfiltered.Ref, unfiltered.Evaluation.EvaluateMonotonic.Nanoseconds, first.Ref, saved.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	page, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: first.Ref.CutID}, request)
	if err != nil || page.NextPage == nil || page.Cut.CutID != first.Ref.CutID {
		t.Fatalf("session token page %+v %v", page.Cut, err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := first.Ref.CutID
	rejected, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *page.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v for a filtered session token issued after an unfiltered recapture", rejected.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	if _, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	}); err == nil {
		t.Fatal("service digest read continued the filtered session token")
	} else {
		requireIdent(t, err, v1.RevisionConflict)
	}
	owned, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	if err != nil || owned.Cut.CutID != first.Ref.CutID {
		t.Fatalf("session continuation %+v %v", owned.Cut, err)
	}
}

// TestSessionDigestConflictsWhenRecaptureReachesTheStoreDeadline is the
// expiry-boundary capture when the first capture belongs to a session and the
// recapture is the same reference. Retain runs at the store deadline, so the
// store drops the cut and writes it again. The session's digest read is
// revision_conflict. The reference itself still resolves.
func TestSessionDigestConflictsWhenRecaptureReachesTheStoreDeadline(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	// Two known assets without a snapshot, so each filtered capture omits a
	// different one and both assemble the same cut. extra has a snapshot and
	// is what the later unfiltered capture adds.
	openPlain(t, svc, "unit.omit.a", "asset:omit.a", "source:omit.a", "epoch:omit.a", "1")
	openPlain(t, svc, "unit.omit.b", "asset:omit.b", "source:omit.b", "epoch:omit.b", "1")
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.reader", Asset: "asset:reader",
		Source: "source:reader", Epoch: "epoch:reader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.other", Asset: "asset:other",
		Source: "source:other", Epoch: "epoch:other", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	skip := map[v1.AssetID]bool{
		"asset:omit.a": true, "asset:omit.b": true, "asset:extra": true,
		"asset:reader": true, "asset:other": true,
	}
	var snapshots []v1.AssetID
	for _, id := range installedAssets(t, svc) {
		if !skip[id] {
			snapshots = append(snapshots, id)
		}
	}
	if len(snapshots) == 0 {
		t.Fatal("no snapshot asset in the session filter")
	}
	readerFilter := append(append([]v1.AssetID{}, snapshots...), "asset:omit.a")
	otherFilter := append(append([]v1.AssetID{}, snapshots...), "asset:omit.b")
	captured, err := reader.Input().Capture(ctx, driver.Filter{Assets: readerFilter})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == "" || len(captured.Ref.NotIncluded) != 1 || captured.Ref.NotIncluded[0].AssetID != "asset:omit.a" {
		t.Fatalf("session capture %+v", captured.Ref)
	}
	otherCaptured, err := other.Input().Capture(ctx, driver.Filter{Assets: otherFilter})
	if err != nil {
		t.Fatal(err)
	}
	if otherCaptured.Ref.CutID != captured.Ref.CutID || len(otherCaptured.Ref.NotIncluded) != 1 || otherCaptured.Ref.NotIncluded[0].AssetID != "asset:omit.b" {
		t.Fatalf("other capture %+v, session %+v", otherCaptured.Ref, captured.Ref)
	}
	original, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || original.seq == 0 {
		t.Fatalf("session capture seq %d %v", original.seq, err)
	}
	otherOriginal, err := svc.Lookup(ctx, otherCaptured.Ref)
	if err != nil || otherOriginal.seq == 0 {
		t.Fatalf("other capture seq %d %v", otherOriginal.seq, err)
	}
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == captured.Ref.CutID {
		t.Fatal("the unfiltered capture did not demote the session cut")
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 10,
	}
	if _, err := reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Input().RetrieveLens(ctx, graph.CutRef{CutID: otherCaptured.Ref.CutID}, request); err != nil {
		t.Fatal(err)
	}
	storeExpiry := clock.Now().Add(graph.CutRetention)
	clock.set(storeExpiry.Add(-4 * time.Nanosecond))
	clock.stepBy(time.Nanosecond)
	clock.startTrace()
	recaptured, err := svc.CaptureView(ctx, driver.Filter{Assets: readerFilter})
	if err != nil {
		t.Fatal(err)
	}
	clock.stepBy(0)
	samples := clock.samples()
	if len(samples) < 4 || !samples[2].Before(storeExpiry) || samples[3].Before(storeExpiry) {
		t.Fatalf("probe and retain samples = %v, store expiry %s", samples, storeExpiry.Format(time.RFC3339Nano))
	}
	if !reflect.DeepEqual(recaptured.Ref, captured.Ref) || len(recaptured.Filter.Assets) == 0 {
		t.Fatalf("recapture %+v, session %+v", recaptured.Ref, captured.Ref)
	}
	if svc.sessionCut[reader].body != nil || svc.sessionCut[other].body != nil {
		t.Fatal("recreating the digest kept an expired session body")
	}
	held, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || !reflect.DeepEqual(held.Ref, captured.Ref) {
		t.Fatalf("reference after the deadline %+v %v", held.Ref, err)
	}
	if held.seq == original.seq {
		t.Fatal("recapture at the store deadline kept the expired slot")
	}
	_, err = reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(captured.Ref.CutID)) {
		t.Fatal(err)
	}
	otherHeld, err := svc.Lookup(ctx, otherCaptured.Ref)
	if err != nil || !reflect.DeepEqual(otherHeld.Ref, otherCaptured.Ref) {
		t.Fatalf("other reference after the deadline %+v %v", otherHeld.Ref, err)
	}
	if otherHeld.seq == otherOriginal.seq {
		t.Fatal("the other filtered reference kept the expired slot")
	}
	_, err = other.Input().RetrieveLens(ctx, graph.CutRef{CutID: otherCaptured.Ref.CutID}, request)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(otherCaptured.Ref.CutID)) {
		t.Fatal(err)
	}
}

// TestHostDriverSessionConflictsWhenRecaptureReachesTheStoreDeadline runs the
// expiry-boundary capture through the host driver's session read. Another
// caller stores the session's exact reference again at the store deadline.
// The host read is revision_conflict. It does not serve the expired view.
func TestHostDriverSessionConflictsWhenRecaptureReachesTheStoreDeadline(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.hostreader", Asset: "asset:hostreader",
		Source: "source:hostreader", Epoch: "epoch:hostreader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := &hostInput{scoped: api.SemanticInput(driver.Filter{}), session: reader}
	var assets []v1.AssetID
	for _, id := range installedAssets(t, svc) {
		if id != "asset:extra" {
			assets = append(assets, id)
		}
	}
	if len(assets) == 0 {
		t.Fatal("no asset in the session filter")
	}
	captured, err := input.Capture(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == "" {
		t.Fatal("host session capture has no cut")
	}
	original, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || original.seq == 0 {
		t.Fatalf("host session capture seq %d %v", original.seq, err)
	}
	newer, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Ref.CutID == captured.Ref.CutID {
		t.Fatal("the unfiltered capture did not demote the session cut")
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 10,
	}
	if _, err := input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request); err != nil {
		t.Fatal(err)
	}
	paged := request
	paged.PageSize = 1
	before, err := input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, paged)
	if err != nil || before.NextPage == nil || before.Cut.CutID != captured.Ref.CutID {
		t.Fatalf("host lens page %+v %v", before.Cut, err)
	}
	storeExpiry := clock.Now().Add(graph.CutRetention)
	clock.set(storeExpiry.Add(-4 * time.Nanosecond))
	clock.stepBy(time.Nanosecond)
	clock.startTrace()
	recaptured, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	clock.stepBy(0)
	samples := clock.samples()
	if len(samples) < 4 || !samples[2].Before(storeExpiry) || samples[3].Before(storeExpiry) {
		t.Fatalf("probe and retain samples = %v, store expiry %s", samples, storeExpiry.Format(time.RFC3339Nano))
	}
	if !reflect.DeepEqual(recaptured.Ref, captured.Ref) || len(recaptured.Filter.Assets) == 0 {
		t.Fatalf("recapture %+v, session %+v", recaptured.Ref, captured.Ref)
	}
	held, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || !reflect.DeepEqual(held.Ref, captured.Ref) {
		t.Fatalf("reference after the deadline %+v %v", held.Ref, err)
	}
	if held.seq == original.seq {
		t.Fatal("recapture at the store deadline kept the expired slot")
	}
	_, err = input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(captured.Ref.CutID)) {
		t.Fatal(err)
	}
	// The session recaptures its own expired reference before a read drops
	// the scoped view. The next lens page is the new evaluation.
	renewed, err := input.Capture(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(renewed.Ref, captured.Ref) || len(renewed.Ref.Members) == 0 {
		t.Fatalf("session recapture %+v, original %+v", renewed.Ref, captured.Ref)
	}
	after, err := input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, paged)
	if err != nil || after.NextPage == nil || after.Cut.CutID != captured.Ref.CutID {
		t.Fatalf("recaptured lens %+v %v", after.Cut, err)
	}
	if *after.NextPage == *before.NextPage {
		t.Fatal("host lens page stayed on the expired evaluation")
	}
	direct, err := svc.RetrieveLens(ctx, renewed.Ref, paged)
	if err != nil || direct.NextPage == nil || *direct.NextPage != *after.NextPage {
		t.Fatalf("host lens token %v, new evaluation %v, %v", after.NextPage, direct.NextPage, err)
	}
}

// TestSessionDigestRejectsATokenIssuedBeforeItsCapture issues a page token,
// advances the clock, then captures that same reference in a session. The
// session's digest read rejects the earlier token. The full reference still
// continues it.
func TestSessionDigestRejectsATokenIssuedBeforeItsCapture(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.reader", Asset: "asset:reader",
		Source: "source:reader", Epoch: "epoch:reader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	outside, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	page, err := svc.RetrieveLens(ctx, outside.Ref, request)
	if err != nil || page.NextPage == nil || page.Cut.CutID != outside.Ref.CutID {
		t.Fatalf("outside token page %+v %v", page.Cut, err)
	}
	clock.advance(time.Second)
	captured, err := reader.Input().Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(captured.Ref, outside.Ref) {
		t.Fatalf("session capture %+v, outside %+v", captured.Ref, outside.Ref)
	}
	sessionView, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || reflect.DeepEqual(sessionView.Evaluation, outside.Evaluation) {
		t.Fatalf("session evaluation %s, outside %s, %v", sessionView.Evaluation.EvaluateMonotonic.Nanoseconds, outside.Evaluation.EvaluateMonotonic.Nanoseconds, err)
	}
	_, err = reader.Input().RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	requireIdent(t, err, v1.RevisionConflict)
	continued, err := svc.RetrieveLens(ctx, outside.Ref, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	if err != nil || continued.Cut.CutID != outside.Ref.CutID {
		t.Fatalf("full reference continuation %+v %v", continued.Cut, err)
	}
}

// TestCutIDPinContinuesATokenItIssuedAfterACoveringRecapture holds the clock
// fixed. An unfiltered capture is followed by a covering filter of the same
// reference, and only then does the digest pin take a page. The stored view
// is the covering capture, which shares that evaluation. The pin continues
// the token it just issued.
func TestCutIDPinContinuesATokenItIssuedAfterACoveringRecapture(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	assets := installedAssets(t, svc)
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	filtered, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(filtered.Ref, unfiltered.Ref) || len(filtered.Filter.Assets) == 0 || !reflect.DeepEqual(filtered.Evaluation, unfiltered.Evaluation) {
		t.Fatalf("covering %+v evaluation %s, unfiltered %+v evaluation %s", filtered.Ref, filtered.Evaluation.EvaluateMonotonic.Nanoseconds, unfiltered.Ref, unfiltered.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	shared := unfiltered.Ref.CutID
	page, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared,
	})
	if err != nil || page.NextPage == nil || page.Cut.CutID != shared {
		t.Fatalf("pin token page %+v %v", page.Cut, err)
	}
	continued, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *page.NextPage,
	})
	if err != nil || continued.Cut.CutID != shared {
		t.Fatalf("pin continuation %+v %v", continued.Cut, err)
	}
	continuedSvc, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	if err != nil || continuedSvc.Cut.CutID != shared {
		t.Fatalf("service pin continuation %+v %v", continuedSvc.Cut, err)
	}

	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	recaptured, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil || recaptured.Ref.CutID != shared || reflect.DeepEqual(recaptured.Ref.NotIncluded, unfiltered.Ref.NotIncluded) {
		t.Fatalf("same-digest omission change: %+v %v", recaptured.Ref, err)
	}
	request.CutID = &shared
	request.PageToken = *page.NextPage
	for _, read := range []struct {
		name string
		lens func() (graph.LensResult, error)
	}{
		{"tree", func() (graph.LensResult, error) { return api.RetrieveLens(ctx, request) }},
		{"service", func() (graph.LensResult, error) {
			return svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, request)
		}},
	} {
		t.Run(read.name, func(t *testing.T) {
			next, err := read.lens()
			if err != nil || !reflect.DeepEqual(next.Cut, page.Cut) || len(next.Resources) == 0 {
				t.Fatalf("continuation of the original pin: %+v %v", next.Cut, err)
			}
		})
	}
}

// TestCutIDPinRejectsAFilteredTokenIssuedWhileAnUnfilteredHoldRemains holds
// the clock fixed. An unfiltered token is issued, then a covering filter
// recaptures that reference and issues a different request. The digest pin
// rejects the covering capture's token and still continues the unfiltered one.
func TestCutIDPinRejectsAFilteredTokenIssuedWhileAnUnfilteredHoldRemains(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	assets := installedAssets(t, svc)
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	held, err := svc.RetrieveLens(ctx, unfiltered.Ref, request)
	if err != nil || held.NextPage == nil || held.Cut.CutID != unfiltered.Ref.CutID {
		t.Fatalf("unfiltered token page %+v %v", held.Cut, err)
	}
	filtered, err := svc.CaptureView(ctx, driver.Filter{Assets: assets})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(filtered.Ref, unfiltered.Ref) || len(filtered.Filter.Assets) == 0 || !reflect.DeepEqual(filtered.Evaluation, unfiltered.Evaluation) {
		t.Fatalf("covering %+v evaluation %s, unfiltered %+v evaluation %s", filtered.Ref, filtered.Evaluation.EvaluateMonotonic.Nanoseconds, unfiltered.Ref, unfiltered.Evaluation.EvaluateMonotonic.Nanoseconds)
	}
	other := request
	other.Depth = request.Depth - 1
	issued, err := svc.RetrieveLens(ctx, filtered.Ref, other)
	if err != nil || issued.NextPage == nil || *issued.NextPage == *held.NextPage {
		t.Fatalf("covering token %v, unfiltered %v, %v", issued.NextPage, held.NextPage, err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	shared := unfiltered.Ref.CutID
	rejected, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: other.Lens, Entry: other.Entry, Direction: other.Direction, Depth: other.Depth,
		PageSize: other.PageSize, CutID: &shared, PageToken: *issued.NextPage,
	})
	if err == nil {
		t.Fatalf("digest pin served %+v for a covering capture's token", rejected.Cut)
	}
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(shared)) {
		t.Fatal(err)
	}
	if _, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, graph.LensRequest{
		Lens: other.Lens, Entry: other.Entry, Direction: other.Direction, Depth: other.Depth,
		PageSize: other.PageSize, PageToken: *issued.NextPage,
	}); err == nil {
		t.Fatal("service digest read continued the covering capture's token")
	} else {
		requireIdent(t, err, v1.RevisionConflict)
	}
	continued, err := api.RetrieveLens(ctx, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, CutID: &shared, PageToken: *held.NextPage,
	})
	if err != nil || continued.Cut.CutID != shared {
		t.Fatalf("pin continuation of the unfiltered token %+v %v", continued.Cut, err)
	}
	full, err := svc.RetrieveLens(ctx, filtered.Ref, graph.LensRequest{
		Lens: other.Lens, Entry: other.Entry, Direction: other.Direction, Depth: other.Depth,
		PageSize: other.PageSize, PageToken: *issued.NextPage,
	})
	if err != nil || full.Cut.CutID != filtered.Ref.CutID {
		t.Fatalf("full reference continuation %+v %v", full.Cut, err)
	}
}

// TestHostSessionDigestRejectsATokenIssuedBeforeItsCapture issues a page
// token, advances the clock, then captures that same reference through the
// host session. The session's digest read rejects the earlier token. The full
// reference still continues it.
func TestHostSessionDigestRejectsATokenIssuedBeforeItsCapture(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.hostreader", Asset: "asset:hostreader",
		Source: "source:hostreader", Epoch: "epoch:hostreader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	outside, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	page, err := svc.RetrieveLens(ctx, outside.Ref, request)
	if err != nil || page.NextPage == nil || page.Cut.CutID != outside.Ref.CutID {
		t.Fatalf("outside token page %+v %v", page.Cut, err)
	}
	clock.advance(time.Second)
	input := &hostInput{scoped: api.SemanticInput(driver.Filter{}), session: reader}
	captured, err := input.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(captured.Ref, outside.Ref) {
		t.Fatalf("host session capture %+v, outside %+v", captured.Ref, outside.Ref)
	}
	sessionView, err := svc.Lookup(ctx, captured.Ref)
	if err != nil || reflect.DeepEqual(sessionView.Evaluation, outside.Evaluation) {
		t.Fatalf("session evaluation %s, outside %s, %v", sessionView.Evaluation.EvaluateMonotonic.Nanoseconds, outside.Evaluation.EvaluateMonotonic.Nanoseconds, err)
	}
	_, err = input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	requireIdent(t, err, v1.RevisionConflict)
	continued, err := svc.RetrieveLens(ctx, outside.Ref, graph.LensRequest{
		Lens: request.Lens, Entry: request.Entry, Direction: request.Direction, Depth: request.Depth,
		PageSize: request.PageSize, PageToken: *page.NextPage,
	})
	if err != nil || continued.Cut.CutID != outside.Ref.CutID {
		t.Fatalf("full reference continuation %+v %v", continued.Cut, err)
	}
}

// TestHostSessionDigestConflictsWhenTheSlotIsReplacedBeforeRecording pauses a
// host capture after the scoped view is saved. Another caller expires that
// reference and stores it again. The session records the slot it captured, so
// the digest read is revision_conflict rather than the expired evaluation.
// The recreated reference itself still resolves.
func TestHostSessionDigestConflictsWhenTheSlotIsReplacedBeforeRecording(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	publishRevision(t, session, device, "1", "32165", clock.Now())
	extra := openPlain(t, svc, "unit.extra", "asset:extra", "source:extra", "epoch:extra", "1")
	commit(t, extra, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(extra.spec, "registry:extra")}
	}, nil)
	reader, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.hostreader", Asset: "asset:hostreader",
		Source: "source:hostreader", Epoch: "epoch:hostreader", Generation: "1",
		Validators: []v1.PackValidator{labValidator{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:       &hostCuts{svc: svc},
		Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var assets []v1.AssetID
	for _, id := range installedAssets(t, svc) {
		if id != "asset:extra" {
			assets = append(assets, id)
		}
	}
	if len(assets) == 0 {
		t.Fatal("no asset in the session filter")
	}
	filter := driver.Filter{Assets: assets}
	input := &hostInput{scoped: api.SemanticInput(driver.Filter{}), session: reader}
	input.afterScoped = func() {
		held, err := svc.Lookup(ctx, graph.CutRef{})
		if err != nil || held.seq == 0 {
			t.Fatalf("scoped capture seq %d %v", held.seq, err)
		}
		newer, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if newer.Ref.CutID == held.Ref.CutID {
			t.Fatal("the unfiltered capture did not demote the session cut")
		}
		clock.advance(graph.CutRetention)
		recaptured, err := svc.CaptureView(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(recaptured.Ref, held.Ref) || recaptured.seq == held.seq {
			t.Fatalf("recreated %+v seq %d, capture %+v seq %d", recaptured.Ref, recaptured.seq, held.Ref, held.seq)
		}
	}
	captured, err := input.Capture(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == "" {
		t.Fatal("host session capture has no cut")
	}
	if _, err := svc.Lookup(ctx, captured.Ref); err != nil {
		t.Fatalf("the recreated reference is retained: %v", err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 10,
	}
	if _, err := svc.RetrieveLens(ctx, captured.Ref, request); err != nil {
		t.Fatalf("replacement lens: %v", err)
	}
	_, err = input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	requireIdent(t, err, v1.RevisionConflict)
	if !strings.Contains(err.Error(), string(captured.Ref.CutID)) {
		t.Fatal(err)
	}
}

func TestFilteredLensHistoryIsBoundedOnTheNewestDigest(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	filter := driver.Filter{Assets: installedAssets(t, svc)}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	unfiltered, err := svc.CaptureView(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	id := unfiltered.Ref.CutID
	var tokens []string
	for range 4 {
		view, err := svc.CaptureView(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		if view.Ref.CutID != id {
			t.Fatalf("newest cut changed from %s to %s", id, view.Ref.CutID)
		}
		page, err := svc.RetrieveLens(ctx, view.Ref, request)
		if err != nil || page.NextPage == nil {
			t.Fatalf("filtered first page: %+v %v", page.Cut, err)
		}
		tokens = append(tokens, *page.NextPage)
		clock.advance(time.Second)
	}
	clock.advance(graph.CutRetention)
	view, err := svc.CaptureView(ctx, filter)
	if err != nil || view.Ref.CutID != id {
		t.Fatalf("newest capture: %+v %v", view.Ref, err)
	}
	if n := heldEvaluations(svc); n != 0 {
		t.Fatalf("newest digest still retains %d expired evaluation contexts", n)
	}
	pin := graph.CutRef{CutID: id}
	for _, token := range tokens {
		next := request
		next.PageToken = token
		_, err := svc.RetrieveLens(ctx, pin, next)
		requireIdent(t, err, v1.RevisionConflict)
	}
	pinned, err := svc.Lookup(ctx, pin)
	if err != nil || pinned.Evaluation != unfiltered.Evaluation {
		t.Fatalf("the graph pin lost its first evaluation: %v", err)
	}
	page, err := svc.RetrieveLens(ctx, pin, request)
	if err != nil || page.NextPage == nil || *page.NextPage == tokens[0] {
		t.Fatalf("unfiltered first page: %+v %v", page.Cut, err)
	}
	request.PageToken = *page.NextPage
	if _, err := svc.RetrieveLens(ctx, pin, request); err != nil {
		t.Fatalf("unfiltered continuation: %v", err)
	}
}

func heldEvaluations(svc *Service) int {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	seen := map[*View]bool{}
	n := 0
	add := func(view *View) {
		if view == nil || seen[view] {
			return
		}
		seen[view] = true
		n += len(view.evaluations)
	}
	for _, view := range svc.views {
		add(view)
	}
	for _, view := range svc.unfilteredByID {
		add(view)
	}
	return n
}

func freshnessAt(t *testing.T, view View, asset v1.AssetID, candidate v1.CandidateID) v1.Freshness {
	t.Helper()
	snap, ok := snapOf(view.Members, asset)
	if !ok {
		t.Fatalf("missing member %s", asset)
	}
	evaluated, err := v1.EvaluateSnapshot(snap, view.Evaluation)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range evaluated.Facts {
		if item.CandidateID == candidate {
			return item.Freshness
		}
	}
	t.Fatalf("missing candidate %s", candidate)
	return ""
}

func currentResources(view View) int {
	excluded := map[v1.AssetID]bool{}
	for _, id := range view.Cut.Excluded() {
		excluded[id] = true
	}
	n := 0
	for _, snap := range view.Members {
		if excluded[snap.AssetID] {
			continue
		}
		for _, resource := range snap.Resources {
			if resource.State == v1.ResourceCurrent {
				n++
			}
		}
	}
	return n
}

func assetsIn(view View) []v1.AssetID {
	out := make([]v1.AssetID, 0, len(view.Ref.Members)+len(view.Omissions))
	for _, member := range view.Ref.Members {
		out = append(out, member.AssetID)
	}
	for _, omitted := range view.Omissions {
		out = append(out, omitted.AssetID)
	}
	return out
}

func snapHas(snaps []v1.Snapshot, asset v1.AssetID) bool {
	_, ok := snapOf(snaps, asset)
	return ok
}

func assetList(snaps []v1.Snapshot) string {
	parts := make([]string, 0, len(snaps))
	for _, snap := range snaps {
		parts = append(parts, string(snap.AssetID))
	}
	return strings.Join(parts, ",")
}

func currentResource(snaps []v1.Snapshot, asset v1.AssetID) (v1.ResourceID, bool) {
	snap, ok := snapOf(snaps, asset)
	if !ok {
		return "", false
	}
	for _, resource := range snap.Resources {
		if resource.State == v1.ResourceCurrent && resource.ResourceID != "" {
			return resource.ResourceID, true
		}
	}
	return "", false
}

func lensHolds(result graph.LensResult, asset v1.AssetID) bool {
	for _, resource := range result.Resources {
		if resource.AssetID == asset {
			return true
		}
	}
	return false
}

// TestPinnedContinuationLooksOnlyAtCapturesThatIssuedAToken stores several
// captures of one digest with different omission vectors. A pinned continuation
// looks at the ones an unexpired unfiltered page token still names, whether that
// evaluation is the capture's current one or an earlier one. A capture with no
// token, with only a filtered capture's token, of another cut, or whose token
// has expired is not looked at. Every full reference stays readable.
func TestPinnedContinuationLooksOnlyAtCapturesThatIssuedAToken(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	if err := svc.Install(ctx, installationPlan(t)); err != nil {
		t.Fatal(err)
	}
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 1,
	}
	var shared v1.Digest
	capture := func(name string) View {
		t.Helper()
		if name != "" {
			openPlain(t, svc, "unit."+name, "asset:"+name, "source:"+name, "epoch:"+name, "1")
		}
		view, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if shared == "" {
			shared = view.Ref.CutID
		}
		if view.Ref.CutID != shared {
			t.Fatalf("capture %q changed the cut", name)
		}
		return view
	}
	page := func(ref graph.CutRef) string {
		t.Helper()
		result, err := svc.RetrieveLens(ctx, ref, request)
		if err != nil || result.NextPage == nil {
			t.Fatalf("first page %+v %v", result.Cut, err)
		}
		return *result.NextPage
	}
	// No token.
	silent := capture("")
	// An unfiltered token on an evaluation that a recapture then replaces.
	earlier := capture("earlier")
	earlierToken := page(graph.CutRef{CutID: shared})
	clock.advance(time.Second)
	if again := capture(""); !reflect.DeepEqual(again.Ref, earlier.Ref) {
		t.Fatalf("recapture %+v, want %+v", again.Ref, earlier.Ref)
	}
	// Only a covering filtered capture's token.
	filtered := capture("filtered")
	covered, err := svc.CaptureView(ctx, driver.Filter{Assets: assetsIn(filtered)})
	if err != nil || !reflect.DeepEqual(covered.Ref, filtered.Ref) || len(covered.Filter.Assets) == 0 {
		t.Fatalf("covering filter %+v %v", covered.Ref, err)
	}
	page(covered.Ref)
	// An unfiltered token on the capture's current evaluation.
	current := capture("current")
	currentToken := page(graph.CutRef{CutID: shared})
	newest := capture("newest")

	looked := func(id v1.Digest) []graph.CutRef {
		var refs []graph.CutRef
		for _, view := range svc.otherCaptures(id, newest.Ref) {
			refs = append(refs, view.Ref)
		}
		return refs
	}
	if got := looked(shared); !reflect.DeepEqual(got, []graph.CutRef{earlier.Ref, current.Ref}) {
		t.Fatalf("looked at %+v, want %+v and %+v", got, earlier.Ref, current.Ref)
	}
	if got := looked(digestOf("pin.other")); len(got) != 0 {
		t.Fatalf("another cut looked at %+v", got)
	}
	for _, held := range []struct {
		view  View
		token string
	}{{earlier, earlierToken}, {current, currentToken}} {
		next := request
		next.PageToken = held.token
		result, err := svc.RetrieveLens(ctx, graph.CutRef{CutID: shared}, next)
		if err != nil || !reflect.DeepEqual(result.Cut.NotIncluded, held.view.Ref.NotIncluded) {
			t.Fatalf("continuation %+v %v, want omissions %+v", result.Cut, err, held.view.Ref.NotIncluded)
		}
	}

	// The digest stays newest, so its captures stay. The tokens expire.
	clock.advance(graph.CutRetention)
	if got := looked(shared); len(got) != 0 {
		t.Fatalf("expired tokens still look at %+v", got)
	}
	for _, view := range []View{silent, earlier, filtered, current, newest} {
		got, err := svc.Lookup(ctx, view.Ref)
		if err != nil || !reflect.DeepEqual(got.Ref, view.Ref) {
			t.Fatalf("full reference %+v = %+v %v", view.Ref, got.Ref, err)
		}
	}
}
