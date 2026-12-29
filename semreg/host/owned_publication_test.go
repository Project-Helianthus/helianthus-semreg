package host

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func hostedRecords(t *testing.T, asset v1.AssetID, source v1.SourceID, name string) v1.PublicationBatch {
	t.Helper()
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	resource, binding := v1.ResourceID("resource:"+name), v1.NativeBindingID("binding:"+name)
	evidence := []v1.EvidenceRef{evidenceOf("published " + name)}
	thermal := thermalSetting(t)
	key, definition, value := thermal.argument, thermal.op.Service, kelvin("29315")
	if name == "grid" {
		pack := v1.PackRef{ID: "helianthus.pack.infrastructure", Version: "1.0.0"}
		key = v1.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: "infrastructure.ac.frequency",
			Dimensions: []v1.Dimension{{ID: "infrastructure.dimension.grid_connection", Value: v1.Value{Kind: v1.ValueText, Text: &name}}}}
		definition = v1.DefinitionRef{Pack: pack, ID: "infrastructure.service.grid_connection", Version: "1.0.0"}
		value = v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: "5", Exponent10: 1}, Unit: "unit.hertz"}}
	}
	subject := string(resource)
	key.Dimensions[0].Value.Text = &subject
	kind, _ := catalog.ServiceSubjectKind(definition)
	class, _ := catalog.ResourceKindClass(kind)
	fixture := &ownerInstance{f: newSynthFactory(newFixedClock(baseTime)), binding: binding, facts: thermal}
	fact := fixture.fact("candidate:"+name, "1", "29315")
	fact.Key, fact.Value = key, &value
	fact.SourceEpochID, fact.DriverGeneration, fact.Origin.SourceEpochID = nil, nil, nil
	fact.Origin.SourceID = &source
	return v1.PublicationBatch{
		AssetID: asset, SourceID: source,
		SourceUpserts: []v1.SourceDescriptor{{
			SourceID: source, ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: evidence[0], StartedAt: timePoint(baseTime), State: v1.SourceCurrent, Revision: "1",
		}},
		ResourceUpserts: []v1.Resource{{
			ResourceID: resource, Kind: kind, State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: class, Basis: v1.AnchorOperatorSlot, Slot: &name, Evidence: evidence},
			Origin: v1.OriginRef{Kind: v1.OriginOperator, OriginID: v1.OriginID("origin:" + name), Evidence: evidence},
		}},
		BindingUpserts:      []v1.NativeBinding{{BindingID: binding, SourceID: source, NativeResource: evidence[0], State: v1.BindingCurrent, Revision: "1"}},
		IdentityLinkUpserts: []v1.IdentityLink{{BindingID: binding, Resource: &resource, State: v1.LinkQualified, Basis: evidence, Revision: "1"}},
		ServiceUpserts: []v1.ServiceInstance{{InstanceID: v1.ServiceInstanceID("service:" + name), Definition: definition,
			BindingID: binding, Resource: &resource, Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1"}},
		FactUpserts: []v1.FactCandidate{fact},
	}
}

func TestSiteOwnedCommitRejectsNonCurrentForeignService(t *testing.T) {
	ctx := context.Background()
	const heating, infrastructure v1.AssetID = "asset:heating", "asset:infrastructure"
	const source, peer v1.SourceID = "source:stored", "source:peer"
	site, err := Open(ctx, Config{
		InstallationKey: "installation.owned", BridgeID: "bridge.owned", StateDir: t.TempDir(), Clock: newFixedClock(baseTime),
		HostPublicationGrants: []HostPublicationGrant{
			{Source: source, Assets: []v1.AssetID{heating}}, {Source: peer, Assets: []v1.AssetID{infrastructure, heating}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(ctx) })
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	pub, err := site.OpenOwnedPublication(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := site.OpenOwnedPublication(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	accepted := hostedRecords(t, infrastructure, peer, "loop")
	withdrawn := hostedRecords(t, heating, source, "room")
	withdrawn.ServiceUpserts[0].InstanceID = accepted.ServiceUpserts[0].InstanceID
	withdrawn.ServiceUpserts[0].Availability = v1.AvailabilityWithdrawn
	withdrawn.FactUpserts = nil
	staged, err := pub.Stage(ctx, withdrawn)
	if err != nil {
		t.Fatalf("stage before owner publishes: %v", err)
	}
	if err := owner.Publish(ctx, accepted); err != nil {
		t.Fatal(err)
	}
	filter := driver.Filter{Assets: []v1.AssetID{heating, infrastructure}}
	capture := func() driver.SemanticCut {
		t.Helper()
		cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		return cut
	}
	before := capture()
	if err := pub.Publish(ctx, withdrawn); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("publish withdrawn foreign service: got %v, want duplicate_identity", err)
	}
	if _, err := pub.Stage(ctx, withdrawn); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Errorf("stage withdrawn foreign service: got %v, want duplicate_identity", err)
	}
	if err := staged.Commit(ctx); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Errorf("commit after owner publishes: got %v, want duplicate_identity", err)
	}
	if got := capture(); !reflect.DeepEqual(got, before) {
		t.Fatal("refusal changed the accepted cut")
	}

	value := kelvin("29415")
	accepted.FactUpserts[0].Value, accepted.FactUpserts[0].Revision = &value, "2"
	refresh := v1.PublicationBatch{AssetID: infrastructure, SourceID: peer,
		ServiceUpserts: accepted.ServiceUpserts, FactUpserts: accepted.FactUpserts}
	if err := owner.Publish(ctx, refresh); err != nil {
		t.Fatalf("owner refresh: %v", err)
	}
	assertOwnedPlacement(t, capture(), accepted)

	if err := owner.Publish(ctx, v1.PublicationBatch{AssetID: infrastructure, SourceID: peer,
		ServiceWithdrawals: []v1.ServiceInstanceID{accepted.ServiceUpserts[0].InstanceID},
		FactWithdrawals:    []v1.CandidateID{accepted.FactUpserts[0].CandidateID},
	}); err != nil {
		t.Fatalf("owner withdrawal: %v", err)
	}
	before = capture()
	if _, err := pub.Stage(ctx, withdrawn); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("stage against a foreign service tombstone: got %v, want duplicate_identity", err)
	}
	if got := capture(); !reflect.DeepEqual(got, before) {
		t.Fatal("refusal changed the accepted cut after withdrawal")
	}

	// A direct batch that restores a resource keeps the rule between homes for
	// its other records, also for a service of its own source.
	if err := pub.Publish(ctx, hostedRecords(t, heating, source, "room")); err != nil {
		t.Fatal(err)
	}
	if err := pub.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	grid := hostedRecords(t, infrastructure, peer, "grid")
	grid.SourceUpserts = nil
	if err := owner.Publish(ctx, grid); err != nil {
		t.Fatal(err)
	}
	restoration := successorRecords(t, heating, peer, "room", "3")
	colliding := successorRecords(t, heating, peer, "room", "3")
	colliding.ServiceUpserts[0].InstanceID = grid.ServiceUpserts[0].InstanceID
	colliding.ServiceUpserts[0].Availability = v1.AvailabilityWithdrawn
	before = capture()
	if err := owner.Publish(ctx, colliding); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("restoration with a service active in another home: got %v, want duplicate_identity", err)
	}
	if got := capture(); !reflect.DeepEqual(got, before) {
		t.Fatal("the refused restoration changed the accepted cut")
	}
	if err := owner.Publish(ctx, restoration); err != nil {
		t.Fatalf("restoration without the collision: %v", err)
	}
}

func TestSiteOwnedCommitMoveAndExchange(t *testing.T) {
	var ctx context.Context
	var cancel context.CancelFunc
	var phase string
	var phaseStarted time.Time
	started := time.Now()
	finishPhase := func() {
		cancel()
		t.Logf("%s took %v (%v since start)", phase, time.Since(phaseStarted), time.Since(started))
	}
	// Each phase keeps the original deadline. Durable writes and recovery
	// consume time independently, so a later phase starts with its own budget.
	startPhase := func(name string) {
		if cancel != nil {
			finishPhase()
		}
		phase, phaseStarted = name, time.Now()
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
	}
	startPhase("seed")
	defer finishPhase()
	const a, b v1.AssetID = "asset:heating", "asset:infrastructure"
	const source, peer v1.SourceID = "source:stored", "source:peer"
	cfg := Config{
		InstallationKey: "installation.owned", BridgeID: "bridge.owned", StateDir: t.TempDir(), Clock: newFixedClock(baseTime),
		HostPublicationGrants: []HostPublicationGrant{{Source: source, Assets: []v1.AssetID{a, b}}, {Source: peer, Assets: []v1.AssetID{a}}},
	}
	open := func() *Site {
		t.Helper()
		site, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = site.Close(context.Background()) })
		if err := site.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return site
	}
	site := open()
	pub, err := site.OpenOwnedPublication(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	left, loop, right := hostedRecords(t, a, source, "room"), hostedRecords(t, a, source, "loop"), hostedRecords(t, b, source, "grid")
	first, err := pub.Stage(ctx, combineOwnedBatches(left, loop), right)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	other, err := site.OpenOwnedPublication(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	independent := hostedRecords(t, a, peer, "peer")
	if err := other.Publish(ctx, independent); err != nil {
		t.Fatal(err)
	}
	filter := driver.Filter{Assets: []v1.AssetID{a, b}}
	capture := func(site *Site) driver.SemanticCut {
		t.Helper()
		got, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	cursor := func() driver.Cursor {
		t.Helper()
		cut, err := site.Cut(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer cut.Close()
		return cut.Tree().Cursor().Semantic
	}
	check := func(cut driver.SemanticCut, batches ...v1.PublicationBatch) {
		t.Helper()
		if len(cut.Snapshots) != 2 {
			t.Fatalf("capture lost a home: %v", cut.Ref)
		}
		assertOwnedPlacement(t, cut, append(batches, independent)...)
	}
	before := capture(site)
	beforeCursor := cursor()
	check(before, left, loop, right)
	startPhase("move")
	// Each native binding belongs to a home. A move withdraws the old
	// service, link and observation and supplies the destination path for
	// the same resource, service and candidate IDs.
	roomInB := ownedArrival(t, b, source, "room")
	roomOut := ownedDeparture(left)
	withdrawnService := left.ServiceUpserts[0]
	withdrawnService.Availability, withdrawnService.Revision = v1.AvailabilityWithdrawn, "2"
	roomOut.ServiceUpserts, roomOut.ServiceWithdrawals = []v1.ServiceInstance{withdrawnService}, nil
	if _, err := pub.Stage(ctx, roomInB); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
		t.Fatalf("move without departure: %v", err)
	}
	if got := capture(site); !reflect.DeepEqual(got, before) {
		t.Fatal("refused move changed the cut")
	}
	move, err := pub.Stage(ctx, roomInB, roomOut)
	if err != nil {
		t.Fatal(err)
	}
	check(capture(site), left, loop, right)
	if err := move.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	moved := capture(site)
	movedCursor := cursor()
	check(moved, roomInB, loop, right)
	startPhase("move replay")
	assertOwnedReplay(t, ctx, site, filter, beforeCursor, movedCursor, moved)
	check(before, left, loop, right)

	startPhase("refresh")
	updated := roomInB.FactUpserts[0]
	value := kelvin("29415")
	updated.Value, updated.Revision = &value, "3"
	refresh := v1.PublicationBatch{AssetID: b, SourceID: source,
		ServiceUpserts: roomInB.ServiceUpserts, FactUpserts: []v1.FactCandidate{updated}}
	if err := pub.Publish(ctx, refresh); err != nil {
		t.Fatalf("publish moved service and updated observation: %v", err)
	}
	roomInB.FactUpserts = refresh.FactUpserts
	moved = capture(site)
	refreshedCursor := cursor()
	check(moved, roomInB, loop, right)
	startPhase("refresh replay")
	assertOwnedReplay(t, ctx, site, filter, movedCursor, refreshedCursor, moved)
	movedCursor = refreshedCursor

	startPhase("exchange")
	loopInB, gridInA := ownedArrival(t, b, source, "loop"), ownedArrival(t, a, source, "grid")
	loopOut, gridOut := ownedDeparture(loop), ownedDeparture(right)
	bad := combineOwnedBatches(gridOut, loopInB)
	bad.FactWithdrawals = nil
	if _, err := pub.Stage(ctx, combineOwnedBatches(loopOut, gridInA), bad); v1.ErrorIdentifier(err) != v1.DanglingReference {
		t.Fatalf("exchange with a dangling observation: %v", err)
	}
	if got := capture(site); !reflect.DeepEqual(got, moved) {
		t.Fatal("refused exchange changed the cut")
	}
	exchange, err := pub.Stage(ctx, combineOwnedBatches(loopOut, gridInA), combineOwnedBatches(gridOut, loopInB))
	if err != nil {
		t.Fatal(err)
	}
	if err := exchange.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	exchanged := capture(site)
	check(exchanged, roomInB, loopInB, gridInA)
	startPhase("exchange replay")
	assertOwnedReplay(t, ctx, site, filter, movedCursor, cursor(), exchanged)
	check(moved, roomInB, loop, right)

	// Reopen with the exchange still in the journal tail and after later
	// ordinary writes have compacted it.
	for _, compacted := range []bool{false, true} {
		if compacted {
			startPhase("compact")
			pub, err = site.OpenOwnedPublication(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 4; i++ {
				if err := pub.Publish(ctx, v1.PublicationBatch{AssetID: a, SourceID: source}); err != nil {
					t.Fatal(err)
				}
			}
			exchanged = capture(site)
			startPhase("restart from compacted state")
		} else {
			startPhase("restart from journal tail")
		}
		if err := site.Close(ctx); err != nil {
			t.Fatal(err)
		}
		site = open()
		got := capture(site)
		check(got, roomInB, loopInB, gridInA)
		if !reflect.DeepEqual(got.Ref.Members, exchanged.Ref.Members) || !reflect.DeepEqual(got.Snapshots, exchanged.Snapshots) {
			t.Fatalf("restart changed publication members after compaction=%t", compacted)
		}
	}
}

func combineOwnedBatches(a, b v1.PublicationBatch) v1.PublicationBatch {
	a.ResourceUpserts = append(slices.Clone(a.ResourceUpserts), b.ResourceUpserts...)
	slices.SortFunc(a.ResourceUpserts, func(a, b v1.Resource) int { return strings.Compare(string(a.ResourceID), string(b.ResourceID)) })
	a.BindingUpserts = append(slices.Clone(a.BindingUpserts), b.BindingUpserts...)
	slices.SortFunc(a.BindingUpserts, func(a, b v1.NativeBinding) int { return strings.Compare(string(a.BindingID), string(b.BindingID)) })
	a.IdentityLinkUpserts = append(slices.Clone(a.IdentityLinkUpserts), b.IdentityLinkUpserts...)
	slices.SortFunc(a.IdentityLinkUpserts, func(a, b v1.IdentityLink) int { return strings.Compare(string(a.BindingID), string(b.BindingID)) })
	a.ServiceUpserts = append(slices.Clone(a.ServiceUpserts), b.ServiceUpserts...)
	slices.SortFunc(a.ServiceUpserts, func(a, b v1.ServiceInstance) int { return strings.Compare(string(a.InstanceID), string(b.InstanceID)) })
	a.FactUpserts = append(slices.Clone(a.FactUpserts), b.FactUpserts...)
	slices.SortFunc(a.FactUpserts, func(a, b v1.FactCandidate) int { return strings.Compare(string(a.CandidateID), string(b.CandidateID)) })
	return a
}

func ownedArrival(t *testing.T, asset v1.AssetID, source v1.SourceID, name string) v1.PublicationBatch {
	t.Helper()
	batch := hostedRecords(t, asset, source, name)
	batch.SourceUpserts = nil
	binding := batch.BindingUpserts[0].BindingID + ":moved"
	batch.BindingUpserts[0].BindingID = binding
	batch.IdentityLinkUpserts[0].BindingID = binding
	batch.ServiceUpserts[0].BindingID = binding
	batch.FactUpserts[0].BindingID = &binding
	batch.FactUpserts[0].Origin.BindingID = &binding
	batch.FactUpserts[0].Revision = "2"
	return batch
}

func ownedDeparture(batch v1.PublicationBatch) v1.PublicationBatch {
	resource, link := batch.ResourceUpserts[0], batch.IdentityLinkUpserts[0]
	resource.State, resource.Revision = v1.ResourceWithdrawn, "2"
	link.State, link.Revision = v1.LinkWithdrawn, "2"
	return v1.PublicationBatch{
		AssetID: batch.AssetID, SourceID: batch.SourceID, ResourceUpserts: []v1.Resource{resource},
		IdentityLinkUpserts: []v1.IdentityLink{link}, ServiceWithdrawals: []v1.ServiceInstanceID{batch.ServiceUpserts[0].InstanceID},
		FactWithdrawals: []v1.CandidateID{batch.FactUpserts[0].CandidateID},
	}
}

func assertOwnedPlacement(t *testing.T, cut driver.SemanticCut, batches ...v1.PublicationBatch) {
	t.Helper()
	for _, batch := range batches {
		wantResource, wantService, wantFact := batch.ResourceUpserts[0], batch.ServiceUpserts[0], batch.FactUpserts[0]
		resources, services, facts := 0, 0, 0
		for _, snap := range cut.Snapshots {
			for _, r := range snap.Resources {
				if r.ResourceID == wantResource.ResourceID && r.State == v1.ResourceCurrent {
					resources++
					if snap.AssetID != batch.AssetID || !reflect.DeepEqual(r, wantResource) {
						t.Fatalf("wrong resource for %s", wantResource.ResourceID)
					}
				}
			}
			for _, service := range snap.Services {
				if service.InstanceID == wantService.InstanceID && service.Availability != v1.AvailabilityWithdrawn {
					services++
					if snap.AssetID != batch.AssetID || service.BindingID != wantService.BindingID || !reflect.DeepEqual(service.Resource, wantService.Resource) {
						t.Fatalf("wrong service for %s", wantService.InstanceID)
					}
				}
			}
			for _, envelope := range snap.Facts {
				for _, fact := range envelope.Candidates {
					if fact.CandidateID == wantFact.CandidateID {
						facts++
						if snap.AssetID != batch.AssetID || !reflect.DeepEqual(fact.Value, wantFact.Value) ||
							!reflect.DeepEqual(fact.Evidence, wantFact.Evidence) || !reflect.DeepEqual(fact.Key, wantFact.Key) ||
							!reflect.DeepEqual(fact.BindingID, wantFact.BindingID) ||
							fact.Revision != wantFact.Revision || fact.Origin.SourceID == nil || *fact.Origin.SourceID != batch.SourceID {
							t.Fatalf("wrong observation for %s", wantFact.CandidateID)
						}
					}
				}
			}
		}
		if resources != 1 || services != 1 || facts != 1 {
			t.Fatalf("%s appeared %d/%d/%d times as resource/service/fact", wantResource.ResourceID, resources, services, facts)
		}
	}
}

func assertOwnedReplay(t *testing.T, ctx context.Context, site *Site, filter driver.Filter, before, after driver.Cursor, cut driver.SemanticCut) {
	t.Helper()
	out, err := site.Tree().SemanticInput(driver.Filter{}).Resume(ctx, before, filter)
	if err != nil || out.Resync || len(out.Commits) != 1 || out.Cursor != after ||
		!reflect.DeepEqual(out.Commits[0].Snapshots, cut.Snapshots) {
		t.Fatalf("replay did not produce exactly one committed cut: %v, %v", out.Cursor, err)
	}
}

func TestSiteOwnedPublicationPreservesPublicIdentity(t *testing.T) {
	ctx := context.Background()
	const source v1.SourceID = "source:stored"
	homes := []v1.AssetID{"asset:heating", "asset:infrastructure"}
	cfg := Config{InstallationKey: "installation.owned", BridgeID: "bridge.owned", StateDir: t.TempDir(), Clock: newFixedClock(baseTime),
		HostPublicationGrants: []HostPublicationGrant{{Source: source, Assets: homes}},
	}
	open := func() *Site {
		t.Helper()
		site, err := Open(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = site.Close(ctx) })
		if err := site.Start(ctx); err != nil {
			t.Fatal(err)
		}
		return site
	}
	site := open()
	pub, err := site.OpenOwnedPublication(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	batches := []v1.PublicationBatch{
		hostedRecords(t, homes[0], source, "room"),
		hostedRecords(t, homes[1], source, "grid"),
	}
	for _, batch := range batches {
		if err := pub.Publish(ctx, batch); err != nil {
			t.Fatalf("publish %s: %v", batch.AssetID, err)
		}
	}
	capture := func(site *Site) driver.SemanticCut {
		t.Helper()
		hostCut, err := site.Cut(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer hostCut.Close()
		cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(hostCut.Ref(), cut.Ref) {
			t.Fatal("host and semantic input served different cuts")
		}
		for _, batch := range batches {
			matches := 0
			for _, snap := range cut.Snapshots {
				if snap.AssetID != batch.AssetID {
					continue
				}
				matches++
				assertHostedIdentities(t, snap, batch)
			}
			if matches != 1 {
				t.Fatalf("asset %s appeared %d times", batch.AssetID, matches)
			}
			resources, err := hostCut.Tree().ListResources(ctx, graph.ListRequest{Kind: &batch.ResourceUpserts[0].Kind, PageSize: 64})
			if err != nil {
				t.Fatal(err)
			}
			matches = 0
			for _, item := range resources.Page.Resources {
				if item.ResourceID == batch.ResourceUpserts[0].ResourceID {
					matches++
				}
			}
			if matches != 1 {
				t.Fatalf("resource %s appeared %d times in host listing", batch.ResourceUpserts[0].ResourceID, matches)
			}
		}
		return cut
	}
	beforeFaults := capture(site).Ref
	for _, tc := range []struct {
		name   string
		mutate func(*v1.PublicationBatch)
	}{
		{"binding", func(b *v1.PublicationBatch) {
			b.BindingUpserts[0].BindingID = batches[0].BindingUpserts[0].BindingID
		}},
		{"service", func(b *v1.PublicationBatch) {
			b.ServiceUpserts[0].InstanceID = batches[0].ServiceUpserts[0].InstanceID
		}},
		{"candidate", func(b *v1.PublicationBatch) {
			b.FactUpserts[0].CandidateID = batches[0].FactUpserts[0].CandidateID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batch := hostedRecords(t, homes[1], source, "grid")
			tc.mutate(&batch)
			if err := pub.Publish(ctx, batch); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
				t.Fatalf("cross-home identity collision: %v", err)
			}
			if !reflect.DeepEqual(beforeFaults, capture(site).Ref) {
				t.Fatal("refusal changed the actual host cut")
			}
		})
	}
	// Fold both homes through the durable recovery path before reopening.
	for _, batch := range []v1.PublicationBatch{batches[0], batches[1], batches[0], batches[1]} {
		if err := pub.Publish(ctx, v1.PublicationBatch{AssetID: batch.AssetID, SourceID: source}); err != nil {
			t.Fatal(err)
		}
	}
	before := capture(site)
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	site = open()
	after := capture(site)
	for _, original := range before.Snapshots {
		for _, restored := range after.Snapshots {
			if original.AssetID == restored.AssetID && original.AssetID != "asset:installation" && original.SnapshotID != restored.SnapshotID {
				t.Fatalf("reopening changed committed snapshot for %s", original.AssetID)
			}
		}
	}
	pub, err = site.OpenOwnedPublication(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := pub.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
	cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{Assets: homes})
	if err != nil || len(cut.Snapshots) != 2 {
		t.Fatalf("withdrawal cut = %d members, %v", len(cut.Snapshots), err)
	}
	for _, snapshot := range cut.Snapshots {
		if len(snapshot.Facts) != 0 || len(snapshot.Resources) != 1 || snapshot.Resources[0].State != v1.ResourceWithdrawn ||
			len(snapshot.Bindings) != 1 || snapshot.Bindings[0].State != v1.BindingRetired ||
			len(snapshot.Services) != 1 || snapshot.Services[0].Availability != v1.AvailabilityWithdrawn {
			t.Fatalf("current records survived source withdrawal on %s", snapshot.AssetID)
		}
	}
}

func assertHostedIdentities(t *testing.T, snapshot v1.Snapshot, batch v1.PublicationBatch) {
	t.Helper()
	if len(snapshot.Resources) != 1 || len(snapshot.Bindings) != 1 || len(snapshot.Sources) != 1 ||
		len(snapshot.Services) != 1 || len(snapshot.Facts) != 1 || len(snapshot.Facts[0].Candidates) != 1 || len(snapshot.IdentityLinks) != 1 {
		t.Fatalf("missing or duplicate record on %s", snapshot.AssetID)
	}
	resource, binding, source, service := snapshot.Resources[0], snapshot.Bindings[0], snapshot.Sources[0], snapshot.Services[0]
	fact, link := snapshot.Facts[0].Candidates[0], snapshot.IdentityLinks[0]
	if !reflect.DeepEqual(resource, batch.ResourceUpserts[0]) || binding.BindingID != batch.BindingUpserts[0].BindingID ||
		binding.AssetID != batch.AssetID || binding.SourceID != batch.SourceID || binding.SourceEpochID != source.SourceEpochID ||
		source.SourceID != batch.SourceID || service.InstanceID != batch.ServiceUpserts[0].InstanceID || service.BindingID != binding.BindingID ||
		service.Resource == nil || *service.Resource != resource.ResourceID || fact.CandidateID != batch.FactUpserts[0].CandidateID ||
		fact.Origin.SourceID == nil || *fact.Origin.SourceID != source.SourceID || fact.BindingID == nil || *fact.BindingID != binding.BindingID ||
		fact.Origin.SourceEpochID == nil || *fact.Origin.SourceEpochID != source.SourceEpochID ||
		!reflect.DeepEqual(fact.Evidence, batch.FactUpserts[0].Evidence) || !reflect.DeepEqual(fact.Value, batch.FactUpserts[0].Value) ||
		link.BindingID != binding.BindingID || link.Resource == nil || *link.Resource != resource.ResourceID {
		t.Fatalf("public identity, lineage or value changed on %s", snapshot.AssetID)
	}
}

func TestSiteOwnedPublicationGrantsAreTypedOnly(t *testing.T) {
	var cfg Config
	if err := json.Unmarshal([]byte(`{"HostPublicationGrants":[{"Source":"source:wire","Assets":["asset:wire"]}]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.HostPublicationGrants) != 0 {
		t.Fatal("wire configuration installed host publication authority")
	}
}

func TestSiteOwnedPublicationAfterStartupRecoveryError(t *testing.T) {
	const source v1.SourceID = "source:stored"
	const asset v1.AssetID = "asset:heating"
	grant := HostPublicationGrant{Source: source, Assets: []v1.AssetID{asset}}
	affected := life.Ref{Driver: kindPlain, Instance: "plain.affected"}
	cause := errors.New("synthetic application state unreadable")

	t.Run("scoped", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cfg, f := startupRecoveryConfig(t, affected.Instance, "plain.peer")
		cfg.HostPublicationGrants = []HostPublicationGrant{grant}
		cfg.RestoreBeforeStart = func(context.Context) ([]life.Ref, error) {
			return []life.Ref{affected}, cause
		}
		site := openStartupRecovery(t, ctx, cfg, f)
		if err := site.Start(ctx); !errors.Is(err, cause) || !ownerScoped(err) {
			t.Fatalf("Start = %v, want scoped recovery error", err)
		}
		if err := site.WaitInitial(ctx); err != nil {
			t.Fatal(err)
		}
		peer, err := site.Snapshot(life.Ref{Driver: kindPlain, Instance: "plain.peer"})
		if err != nil || peer.ObservedState != life.ObservedRunning {
			t.Fatalf("peer status = %+v, %v", peer, err)
		}
		pub, err := site.OpenOwnedPublication(ctx, source)
		if err != nil {
			t.Fatalf("open owned publication after scoped error: %v", err)
		}
		if err := pub.Publish(ctx, hostedRecords(t, asset, source, "room")); err != nil {
			t.Fatalf("publish after scoped error: %v", err)
		}
	})

	t.Run("fatal", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cfg, f := startupRecoveryConfig(t, affected.Instance)
		cfg.HostPublicationGrants = []HostPublicationGrant{grant}
		cfg.RestoreBeforeStart = func(context.Context) ([]life.Ref, error) {
			cancel()
			return []life.Ref{affected}, cause
		}
		site := openStartupRecovery(t, ctx, cfg, f)
		if err := site.Start(ctx); !errors.Is(err, context.Canceled) || !errors.Is(err, cause) || ownerScoped(err) {
			t.Fatalf("Start = %v, want fatal recovery error", err)
		}
		if _, err := site.OpenOwnedPublication(context.Background(), source); !errors.Is(err, life.ErrServiceState) {
			t.Fatalf("open owned publication after fatal error = %v, want service state error", err)
		}
	})
}

func TestSiteOwnedCommitRefusal(t *testing.T) {
	ctx := context.Background()
	const asset v1.AssetID = "asset:heating"
	const source v1.SourceID = "source:stored"
	const other v1.SourceID = "source:other"
	site, err := Open(ctx, Config{
		InstallationKey: "installation.owned", BridgeID: "bridge.owned", StateDir: t.TempDir(), Clock: newFixedClock(baseTime),
		HostPublicationGrants: []HostPublicationGrant{{Source: source, Assets: []v1.AssetID{asset}}, {Source: other, Assets: []v1.AssetID{asset}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(ctx) })
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	pub, err := site.OpenOwnedPublication(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	capture := func() (graph.CutRef, driver.SemanticCut, driver.Cursor) {
		t.Helper()
		cut, err := site.Cut(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer cut.Close()
		snapshot, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{Assets: []v1.AssetID{asset}})
		if err != nil {
			t.Fatal(err)
		}
		return cut.Ref(), snapshot, cut.Tree().Cursor().Semantic
	}
	beforeRef, before, beforeCursor := capture()
	assertCurrent := func(ref graph.CutRef, current driver.SemanticCut, cursor driver.Cursor) {
		t.Helper()
		gotRef, got, gotCursor := capture()
		if !reflect.DeepEqual(gotRef, ref) || !reflect.DeepEqual(got, current) || gotCursor != cursor {
			t.Fatal("refusal changed the accepted cut or cursor")
		}
	}
	first := hostedRecords(t, asset, source, "room")
	invalid := hostedRecords(t, asset, source, "room")
	invalid.FactUpserts[0].Key.FactID = "thermal.missing"
	if _, err := pub.Stage(ctx, invalid); err == nil {
		t.Fatal("accepted invalid first observation")
	}
	assertCurrent(beforeRef, before, beforeCursor)
	staged, err := pub.Stage(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	assertHostedIdentities(t, staged.Snapshots()[0], first)
	assertCurrent(beforeRef, before, beforeCursor)

	// The application rejects the preview. It calls Commit only for a preview
	// it accepts, so this first subject can still be claimed by another source.
	peer, err := site.OpenOwnedPublication(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	accepted := hostedRecords(t, asset, other, "room")
	write, err := peer.Stage(ctx, accepted)
	if err != nil {
		t.Fatal(err)
	}
	if err := write.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := staged.Commit(ctx); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("outdated first preview committed: %v", err)
	}

	currentRef, current, currentCursor := capture()
	assertHostedIdentities(t, current.Snapshots[0], accepted)
	update := hostedRecords(t, asset, other, "room")
	update.FactUpserts[0].Revision = "2"
	next := kelvin("29415")
	update.FactUpserts[0].Value = &next
	update.SourceUpserts = nil
	update.ResourceUpserts, update.BindingUpserts = nil, nil
	update.IdentityLinkUpserts, update.ServiceUpserts = nil, nil
	write, err = peer.Stage(ctx, update)
	if err != nil {
		t.Fatal(err)
	}
	if preview := write.Snapshots(); reflect.DeepEqual(preview[0].Facts, current.Snapshots[0].Facts) {
		t.Fatal("staging did not validate the proposed observation")
	}
	assertCurrent(currentRef, current, currentCursor)

	extra := hostedRecords(t, asset, other, "extra")
	extra.SourceUpserts = nil
	bad := hostedRecords(t, asset, other, "extra")
	bad.SourceUpserts = nil
	bad.BindingUpserts[0].SourceID = source
	if _, err := peer.Stage(ctx, bad); v1.ErrorIdentifier(err) != v1.InvalidValue {
		t.Fatalf("extra binding with a foreign source: %v", err)
	}
	assertCurrent(currentRef, current, currentCursor)
	write, err = peer.Stage(ctx, extra)
	if err != nil {
		t.Fatal(err)
	}
	if len(write.Snapshots()[0].Bindings) != 2 {
		t.Fatal("preview omitted an extra binding")
	}
	assertCurrent(currentRef, current, currentCursor)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := write.Commit(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled extra binding: %v", err)
	}
	assertCurrent(currentRef, current, currentCursor)
}

// successorRecords is the subject of hostedRecords as another source publishes
// it: the same resource, and the source's own binding, service and candidate.
func successorRecords(t *testing.T, asset v1.AssetID, source v1.SourceID, name string, revision v1.Uint64) v1.PublicationBatch {
	t.Helper()
	batch := hostedRecords(t, asset, source, name)
	binding := batch.BindingUpserts[0].BindingID + ":successor"
	batch.ResourceUpserts[0].Revision = revision
	batch.BindingUpserts[0].BindingID, batch.IdentityLinkUpserts[0].BindingID = binding, binding
	batch.ServiceUpserts[0].BindingID, batch.ServiceUpserts[0].InstanceID = binding, batch.ServiceUpserts[0].InstanceID+":successor"
	fact := &batch.FactUpserts[0]
	fact.CandidateID, fact.BindingID, fact.Origin.BindingID = fact.CandidateID+":successor", &binding, &binding
	return batch
}

func TestSiteOwnedSuccessorAfterRestart(t *testing.T) {
	const asset v1.AssetID = "asset:heating"
	const earlier, successor v1.SourceID = "source:plant.a", "source:plant.b"
	for _, staged := range []bool{false, true} {
		name := "publish"
		if staged {
			name = "stage"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cfg := Config{InstallationKey: "installation.owned", BridgeID: "bridge.owned", StateDir: t.TempDir(), Clock: newFixedClock(baseTime)}
			open := func(sources ...v1.SourceID) *Site {
				t.Helper()
				cfg.HostPublicationGrants = nil
				for _, source := range sources {
					cfg.HostPublicationGrants = append(cfg.HostPublicationGrants, HostPublicationGrant{Source: source, Assets: []v1.AssetID{asset}})
				}
				site, err := Open(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = site.Close(ctx) })
				if err := site.Start(ctx); err != nil {
					t.Fatal(err)
				}
				return site
			}
			send := func(site *Site, source v1.SourceID, batch v1.PublicationBatch) error {
				t.Helper()
				pub, err := site.OpenOwnedPublication(ctx, source)
				if err != nil {
					t.Fatal(err)
				}
				if !staged {
					return pub.Publish(ctx, batch)
				}
				commit, err := pub.Stage(ctx, batch)
				if err != nil {
					return err
				}
				return commit.Commit(ctx)
			}
			capture := func(site *Site) driver.SemanticCut {
				t.Helper()
				cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{Assets: []v1.AssetID{asset}})
				if err != nil {
					t.Fatal(err)
				}
				return cut
			}

			site := open(earlier)
			first := hostedRecords(t, asset, earlier, "room")
			if err := send(site, earlier, first); err != nil {
				t.Fatal(err)
			}
			if err := site.Close(ctx); err != nil {
				t.Fatal(err)
			}

			// The host now has another source identity. The restart did not
			// withdraw the earlier one, so the host completes that first.
			site = open(earlier, successor)
			if err := send(site, successor, successorRecords(t, asset, successor, "room", "2")); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
				t.Fatalf("takeover from an active source: %v", err)
			}
			pub, err := site.OpenOwnedPublication(ctx, earlier)
			if err != nil {
				t.Fatal(err)
			}
			if err := pub.Withdraw(ctx); err != nil {
				t.Fatal(err)
			}
			second := successorRecords(t, asset, successor, "room", "3")
			if err := send(site, successor, second); err != nil {
				t.Fatalf("publish the withdrawn subject under the new source: %v", err)
			}
			for range 2 {
				cut := capture(site)
				assertOwnedPlacement(t, cut, second)
				facts := 0
				for _, envelope := range cut.Snapshots[0].Facts {
					facts += len(envelope.Candidates)
				}
				if facts != 1 || len(cut.Snapshots[0].Resources) != 1 || second.ResourceUpserts[0].ResourceID != first.ResourceUpserts[0].ResourceID {
					t.Fatalf("%d current values and %d resources", facts, len(cut.Snapshots[0].Resources))
				}
				if err := send(site, earlier, v1.PublicationBatch{AssetID: asset, SourceID: earlier,
					SourceUpserts: first.SourceUpserts, ResourceUpserts: successorRecords(t, asset, earlier, "room", "4").ResourceUpserts,
				}); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
					t.Fatalf("the earlier source took the subject back: %v", err)
				}
				if got := capture(site); !reflect.DeepEqual(got, cut) {
					t.Fatal("the refusal changed the cut")
				}
				if err := site.Close(ctx); err != nil {
					t.Fatal(err)
				}
				site = open(earlier, successor)
			}
		})
	}
}
