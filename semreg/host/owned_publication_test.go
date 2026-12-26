package host

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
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
