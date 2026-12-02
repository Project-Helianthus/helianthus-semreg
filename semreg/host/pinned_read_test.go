package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func openOwnerHost(t *testing.T) (*Site, *synthFactory, *fixedClock) {
	t.Helper()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	cfg := Config{
		InstallationKey: "installation.pin", BridgeID: "bridge.pin", StateDir: t.TempDir(), Clock: clock, Calendar: ptr("UTC"),
		Instances: []InstanceConfig{{Kind: kindOwner, Instance: "owner.one", Enabled: true, Options: options(kindOwner)}},
	}
	return openStarted(t, cfg, factory), factory, clock
}

func publishOwnerCoefficient(t *testing.T, owner *ownerInstance, coefficient string) {
	t.Helper()
	ctx := context.Background()
	old := owner.current
	owner.current = v1.CandidateID("candidate:primary:published:" + coefficient)
	tx, err := owner.session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	batch := v1.PublicationBatch{
		FactUpserts:     []v1.FactCandidate{owner.fact(string(owner.current), "1", coefficient)},
		FactWithdrawals: []v1.CandidateID{old},
		ObservedAt:      timePoint(owner.f.clock.Now()),
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func hierarchyTraversal() graph.TraversalRequest {
	return graph.TraversalRequest{
		Entry: graph.EntryPoint{Kind: graph.EntryLensRoots}, Lens: "lens.installation_hierarchy",
		Direction: graph.DirectionBoth, Depth: 4, PageSize: 64,
	}
}

func TestPinnedGraphReadsRepeatTheUnpinnedPage(t *testing.T) {
	ctx := context.Background()
	site, _, _ := openOwnerHost(t)
	defer func() { _ = site.Close(ctx) }()
	api := site.Tree()

	listed, err := api.ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if listed.Page.CutID == "" || len(listed.Page.Resources) == 0 {
		t.Fatalf("unpinned listing = %+v", listed.Page)
	}
	pin := listed.Page.CutID
	again, err := api.ListResources(ctx, graph.ListRequest{CutID: &pin, PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, listed) {
		t.Fatalf("pinned listing = %+v, unpinned %+v", again.Page.CutID, listed.Page.CutID)
	}

	traversal := hierarchyTraversal()
	traversed, err := api.Traverse(ctx, traversal)
	if err != nil {
		t.Fatal(err)
	}
	if traversed.Page.CutID == "" {
		t.Fatal("unpinned traversal has no cut")
	}
	pin = traversed.Page.CutID
	traversal.CutID = &pin
	traversedAgain, err := api.Traverse(ctx, traversal)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(traversedAgain, traversed) {
		t.Fatalf("pinned traversal cut %s, unpinned %s", traversedAgain.Page.CutID, traversed.Page.CutID)
	}

	lens := lensRequest()
	lens.PageSize = 64
	retrieved, err := api.RetrieveLens(ctx, lens)
	if err != nil {
		t.Fatal(err)
	}
	if retrieved.Cut.CutID == "" || len(retrieved.Resources) == 0 {
		t.Fatalf("unpinned lens = %+v", retrieved.Cut)
	}
	pin = retrieved.Cut.CutID
	lens.CutID = &pin
	retrievedAgain, err := api.RetrieveLens(ctx, lens)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(retrievedAgain, retrieved) {
		t.Fatalf("pinned lens cut %s, unpinned %s", retrievedAgain.Cut.CutID, retrieved.Cut.CutID)
	}
}

func TestPinnedReadStaysOnTheEarlierCut(t *testing.T) {
	ctx := context.Background()
	site, factory, _ := openOwnerHost(t)
	defer func() { _ = site.Close(ctx) }()
	api := site.Tree()

	first, err := api.ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil || first.Page.CutID == "" {
		t.Fatalf("first listing %v", err)
	}
	opened, err := api.Capture(ctx, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opened.Close() }()

	owners := factory.ownerInstances()
	if len(owners) != 1 {
		t.Fatalf("owners = %d", len(owners))
	}
	publishOwnerCoefficient(t, owners[0], "29415")

	newer, err := api.ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if newer.Page.CutID == "" || newer.Page.CutID == first.Page.CutID || reflect.DeepEqual(newer, first) {
		t.Fatalf("newer listing cut %s, earlier %s", newer.Page.CutID, first.Page.CutID)
	}
	earlier := first.Page.CutID
	held, err := api.ListResources(ctx, graph.ListRequest{CutID: &earlier, PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(held, first) {
		t.Fatalf("pinned earlier cut %s, want %s", held.Page.CutID, first.Page.CutID)
	}

	named := newer.Page.CutID
	through, err := opened.ListResources(ctx, graph.ListRequest{CutID: &named, PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(through, newer) {
		t.Fatalf("open cut naming %s served %s", named, through.Page.CutID)
	}
	own, err := opened.ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if own.Page.CutID != first.Page.CutID || own.Page.CutID == through.Page.CutID {
		t.Fatalf("open cut's own page %s, named page %s", own.Page.CutID, through.Page.CutID)
	}
}

func TestPinnedReadConflictNamesTheRevision(t *testing.T) {
	ctx := context.Background()
	site, factory, clock := openOwnerHost(t)
	defer func() { _ = site.Close(ctx) }()
	api := site.Tree()

	first, err := api.ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil || first.Page.CutID == "" {
		t.Fatalf("first listing %v", err)
	}
	owners := factory.ownerInstances()
	if len(owners) != 1 {
		t.Fatalf("owners = %d", len(owners))
	}
	publishOwnerCoefficient(t, owners[0], "29415")
	demoted := clock.Now()
	newer, err := api.ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil || newer.Page.CutID == first.Page.CutID {
		t.Fatalf("newer cut %s err %v", newer.Page.CutID, err)
	}

	sum := sha256.Sum256([]byte("pinned read never served"))
	missing := v1.Digest("sha256:" + hex.EncodeToString(sum[:]))
	_, err = api.ListResources(ctx, graph.ListRequest{CutID: &missing, PageSize: 1})
	if v1.ErrorIdentifier(err) != v1.RevisionConflict || strings.Contains(err.Error(), "expired at") || !strings.Contains(err.Error(), string(missing)) {
		t.Fatalf("never served = %v", err)
	}

	clock.set(demoted.Add(graph.CutRetention))
	earlier := first.Page.CutID
	_, err = api.ListResources(ctx, graph.ListRequest{CutID: &earlier, PageSize: 1})
	if v1.ErrorIdentifier(err) != v1.RevisionConflict || !strings.Contains(err.Error(), string(earlier)) {
		t.Fatalf("expired pin = %v", err)
	}
}

func TestPinnedLensContinuationSurvivesALaterUnpinnedRead(t *testing.T) {
	ctx := context.Background()
	site, _, clock := openOwnerHost(t)
	defer func() { _ = site.Close(ctx) }()
	api := site.Tree()

	lens := lensRequest()
	lens.PageSize = 1
	first, err := api.RetrieveLens(ctx, lens)
	if err != nil || first.NextPage == nil || first.Cut.CutID == "" {
		t.Fatalf("first lens page %+v %v", first.Cut, err)
	}
	clock.set(clock.Now().Add(time.Second))
	if _, err := api.ListResources(ctx, graph.ListRequest{PageSize: 1}); err != nil {
		t.Fatal(err)
	}
	pin := first.Cut.CutID
	lens.CutID = &pin
	lens.PageToken = *first.NextPage
	second, err := api.RetrieveLens(ctx, lens)
	if err != nil || second.Cut.CutID != pin {
		t.Fatalf("continuation while %s is retained: %+v %v", pin, second.Cut, err)
	}
}

func TestPinnedLensContinuationUsesTheTokenFromTheLaterPage(t *testing.T) {
	ctx := context.Background()
	site, _, clock := openOwnerHost(t)
	defer func() { _ = site.Close(ctx) }()
	api := site.Tree()

	lens := lensRequest()
	lens.PageSize = 1
	first, err := api.RetrieveLens(ctx, lens)
	if err != nil || first.NextPage == nil || first.Cut.CutID == "" {
		t.Fatalf("first lens page %+v %v", first.Cut, err)
	}
	clock.set(clock.Now().Add(time.Second))
	fresh, err := api.RetrieveLens(ctx, lens)
	if err != nil || fresh.NextPage == nil || fresh.Cut.CutID != first.Cut.CutID {
		t.Fatalf("fresh lens page %+v %v", fresh.Cut, err)
	}
	pin := fresh.Cut.CutID
	lens.CutID = &pin
	lens.PageToken = *fresh.NextPage
	continued, err := api.RetrieveLens(ctx, lens)
	if err != nil || continued.Cut.CutID != pin {
		t.Fatalf("continuation of the fresh token: %+v %v", continued.Cut, err)
	}
	lens.PageToken = *first.NextPage
	held, err := api.RetrieveLens(ctx, lens)
	if err != nil || held.Cut.CutID != first.Cut.CutID {
		t.Fatalf("continuation of the first token: %+v %v", held.Cut, err)
	}
}

// TestHostSessionDigestOnlyReadsTheCapturedCut repeats the session rule
// through a driver session the host opened. A lens or sum that names only
// the captured cut id is that capture. The same calls with the full reference
// match it. A later cut id, and the unfiltered view when the session's
// capture is a different reference of the same digest, do not.
func TestHostSessionDigestOnlyReadsTheCapturedCut(t *testing.T) {
	ctx := context.Background()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	cfg := Config{
		InstallationKey: "installation.pin", BridgeID: "bridge.pin", StateDir: t.TempDir(), Clock: clock, Calendar: ptr("UTC"),
		Instances: []InstanceConfig{
			{Kind: kindOwner, Instance: "owner.one", Enabled: true, Options: options(kindOwner)},
			{Kind: kindConsumer, Instance: "consumer.one", Enabled: true, Options: options(kindConsumer)},
		},
	}
	site := openStarted(t, cfg, factory)
	defer func() { _ = site.Close(ctx) }()
	consumer := factory.started["consumer.one"]
	if consumer == nil || consumer.session == nil {
		t.Fatal("the consumer session was not opened")
	}
	input := consumer.session.SemanticInput()
	wide, err := input.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(wide.Ref.Members) == 0 {
		t.Fatal("the unfiltered capture has no member")
	}
	captured, err := input.Capture(ctx, driver.Filter{Assets: []v1.AssetID{wide.Ref.Members[0].AssetID}})
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == "" || len(captured.Ref.Members) == 0 || reflect.DeepEqual(captured.Ref, wide.Ref) {
		t.Fatalf("session capture %+v, unfiltered %+v", captured.Ref, wide.Ref)
	}
	request := lensRequest()
	byID, err := input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	if err != nil {
		t.Fatal(err)
	}
	byRef, err := input.RetrieveLens(ctx, captured.Ref, request)
	if err != nil || !reflect.DeepEqual(byID, byRef) {
		t.Fatalf("digest-only lens %+v, full reference %+v, %v", byID.Cut, byRef.Cut, err)
	}
	wideLens, err := input.RetrieveLens(ctx, wide.Ref, request)
	if err != nil {
		t.Fatal(err)
	}
	if captured.Ref.CutID == wide.Ref.CutID && !reflect.DeepEqual(captured.Ref, wide.Ref) && reflect.DeepEqual(byID, wideLens) {
		t.Fatal("digest-only lens returned the unfiltered view of the same digest")
	}
	resource := ""
	for _, item := range byRef.Resources {
		if item.Resource.ResourceID != "" {
			resource = string(item.Resource.ResourceID)
			break
		}
	}
	if resource == "" {
		t.Fatal("the session lens has no resource")
	}
	facts := thermalSetting(t)
	fact := v1.DefinitionRef{Pack: facts.op.Ref.Pack, ID: facts.op.Argument.ID, Version: facts.op.Ref.Version}
	scope := v1.ResourceID(resource)
	sumID, err := input.SumMembers(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request, fact, scope)
	if err != nil {
		t.Fatal(err)
	}
	sumRef, err := input.SumMembers(ctx, captured.Ref, request, fact, scope)
	if err != nil || !reflect.DeepEqual(sumID, sumRef) {
		t.Fatalf("digest-only sum %+v, full reference %+v, %v", sumID, sumRef, err)
	}
	owners := factory.ownerInstances()
	if len(owners) != 1 {
		t.Fatalf("owners = %d", len(owners))
	}
	publishOwnerCoefficient(t, owners[0], "29415")
	newer, err := site.Tree().ListResources(ctx, graph.ListRequest{PageSize: 64})
	if err != nil || newer.Page.CutID == "" || newer.Page.CutID == captured.Ref.CutID {
		t.Fatalf("newer cut %s err %v", newer.Page.CutID, err)
	}
	if _, err := input.RetrieveLens(ctx, graph.CutRef{CutID: newer.Page.CutID}, request); v1.ErrorIdentifier(err) != v1.DanglingReference {
		t.Fatalf("later cut id through the session = %v", err)
	}
	if _, err := input.SumMembers(ctx, graph.CutRef{CutID: newer.Page.CutID}, request, fact, scope); v1.ErrorIdentifier(err) != v1.DanglingReference {
		t.Fatalf("later cut sum through the session = %v", err)
	}
	held, err := input.RetrieveLens(ctx, graph.CutRef{CutID: captured.Ref.CutID}, request)
	if err != nil || !reflect.DeepEqual(held, byRef) {
		t.Fatalf("session pin after a later cut %+v %v", held.Cut, err)
	}
}
