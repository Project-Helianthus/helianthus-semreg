package tree_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func snapshotCopyViews(t *testing.T) (*fakeCuts, []tree.CutView) {
	t.Helper()
	cuts := newFakeCuts(t)
	site := siteAsset("asset.a", "res:site", "res:grid1", "res:grid2")
	site.facts = []semreg.FactKey{factKey("fact.power", "res:grid1")}
	cuts.add(site)
	cuts.add(equipmentAsset("asset.b", "res:shared"))
	cuts.add(equipmentAsset("asset.c", "res:shared"))
	cuts.declared["asset.pending"] = graph.NotIncludedSourceUnavailable
	cuts.routes = []driver.SettingRoute{{
		Operation: powerFact, Owner: driver.SourceRef{PathKey: "route.one"},
		Limits: &driver.ValueLimits{Origin: driver.LimitDeviceQuery},
	}}
	full, err := cuts.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	onlySite, err := cuts.build(driver.Filter{Assets: []semreg.AssetID{"asset.a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := full.Cut.Excluded(); !reflect.DeepEqual(got, []semreg.AssetID{"asset.b", "asset.c"}) {
		t.Fatalf("test fixture exclusions = %v", got)
	}
	views := []tree.CutView{full, onlySite}
	for _, view := range views {
		for i, member := range view.Members {
			view.Members[i] = strictSnapshotCopy(t, member)
		}
	}
	return cuts, views
}

func snapshotCopyInput(t *testing.T, cuts tree.CutSource, scope driver.Filter) *tree.ScopedInput {
	t.Helper()
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: installation, Bridge: bridge, Incarnation: incarnation, Lifecycle: newFakeLife()},
		Cuts:       cuts,
		Operations: &fakeOps{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return api.SemanticInput(scope)
}

func strictSnapshotCopy(t *testing.T, source semreg.Snapshot) semreg.Snapshot {
	t.Helper()
	raw, err := semreg.CanonicalJSON(source)
	if err != nil {
		t.Fatal(err)
	}
	copy, err := semreg.Decode[semreg.Snapshot](raw)
	if err != nil {
		t.Fatal(err)
	}
	return copy
}

func editSnapshotCopy(snapshot semreg.Snapshot) {
	*snapshot.Resources[0].Anchor.Slot = "slot-edited"
	snapshot.Resources[0].Anchor.Evidence[0] = evidence("edited anchor")
	snapshot.Relations[0].Basis[0] = evidence("edited relation")
	*snapshot.Facts[0].Key.Dimensions[0].Value.Text = "res:edited"
	*snapshot.Facts[0].Candidates[0].Value.Boolean = true
	snapshot.Facts[0].Candidates[0].Evidence[0] = evidence("edited candidate")
}

func TestGroupedSnapshotCopiesKeepSourceCallerAndContinuationIndependent(t *testing.T) {
	cuts, views := snapshotCopyViews(t)
	input := snapshotCopyInput(t, frozenGroupCuts{views: views}, driver.Filter{})
	filters := []driver.Filter{{}, {Assets: []semreg.AssetID{"asset.a"}}}
	want := strictSnapshotCopy(t, views[0].Members[0])
	read := func(t *testing.T) driver.GroupedCapture {
		t.Helper()
		got, err := input.CaptureGroups(ctx, filters)
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Groups) != len(views) {
			t.Fatalf("got %d groups, want %d", len(got.Groups), len(views))
		}
		for i, group := range got.Groups {
			if len(group.Snapshots) != 1 || !reflect.DeepEqual(group.Snapshots[0], want) ||
				!reflect.DeepEqual(group.Ref, views[i].Ref) || !reflect.DeepEqual(group.Findings, views[i].Cut.Findings()) ||
				!reflect.DeepEqual(group.SettingRoutes, views[i].SettingRoutes) {
				t.Fatalf("group %d differs from strict copy or captured view: %+v", i, group.Ref)
			}
		}
		if got.Cursor != views[0].Cursor || got.Evaluation != views[0].Evaluation || got.Catalog != views[0].Catalog.Digest() {
			t.Fatalf("grouped capture metadata differs: %+v", got)
		}
		return got
	}
	first := read(t)
	firstRef := views[0].Ref
	page1, err := input.RetrieveLens(ctx, firstRef, lensRequest(1))
	if err != nil || page1.NextPage == nil {
		t.Fatalf("first page: %+v, %v", page1.Cut, err)
	}
	next := lensRequest(1)
	next.PageToken = *page1.NextPage
	wantPage, err := input.RetrieveLens(ctx, firstRef, next)
	if err != nil || len(wantPage.Resources) != 1 {
		t.Fatalf("second page: %+v, %v", wantPage.Cut, err)
	}

	t.Run("concurrent same cut", func(t *testing.T) {
		for range 4 {
			t.Run("reader", func(t *testing.T) {
				t.Parallel()
				capture := read(t)
				editSnapshotCopy(capture.Groups[0].Snapshots[0])
				capture.Groups[0].SettingRoutes[0].Limits.Origin = driver.LimitSpecification
				if !reflect.DeepEqual(capture.Groups[1].Snapshots[0], want) {
					t.Fatal("an edited group changed its sibling")
				}
				page, err := input.RetrieveLens(ctx, firstRef, next)
				if err != nil || !reflect.DeepEqual(page, wantPage) {
					t.Fatalf("concurrent continuation changed: %v", err)
				}
				*page.Resources[0].Resource.Anchor.Slot = "slot-page-edit"
			})
		}
	})

	edited := read(t)
	editSnapshotCopy(edited.Groups[0].Snapshots[0])
	edited.Groups[0].Ref.Members[0].AssetID = "asset.edited"
	edited.Groups[0].Ref.NotIncluded[0].Reason = graph.NotIncludedExcluded
	edited.Groups[0].SettingRoutes[0].Limits.Origin = driver.LimitSpecification
	if !reflect.DeepEqual(views[0].Members[0], want) || views[0].Ref.Members[0].AssetID != "asset.a" ||
		views[0].Ref.NotIncluded[0].Reason != graph.NotIncludedSourceUnavailable ||
		views[0].SettingRoutes[0].Limits.Origin != driver.LimitDeviceQuery {
		t.Fatal("the caller edited the source's view")
	}

	editSnapshotCopy(views[0].Members[0])
	*views[0].Members[1].Resources[0].Anchor.Slot = "slot-source-edit"
	views[0].Members[1].SnapshotID = "snapshot:source-edit"
	views[0].SettingRoutes[0].Limits.Origin = driver.LimitSpecification
	if !reflect.DeepEqual(first.Groups[0].Snapshots[0], want) || first.Groups[0].SettingRoutes[0].Limits.Origin != driver.LimitDeviceQuery {
		t.Fatal("the source edited a capture already handed out")
	}
	// Rebuild the source's newest view with a later publication. The existing
	// continuation must still read the earlier session body and omissions.
	cuts.add(equipmentAsset("asset.d", "res:new"))
	published, err := cuts.build(driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if published.Ref.CutID == firstRef.CutID {
		t.Fatal("publication did not change the cut")
	}
	views[0] = published
	later, err := input.CaptureGroups(ctx, filters)
	if err != nil || later.Groups[0].Ref.CutID != published.Ref.CutID {
		t.Fatalf("later capture = %+v, %v", later, err)
	}
	page, err := input.RetrieveLens(ctx, firstRef, next)
	if err != nil || !reflect.DeepEqual(page, wantPage) {
		t.Fatalf("continuation changed after the source edit and publication: %v", err)
	}
}

func TestGroupedSnapshotCopiesRejectMalformedVisibleAndExcludedMembers(t *testing.T) {
	for _, tc := range []struct {
		name   string
		member int
	}{
		{"visible", 0},
		{"excluded", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, views := snapshotCopyViews(t)
			view := &views[0]
			want := view.Members[tc.member]
			view.Members[tc.member].Contract = "invalid"
			_, wantErr := semreg.CanonicalJSON(view.Members[tc.member])
			input := snapshotCopyInput(t, frozenGroupCuts{views: views[:1]}, driver.Filter{})
			got, err := input.CaptureGroups(ctx, []driver.Filter{{}})
			mustCode(t, err, semreg.InvalidContract)
			if err.Error() != wantErr.Error() || !reflect.DeepEqual(got, driver.GroupedCapture{}) {
				t.Fatalf("malformed view = %+v, %v; want %v", got, err, wantErr)
			}
			if _, err := input.RetrieveLens(ctx, view.Ref, lensRequest(1)); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
				t.Fatalf("malformed view became available for reads: %v", err)
			}
			view.Members[tc.member] = want
			if _, err := input.CaptureGroups(ctx, []driver.Filter{{}}); err != nil {
				t.Fatalf("valid retry: %v", err)
			}
			if tc.member == 0 {
				view.Members[0].Contract = "invalid"
				if _, err := input.CaptureGroups(ctx, []driver.Filter{{}}); semreg.ErrorIdentifier(err) != semreg.InvalidContract {
					t.Fatalf("repeated capture returned a newly malformed visible member: %v", err)
				}
			}
		})
	}
}

func TestGroupedSnapshotCopiesKeepScopeCancellationAndRetentionRefusal(t *testing.T) {
	cuts, views := snapshotCopyViews(t)
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	retentionErr := &semreg.Error{ID: semreg.RevisionConflict, Detail: "test slot expired"}
	views[1].CheckRetention = func() error { return retentionErr }
	source := frozenGroupCuts{CutSource: cuts, views: views[1:]}
	input := snapshotCopyInput(t, source, driver.Filter{Assets: []semreg.AssetID{"asset.a"}})
	if got, err := input.CaptureGroups(ctx, []driver.Filter{{Assets: []semreg.AssetID{"asset.b"}}}); semreg.ErrorIdentifier(err) != semreg.DanglingReference || !reflect.DeepEqual(got, driver.GroupedCapture{}) {
		t.Fatalf("widened capture = %+v, %v", got, err)
	}
	if got, err := input.CaptureGroups(ctx, []driver.Filter{{}}); semreg.ErrorIdentifier(err) != semreg.RevisionConflict || !reflect.DeepEqual(got, driver.GroupedCapture{}) {
		t.Fatalf("unretained capture = %+v, %v", got, err)
	}
	views[1].CheckRetention = func() error { cancel(); return nil }
	if got, err := input.CaptureGroups(canceled, []driver.Filter{{}}); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, driver.GroupedCapture{}) {
		t.Fatalf("canceled capture = %+v, %v", got, err)
	}
}

type snapshotReplayCuts struct{ frozenGroupCuts }

func (s snapshotReplayCuts) Capture(context.Context, driver.Filter) (tree.CutView, error) {
	return s.views[0], nil
}

func (s snapshotReplayCuts) ResumeViews(context.Context, driver.Cursor, driver.Filter) (driver.Changes, []tree.CutView, error) {
	return driver.Changes{Commits: make([]driver.SemanticCut, len(s.views))}, s.views, nil
}

func TestSnapshotCopiesPreserveHistoricalRelationWire(t *testing.T) {
	_, views := snapshotCopyViews(t)
	view := views[1]
	raw, err := json.Marshal(view.Members[0])
	if err != nil {
		t.Fatal(err)
	}
	var document jsonObject
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	for _, row := range document["relations"].([]any) {
		row.(map[string]any)["definition"] = relSiteGrid
	}
	delete(document, "snapshot_id")
	identity, err := semreg.CanonicalJSON(document)
	if err != nil {
		t.Fatal(err)
	}
	document["snapshot_id"] = fmt.Sprintf("sha256:%x", sha256.Sum256(identity))
	wire, err := semreg.CanonicalJSON(document)
	if err != nil {
		t.Fatal(err)
	}
	member, err := semreg.Decode[semreg.Snapshot](wire)
	if err != nil {
		t.Fatal(err)
	}
	view.Members = []semreg.Snapshot{member}
	view.Cut, err = graph.AssembleCut(view.Members, view.Catalog, graph.CutComplete)
	if err != nil {
		t.Fatal(err)
	}
	view.Ref = graph.CutRef{CutID: view.Cut.ID(), Completeness: view.Cut.Completeness(), Members: view.Cut.Members()}
	source := snapshotReplayCuts{frozenGroupCuts{views: []tree.CutView{view}}}
	for _, mode := range []string{"single", "grouped", "resume"} {
		t.Run(mode, func(t *testing.T) {
			input := snapshotCopyInput(t, source, driver.Filter{})
			for range 2 {
				var cut driver.SemanticCut
				var err error
				switch mode {
				case "single":
					cut, err = input.Capture(ctx, driver.Filter{})
				case "grouped":
					var capture driver.GroupedCapture
					if capture, err = input.CaptureGroups(ctx, []driver.Filter{{}}); err == nil {
						cut = capture.Groups[0].SemanticCut
					}
				case "resume":
					var changes driver.Changes
					if changes, err = input.Resume(ctx, driver.Cursor{}, driver.Filter{}); err == nil {
						cut = changes.Commits[0]
					}
				}
				if err != nil || len(cut.Snapshots) != 1 || !reflect.DeepEqual(cut.Snapshots[0], member) {
					t.Fatalf("capture differed from the historical member: %v", err)
				}
				got, err := semreg.CanonicalJSON(cut.Snapshots[0])
				if err != nil || string(got) != string(wire) {
					t.Fatalf("historical canonical representation changed: %v", err)
				}
				editSnapshotCopy(cut.Snapshots[0])
				if _, err := input.RetrieveLens(ctx, view.Ref, lensRequest(1)); err != nil {
					t.Fatalf("retained historical snapshot after caller edit: %v", err)
				}
			}
		})
	}
}
