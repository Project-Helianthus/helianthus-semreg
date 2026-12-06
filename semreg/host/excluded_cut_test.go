package host

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestHostReadsCutWithExcludedMembers(t *testing.T) {
	ctx := context.Background()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	cfg := Config{InstallationKey: "installation.excluded", BridgeID: "bridge.excluded", StateDir: t.TempDir(), Clock: clock, Calendar: ptr("UTC")}
	for _, name := range []driver.InstanceKey{"source.a", "source.b", "source.c"} {
		cfg.Instances = append(cfg.Instances, InstanceConfig{Kind: kindConsumer, Instance: name, Enabled: true, Options: options(kindConsumer)})
	}
	site := openStarted(t, cfg, factory)
	t.Cleanup(func() {
		if err := site.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	api := site.Tree()
	a := factory.started["source.a"].session
	b := factory.started["source.b"].session
	c := factory.started["source.c"].session
	shared, onlyA, onlyB, kept := cutEquipment("shared"), cutEquipment("a"), cutEquipment("b"), cutEquipment("c")
	for _, source := range []struct {
		session   driver.Session
		resources []v1.Resource
	}{
		{a, []v1.Resource{onlyA, shared}},
		{b, []v1.Resource{onlyB}},
		{c, []v1.Resource{kept}},
	} {
		publishCutResources(t, ctx, source.session, []v1.SourceDescriptor{{
			ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: evidenceOf("excluded cut"), StartedAt: timePoint(clock.Now()), State: v1.SourceCurrent, Revision: "1",
		}}, source.resources...)
	}
	filter := driver.Filter{}
	input := c.SemanticInput()
	initial, err := input.Capture(ctx, filter)
	if err != nil || initial.Ref.Completeness != graph.CutComplete || len(initial.Ref.Members) != 4 {
		t.Fatalf("initial capture = %+v, %v", initial.Ref, err)
	}
	request := lensRequest()
	before, err := input.RetrieveLens(ctx, initial.Ref, request)
	if err != nil {
		t.Fatal(err)
	}
	assetOf := map[v1.ResourceID]v1.AssetID{}
	for _, row := range before.Resources {
		assetOf[row.Resource.ResourceID] = row.AssetID
	}
	if assetOf[kept.ResourceID] == "" || assetOf[onlyA.ResourceID] == "" || assetOf[onlyB.ResourceID] == "" {
		t.Fatalf("initial lens lacks fixture resources: %+v", assetOf)
	}
	listRequest := graph.ListRequest{PageSize: 64}
	beforeList, err := api.ListResources(ctx, listRequest)
	if err != nil {
		t.Fatal(err)
	}
	beforeTraversal, err := api.Traverse(ctx, hierarchyTraversal())
	if err != nil {
		t.Fatal(err)
	}

	excluded := []v1.AssetID{assetOf[onlyA.ResourceID], assetOf[onlyB.ResourceID]}
	slices.Sort(excluded)
	isExcluded := func(asset v1.AssetID) bool { return slices.Contains(excluded, asset) }
	keptSnapshots := slices.DeleteFunc(slices.Clone(initial.Snapshots), func(row v1.Snapshot) bool { return isExcluded(row.AssetID) })
	keptLens := slices.DeleteFunc(slices.Clone(before.Resources), func(row graph.LensResource) bool { return isExcluded(row.AssetID) })
	keptPage := slices.DeleteFunc(slices.Clone(beforeList.Page.Resources), func(row graph.ResourceEntry) bool { return isExcluded(row.AssetID) })
	keptTraversal := slices.DeleteFunc(slices.Clone(beforeTraversal.Page.Resources), func(row graph.ReachedResource) bool {
		return isExcluded(row.AssetID)
	})
	omissions := []graph.NotIncludedAsset{
		{AssetID: excluded[0], Reason: graph.NotIncludedExcluded},
		{AssetID: excluded[1], Reason: graph.NotIncludedExcluded},
	}
	publishCutResources(t, ctx, b, nil, shared)

	assertPartial := func(t *testing.T, cut driver.SemanticCut) {
		t.Helper()
		ref := cut.Ref
		if ref.Completeness != graph.CutPartial || !reflect.DeepEqual(ref.NotIncluded, omissions) {
			t.Fatalf("partial cut = %+v, want omissions %+v", ref, omissions)
		}
		if len(ref.Members) != len(initial.Ref.Members) {
			t.Fatalf("cut has %d members, want %d", len(ref.Members), len(initial.Ref.Members))
		}
		for i, prior := range initial.Ref.Members {
			member := ref.Members[i]
			changed := prior.AssetID == assetOf[onlyB.ResourceID]
			if member.AssetID != prior.AssetID || (member.SnapshotID != prior.SnapshotID) != changed {
				t.Fatalf("unexpected member after the conflicting publication: %+v, previously %+v", member, prior)
			}
		}
		if !reflect.DeepEqual(cut.Snapshots, keptSnapshots) {
			t.Fatal("semantic output must contain only the unchanged third member and installation")
		}
	}
	assertLens := func(t *testing.T, reader driver.SemanticInput, ref graph.CutRef) {
		t.Helper()
		lens, err := reader.RetrieveLens(ctx, ref, request)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(lens.Cut, ref) || !reflect.DeepEqual(lens.Resources, keptLens) {
			t.Fatalf("partial lens = %+v, resources %+v", lens.Cut, lens.Resources)
		}
		for _, id := range []v1.ResourceID{shared.ResourceID, onlyA.ResourceID, onlyB.ResourceID} {
			explicit := request
			explicit.Entry = graph.EntryPoint{Kind: graph.EntryResource, Resource: id}
			if _, err := reader.RetrieveLens(ctx, ref, explicit); v1.ErrorIdentifier(err) != v1.DanglingReference {
				t.Fatalf("excluded resource %s is readable as current: %v", id, err)
			}
		}
	}
	t.Run("resume", func(t *testing.T) {
		// The zero cursor resumes from this session's earlier complete capture.
		changes, err := input.Resume(ctx, driver.Cursor{}, filter)
		if err != nil || changes.Resync || len(changes.Commits) != 1 {
			t.Fatalf("resume = %d commits, resync %v, %v", len(changes.Commits), changes.Resync, err)
		}
		assertPartial(t, changes.Commits[0])
		assertLens(t, input, changes.Commits[0].Ref)
	})
	t.Run("capture", func(t *testing.T) {
		reader := a.SemanticInput()
		cut, err := reader.Capture(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		assertPartial(t, cut)
		assertLens(t, reader, cut.Ref)
	})
	t.Run("tree reads", func(t *testing.T) {
		opened, err := api.Capture(ctx, tree.CutOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer opened.Close()
		for _, list := range []func(context.Context, graph.ListRequest) (tree.ListResult, error){api.ListResources, opened.ListResources} {
			listed, err := list(ctx, listRequest)
			if err != nil || listed.Page.Completeness != graph.CutPartial || len(listed.Page.Members) != len(initial.Ref.Members) ||
				!slices.Equal(listed.Page.Excluded, excluded) || !reflect.DeepEqual(listed.NotIncluded, omissions) ||
				!reflect.DeepEqual(listed.Page.Resources, keptPage) {
				t.Fatalf("partial listing = %+v, %v", listed, err)
			}
		}
		lens, err := opened.RetrieveLens(ctx, request)
		if err != nil || lens.Cut.Completeness != graph.CutPartial || !reflect.DeepEqual(lens.Resources, keptLens) {
			t.Fatalf("retained lens = %+v, %v", lens, err)
		}
		traversed, err := opened.Traverse(ctx, hierarchyTraversal())
		if err != nil || traversed.Page.Completeness != graph.CutPartial || !reflect.DeepEqual(traversed.Page.Resources, keptTraversal) {
			t.Fatalf("retained traversal = %+v, %v", traversed, err)
		}
	})

	shared.State, shared.Revision = v1.ResourceWithdrawn, "2"
	publishCutResources(t, ctx, b, nil, shared)
	recovered, err := input.Capture(ctx, filter)
	if err != nil || recovered.Ref.Completeness != graph.CutComplete || len(recovered.Ref.NotIncluded) != 0 ||
		len(recovered.Ref.Members) != len(initial.Ref.Members) || len(recovered.Snapshots) != len(initial.Snapshots) {
		t.Fatalf("recovered capture = %+v, %v", recovered.Ref, err)
	}
	lens, err := input.RetrieveLens(ctx, recovered.Ref, request)
	if err != nil || !reflect.DeepEqual(lens.Cut, recovered.Ref) || len(lens.Findings) != 0 || !reflect.DeepEqual(lens.Resources, before.Resources) {
		t.Fatalf("recovered lens = %+v, %v", lens, err)
	}
	listed, err := api.ListResources(ctx, listRequest)
	if err != nil || listed.Page.Completeness != graph.CutComplete || len(listed.NotIncluded) != 0 ||
		!reflect.DeepEqual(listed.Page.Resources, beforeList.Page.Resources) {
		t.Fatalf("recovered listing = %+v, %v", listed, err)
	}
}

func cutEquipment(name string) v1.Resource {
	slot := "fixture." + name
	evidence := []v1.EvidenceRef{evidenceOf("excluded cut equipment")}
	return v1.Resource{
		ResourceID: v1.ResourceID("resource:excluded-cut:" + name), Kind: "resource.equipment", State: v1.ResourceCurrent, Revision: "1",
		Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
		Origin: v1.OriginRef{OriginID: "origin:operator:excluded-cut", Kind: v1.OriginOperator, Evidence: evidence},
	}
}

func publishCutResources(t *testing.T, ctx context.Context, session driver.Session, sources []v1.SourceDescriptor, resources ...v1.Resource) {
	t.Helper()
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Abort(ctx)
	if err := tx.Stage(v1.PublicationBatch{SourceUpserts: sources, ResourceUpserts: resources}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
