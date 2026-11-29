package runtime

import (
	"context"
	"reflect"
	"strings"
	"testing"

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
	before := len(svc.order)
	_, err = svc.Lookup(ctx, graph.CutRef{CutID: filtered.Ref.CutID})
	requireIdent(t, err, v1.RevisionConflict)
	if strings.Contains(err.Error(), "expired at") || !strings.Contains(err.Error(), string(filtered.Ref.CutID)) {
		t.Fatal(err)
	}
	if len(svc.order) != before {
		t.Fatalf("lookup stored %d views, had %d", len(svc.order), before)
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
