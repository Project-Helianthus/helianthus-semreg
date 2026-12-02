package host

import (
	"context"
	"reflect"
	"testing"
	"time"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestHostSessionReadsResumedLens(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	site := openStarted(t, Config{
		InstallationKey: "installation.resume", BridgeID: "bridge.resume", StateDir: t.TempDir(), Clock: clock, Calendar: ptr("UTC"),
		Instances: []InstanceConfig{
			{Kind: kindOwner, Instance: "owner.one", Enabled: true, Options: options(kindOwner)},
			{Kind: kindConsumer, Instance: "consumer.one", Enabled: true, Options: options(kindConsumer)},
		},
	}, factory)
	defer func() { _ = site.Close(context.Background()) }()
	input := factory.started["consumer.one"].session.SemanticInput()
	initial, err := input.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	owner := factory.ownerInstances()[0]
	other := owner.session.SemanticInput()
	_, binding := zoneFactCoefficient(t, initial)
	filter := driver.Filter{Assets: []v1.AssetID{binding.AssetID}}
	if _, err := other.Capture(ctx, filter); err != nil {
		t.Fatal(err)
	}
	publishOwnerCoefficient(t, owner, "29415")
	publishOwnerCoefficient(t, owner, "29315")
	changes, err := input.Resume(ctx, driver.Cursor{}, driver.Filter{})
	if err != nil || changes.Resync || len(changes.Commits) != 2 {
		t.Fatalf("expected two resumed owner commits: %v, %d commits, resync %v", err, len(changes.Commits), changes.Resync)
	}
	first, later := changes.Commits[0].Ref, changes.Commits[1].Ref
	if first.CutID == initial.Ref.CutID || first.CutID == later.CutID {
		t.Fatal("resumed commits did not preserve their distinct revisions")
	}
	assertResumedLens(t, ctx, input, first, "29415")
	assertResumedLens(t, ctx, input, later, "29315")
	if first.Completeness != graph.CutPartial || len(first.NotIncluded) != 1 || first.NotIncluded[0].Reason != graph.NotIncludedSourceUnavailable {
		t.Fatalf("resumed cut dropped an unavailable instance: %+v", first)
	}
	filtered, err := other.Resume(ctx, driver.Cursor{}, filter)
	if err != nil || len(filtered.Commits) != 2 {
		t.Fatalf("filtered commits %d: %v", len(filtered.Commits), err)
	}
	for _, commit := range filtered.Commits {
		if commit.Ref.Completeness != graph.CutComplete || len(commit.Ref.Members) != 1 || commit.Ref.Members[0].AssetID != filter.Assets[0] || len(commit.Ref.NotIncluded) != 0 {
			t.Fatalf("resumed filtered cut widened: %+v", commit.Ref)
		}
	}
	filteredRef := filtered.Commits[0].Ref
	assertResumedLens(t, ctx, other, filteredRef, "29415")
	scope := zoneResource
	sumLens := lensRequest()
	sumLens.Entry = graph.EntryPoint{Kind: graph.EntryResource, Resource: scope}
	definition := v1.DefinitionRef{Pack: owner.facts.op.Ref.Pack, ID: "thermal.measurement.air_temperature", Version: "1.0.0"}
	if _, err := other.SumMembers(ctx, filteredRef, sumLens, definition, scope); err != nil {
		t.Fatalf("sum from the scoped resumed reference: %v", err)
	}
	if _, err := other.RetrieveLens(ctx, first, lensRequest()); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("a different session read a resumed cut it never received: %v", err)
	}
	initialPin, err := input.RetrieveLens(ctx, graph.CutRef{CutID: initial.Ref.CutID}, lensRequest())
	if err != nil || !reflect.DeepEqual(initialPin.Cut, initial.Ref) {
		t.Fatalf("resuming changed the digest-only capture pin: %v, got %s", err, initialPin.Cut.CutID)
	}
	fresh, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{})
	if err != nil || !reflect.DeepEqual(fresh.Ref, later) {
		t.Fatalf("resumed and freshly captured references disagree: %v, %s and %s", err, fresh.Ref.CutID, later.CutID)
	}
	filter.Assets[0] = first.NotIncluded[0].AssetID
	publishUnrelatedResumedSource(t, ctx, factory.started["consumer.one"].session)
	clock.set(baseTime.Add(graph.CutRetention))
	if _, err := input.RetrieveLens(ctx, first, lensRequest()); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("expired resumed cut: %v", err)
	}
	assertResumedLens(t, ctx, other, filtered.Commits[1].Ref, "29315")
	resync, err := input.Resume(ctx, driver.Cursor{}, driver.Filter{})
	if err != nil || !resync.Resync || len(resync.Commits) != 0 || resync.Cursor.Validate() != nil {
		t.Fatalf("expired intervening history: %v, %d commits, resync %v", err, len(resync.Commits), resync.Resync)
	}
}

func assertResumedLens(t *testing.T, ctx context.Context, input driver.SemanticInput, ref graph.CutRef, want string) {
	t.Helper()
	req := graph.LensRequest{
		Lens: "lens.thermal", Entry: graph.EntryPoint{Kind: graph.EntryResource, Resource: zoneResource},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 64,
	}
	lens, err := input.RetrieveLens(ctx, ref, req)
	if err != nil || !reflect.DeepEqual(lens.Cut, ref) || len(lens.Resources) == 0 {
		t.Fatalf("read of resumed cut %s: %v, got %s and %d resources", ref.CutID, err, lens.Cut.CutID, len(lens.Resources))
	}
	for _, fact := range lens.Facts {
		for _, candidate := range fact.Candidates {
			if coefficientOfValue(candidate.Value) == want {
				return
			}
		}
	}
	t.Fatalf("resumed cut %s lacked its historical coefficient %s", ref.CutID, want)
}

func publishUnrelatedResumedSource(t *testing.T, ctx context.Context, session driver.Session) {
	t.Helper()
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Abort(ctx)
	if err := tx.Stage(v1.PublicationBatch{SourceUpserts: []v1.SourceDescriptor{{
		ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
		RegistryEvidence: evidenceOf("resume-unrelated"), StartedAt: timePoint(baseTime), State: v1.SourceCurrent, Revision: "1",
	}}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
