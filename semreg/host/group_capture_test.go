package host

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestSiteCaptureGroupsKeepsCollidingAssetsSeparate(t *testing.T) {
	ctx := context.Background()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	cfg := Config{InstallationKey: "installation.groups", BridgeID: "bridge.groups", StateDir: t.TempDir(), Clock: clock, Calendar: ptr("UTC")}
	names := []driver.InstanceKey{"source.left", "source.right"}
	for _, name := range names {
		cfg.Instances = append(cfg.Instances, InstanceConfig{Kind: kindConsumer, Instance: name, Enabled: true, Options: options(kindConsumer)})
	}
	site := openStarted(t, cfg, factory)
	defer site.Close(ctx)

	shared := cutEquipment("shared")
	assets := make([]v1.AssetID, len(names))
	sessions := make([]driver.Session, len(names))
	probe := site.Tree().SemanticInput(driver.Filter{})
	for i, name := range names {
		sessions[i] = factory.started[string(name)].session
		marker := cutEquipment(string(name))
		publishCutResources(t, ctx, sessions[i], []v1.SourceDescriptor{{
			ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: evidenceOf(string(name)), StartedAt: timePoint(clock.Now()), State: v1.SourceCurrent, Revision: "1",
		}}, shared, marker)
		// Once both sides publish, the joint cut cannot identify either
		// member via its visible resources. The member vector still can.
		joint, err := probe.Capture(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range joint.Ref.Members {
			if member.AssetID != "asset:installation" && !slices.Contains(assets, member.AssetID) {
				assets[i] = member.AssetID
			}
		}
		if assets[i] == "" {
			t.Fatalf("no member for %s in %+v", name, joint.Ref)
		}
	}

	filters := []driver.Filter{{Assets: assets[:1]}, {Assets: assets[1:]}, {Assets: assets}}
	got, err := site.CaptureGroups(ctx, filters)
	if err != nil || len(got.Groups) != 3 {
		t.Fatalf("grouped capture = %+v, %v", got, err)
	}
	for i, group := range got.Groups[:2] {
		if group.Ref.Completeness != graph.CutComplete || len(group.Ref.Members) != 1 || len(group.Ref.NotIncluded) != 0 ||
			len(group.Findings) != 0 || len(group.Snapshots) != 1 || group.Snapshots[0].AssetID != assets[i] ||
			group.Ref.Members[0].SnapshotID != group.Snapshots[0].SnapshotID ||
			!slices.ContainsFunc(group.Snapshots[0].Resources, func(r v1.Resource) bool { return r.ResourceID == shared.ResourceID }) {
			t.Fatalf("group %d lost its asset or local resource: %+v", i, group)
		}
		if err := group.SemanticCut.Validate(); err != nil {
			t.Fatal(err)
		}
	}
	joint := got.Groups[2]
	if joint.Ref.Completeness != graph.CutPartial || len(joint.Snapshots) != 0 || len(joint.Ref.Members) != 2 || len(joint.Ref.NotIncluded) != 2 ||
		!slices.ContainsFunc(joint.Findings, func(f graph.CutFinding) bool { return f.Kind == graph.CutDuplicateIdentity }) {
		t.Fatalf("joint group lost its conflict evidence: %+v", joint)
	}
	for _, omission := range joint.Ref.NotIncluded {
		if omission.Reason != graph.NotIncludedExcluded {
			t.Fatalf("joint group omission = %+v", omission)
		}
	}
	single, err := probe.Capture(ctx, filters[2])
	if err != nil || !reflect.DeepEqual(single, joint.SemanticCut) {
		t.Fatalf("ordinary capture changed: %+v, %v", single, err)
	}

	scoped := site.Tree().SemanticInput(filters[0])
	denied, err := scoped.CaptureGroups(ctx, filters[:2])
	if v1.ErrorIdentifier(err) != v1.DanglingReference || len(denied.Groups) != 0 {
		t.Fatalf("mixed authorization = %+v, %v", denied, err)
	}
	repeatedAsset := driver.Filter{Assets: []v1.AssetID{assets[0], assets[0]}}
	read, err := scoped.CaptureGroups(ctx, []driver.Filter{{}, filters[0], repeatedAsset})
	if err != nil || len(read.Groups) != 3 || !reflect.DeepEqual(read.Groups[0], read.Groups[1]) ||
		!reflect.DeepEqual(read.Groups[0], read.Groups[2]) || !reflect.DeepEqual(read.Groups[0], got.Groups[0]) {
		t.Fatalf("empty scoped filter or duplicate changed the selection: %+v, %v", read, err)
	}
	ref := got.Groups[0].Ref
	read.Groups[0].Ref.Members[0].AssetID = "asset:edited"
	read.Groups[0].Snapshots[0].Resources[0].State = v1.ResourceRetired
	if !reflect.DeepEqual(read.Groups[1], got.Groups[0]) {
		t.Fatal("editing one group changed a duplicate result")
	}
	request := lensRequest()
	request.Entry = graph.EntryPoint{Kind: graph.EntryResource, Resource: shared.ResourceID}
	lens, err := scoped.RetrieveLens(ctx, ref, request)
	if err != nil || !reflect.DeepEqual(lens.Cut, ref) || len(lens.Resources) != 1 ||
		lens.Resources[0].AssetID != assets[0] || lens.Resources[0].Resource.ResourceID != shared.ResourceID ||
		lens.Resources[0].Resource.State != v1.ResourceCurrent {
		t.Fatalf("scoped group lens = %+v, %v", lens, err)
	}
	if _, err := scoped.RetrieveLens(ctx, got.Groups[1].Ref, request); v1.ErrorIdentifier(err) != v1.DanglingReference {
		t.Fatalf("scoped input read another group's cut: %v", err)
	}

	input := sessions[0].SemanticInput()
	capture, ok := input.(driver.GroupedSemanticInput)
	if !ok {
		t.Fatal("host session did not forward the optional capability")
	}
	forwarded, err := capture.CaptureGroups(ctx, filters[:2])
	if err != nil || !reflect.DeepEqual(forwarded.Groups, got.Groups[:2]) {
		t.Fatalf("session grouped capture = %+v, %v", forwarded, err)
	}
	for _, group := range forwarded.Groups {
		lens, err := input.RetrieveLens(ctx, group.Ref, request)
		if err != nil || !reflect.DeepEqual(lens.Cut, group.Ref) || len(lens.Resources) != 1 ||
			lens.Resources[0].AssetID != group.Snapshots[0].AssetID {
			t.Fatalf("session group lens = %+v, %v", lens, err)
		}
	}
}

func TestSiteCaptureGroupsRetainsEveryGroup(t *testing.T) {
	ctx := context.Background()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	cfg := Config{InstallationKey: "installation.groups", BridgeID: "bridge.groups", StateDir: t.TempDir(), Clock: clock, Calendar: ptr("UTC")}
	const groupCount = graph.MaxRetainedCuts + 2
	for i := 0; i < groupCount; i++ {
		name := driver.InstanceKey(fmt.Sprintf("source.group%d", i))
		cfg.Instances = append(cfg.Instances, InstanceConfig{Kind: kindConsumer, Instance: name, Enabled: true, Options: options(kindConsumer)})
	}
	site := openStarted(t, cfg, factory)
	defer site.Close(ctx)
	for _, instance := range cfg.Instances {
		name := string(instance.Instance)
		publishCutResources(t, ctx, factory.started[name].session, []v1.SourceDescriptor{{
			ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: evidenceOf(name), StartedAt: timePoint(clock.Now()), State: v1.SourceCurrent, Revision: "1",
		}}, cutEquipment(name))
	}
	input := factory.started[string(cfg.Instances[0].Instance)].session.SemanticInput()
	reader := site.Tree().SemanticInput(driver.Filter{})
	single, err := reader.Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	var filters []driver.Filter
	for _, member := range single.Ref.Members {
		if member.AssetID != "asset:installation" {
			filters = append(filters, driver.Filter{Assets: []v1.AssetID{member.AssetID}})
		}
	}
	if len(filters) != groupCount {
		t.Fatalf("got %d published groups, want %d", len(filters), groupCount)
	}
	clock.set(clock.Now().Add(time.Second))
	capture := input.(driver.GroupedSemanticInput)
	grouped, err := capture.CaptureGroups(ctx, filters)
	if err != nil || len(grouped.Groups) != groupCount {
		t.Fatalf("grouped capture returned %d groups, err %v", len(grouped.Groups), err)
	}
	checkLenses := func(label string, result driver.GroupedCapture) {
		t.Helper()
		for i, group := range result.Groups {
			if len(group.Snapshots) != 1 || len(group.Snapshots[0].Resources) != 1 {
				t.Fatalf("%s: group %d lost its snapshot or resource", label, i)
			}
			resource := group.Snapshots[0].Resources[0]
			request := lensRequest()
			request.Entry = graph.EntryPoint{Kind: graph.EntryResource, Resource: resource.ResourceID}
			lens, err := input.RetrieveLens(ctx, group.Ref, request)
			if err != nil || !reflect.DeepEqual(lens.Cut, group.Ref) || len(lens.Resources) != 1 ||
				lens.Resources[0].AssetID != filters[i].Assets[0] || lens.Resources[0].Resource.Revision != resource.Revision {
				t.Errorf("%s: group %d lens = %+v, %v", label, i, lens, err)
			}
		}
	}
	checkLenses("immediately after capture", grouped)
	ids := make(map[v1.Digest]bool)
	for _, group := range grouped.Groups {
		ids[group.Ref.CutID] = true
	}
	if len(ids) != groupCount {
		t.Fatalf("got %d distinct cuts, want %d", len(ids), groupCount)
	}
	request := lensRequest()
	request.Entry = graph.EntryPoint{Kind: graph.EntryResource, Resource: grouped.Groups[0].Snapshots[0].Resources[0].ResourceID}
	if lens, err := reader.RetrieveLens(ctx, single.Ref, request); err != nil || !reflect.DeepEqual(lens.Cut, single.Ref) {
		t.Fatalf("grouped capture displaced the other reader's cut: %+v, %v", lens.Cut, err)
	}
	clock.set(clock.Now().Add(time.Millisecond))
	for _, instance := range cfg.Instances {
		name := string(instance.Instance)
		resource := cutEquipment(name)
		if resource.ResourceID == request.Entry.Resource {
			continue
		}
		resource.Revision = "2"
		resource.Origin.Evidence = []v1.EvidenceRef{evidenceOf("updated " + name)}
		publishCutResources(t, ctx, factory.started[name].session, nil, resource)
	}
	later, err := capture.CaptureGroups(ctx, filters)
	if err != nil || len(later.Groups) != groupCount {
		t.Fatalf("second grouped capture returned %d groups, err %v", len(later.Groups), err)
	}
	if !reflect.DeepEqual(later.Groups[0].Ref, grouped.Groups[0].Ref) {
		t.Fatal("second capture changed the first group's reference")
	}
	for i, group := range later.Groups[1:] {
		if group.Ref.CutID == grouped.Groups[i+1].Ref.CutID {
			t.Fatalf("second capture kept group %d's old cut", i+1)
		}
	}
	checkLenses("earlier result after a second capture", grouped)
	checkLenses("second result", later)
	if _, err := reader.Capture(ctx, driver.Filter{}); err != nil {
		t.Fatal(err)
	}
	clock.set(clock.Now().Add(graph.CutRetention))
	for i, group := range grouped.Groups {
		if _, err := input.RetrieveLens(ctx, group.Ref, request); v1.ErrorIdentifier(err) != v1.RevisionConflict {
			t.Errorf("group %d lens after retention expired: %v", i, err)
		}
	}
}
