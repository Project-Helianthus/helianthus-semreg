package tree_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// A frozen source isolates the tree's handoff and retention from publication
// and graph assembly. Lookups only confirm that the view is still retained.
type frozenGroupCuts struct {
	tree.CutSource
	views []tree.CutView
}

func (f frozenGroupCuts) CaptureGroupViews(context.Context, []driver.Filter) ([]tree.CutView, error) {
	return f.views, nil
}

func (f frozenGroupCuts) Lookup(context.Context, graph.CutRef) (tree.CutView, error) {
	return tree.CutView{}, nil
}

func benchmarkSnapshot(b *testing.B, asset assetSpec) semreg.Snapshot {
	b.Helper()
	sort.Slice(asset.resources, func(i, j int) bool { return asset.resources[i].ResourceID < asset.resources[j].ResourceID })
	snapshot := semreg.Snapshot{
		Contract: semreg.ContractKernelV1, AssetID: asset.id,
		Revisions:         semreg.RevisionVector{Semantic: "1", Identity: "1", Facts: "1", Services: "1", Capabilities: "1", Structure: "1"},
		EvaluatedAt:       semreg.TimePoint{UnixNanoseconds: "1", ClockID: "clock.utc", UncertaintyNS: "0"},
		EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock:tree", Nanoseconds: "1"},
		Sources:           []semreg.SourceDescriptor{}, Bindings: []semreg.NativeBinding{}, IdentityLinks: []semreg.IdentityLink{},
		Facts: []semreg.FactEnvelope{}, Services: []semreg.ServiceInstance{}, Capabilities: []semreg.CapabilityInstance{},
		Fences: []semreg.GenerationFence{}, Cursors: []semreg.PublicationCursor{}, Resources: asset.resources, Relations: asset.relations,
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		b.Fatal(err)
	}
	var object jsonObject
	if err := json.Unmarshal(raw, &object); err != nil {
		b.Fatal(err)
	}
	delete(object, "snapshot_id")
	canonical, err := semreg.CanonicalJSON(object)
	if err != nil {
		b.Fatal(err)
	}
	snapshot.SnapshotID = semreg.SnapshotID(fmt.Sprintf("sha256:%x", sha256.Sum256(canonical)))
	return snapshot
}

func BenchmarkGroupedSnapshotCopies(b *testing.B) {
	catalog, err := graph.Embedded()
	if err != nil {
		b.Fatal(err)
	}
	views := make([]tree.CutView, 3)
	filters := make([]driver.Filter, len(views))
	for group := range views {
		var members []semreg.Snapshot
		for member := range 3 {
			stem := fmt.Sprintf("%d-%d", group, member)
			asset := semreg.AssetID("asset." + stem)
			var grids []string
			for grid := range 8 {
				grids = append(grids, fmt.Sprintf("res:grid-%s-%02d", stem, grid))
			}
			members = append(members, benchmarkSnapshot(b, siteAsset(asset, "res:site-"+stem, grids...)))
			filters[group].Assets = append(filters[group].Assets, asset)
		}
		cut, err := graph.AssembleCut(members, catalog, graph.CutComplete)
		if err != nil {
			b.Fatal(err)
		}
		views[group] = tree.CutView{Cut: cut, Members: members, Catalog: catalog,
			Ref: graph.CutRef{CutID: cut.ID(), Completeness: cut.Completeness(), Members: cut.Members()}}
	}
	api, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: installation, Bridge: bridge, Incarnation: incarnation, Lifecycle: newFakeLife()},
		Cuts:       frozenGroupCuts{views: views},
		Operations: &fakeOps{},
	})
	if err != nil {
		b.Fatal(err)
	}

	b.Run("first", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			input := api.SemanticInput(driver.Filter{})
			if _, err := input.CaptureGroups(ctx, filters); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("repeat", func(b *testing.B) {
		input := api.SemanticInput(driver.Filter{})
		if _, err := input.CaptureGroups(ctx, filters); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			if _, err := input.CaptureGroups(ctx, filters); err != nil {
				b.Fatal(err)
			}
		}
	})
}
