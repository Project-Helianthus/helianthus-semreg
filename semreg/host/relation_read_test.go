package host

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestSiteRelationReadAcrossAssetsBeyondCaptureLimit(t *testing.T) {
	ctx := context.Background()
	const localAsset, remoteAsset v1.AssetID = "asset:local", "asset:remote"
	const backgroundSource v1.SourceID = "source:background"
	factory := &relationFactory{sessions: map[string]driver.Session{}}
	clock := newFixedClock(baseTime)
	cfg := Config{InstallationKey: "installation.relation-read", BridgeID: "bridge.relation-read", StateDir: t.TempDir(), Clock: clock}
	cfg.Instances = []InstanceConfig{
		{Kind: relationPeerKind, Instance: "local", AssetID: localAsset, Enabled: true},
		{Kind: relationPeerKind, Instance: "remote", AssetID: remoteAsset, Enabled: true},
	}
	backgroundAssets := make([]v1.AssetID, graph.MaxCutMembers-1)
	for i := range backgroundAssets {
		backgroundAssets[i] = v1.AssetID(fmt.Sprintf("asset:other%d", i))
	}
	cfg.HostPublicationGrants = []HostPublicationGrant{{Source: backgroundSource, Assets: backgroundAssets}}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	site, err := Open(ctx, cfg, factory)
	must(err)
	defer site.Close(ctx)
	must(site.Start(ctx))
	must(site.WaitInitial(ctx))

	sessionFor := func(name driver.InstanceKey) driver.Session {
		t.Helper()
		status, err := site.Snapshot(life.Ref{Driver: relationPeerKind, Instance: name})
		must(err)
		factory.mu.Lock()
		session := factory.sessions[string(name)]
		factory.mu.Unlock()
		if status.ObservedState != life.ObservedRunning || session == nil {
			t.Fatalf("%s startup: state %s, reason %s, session present %t", name, status.ObservedState, status.Reason, session != nil)
		}
		return session
	}
	local, remote := sessionFor("local"), sessionFor("remote")
	zone := hostedRecords(t, remoteAsset, "source:unused", "remote").ResourceUpserts[0]
	detector := cutEquipment("local")
	detector.Kind = "resource.detector"
	source := v1.SourceDescriptor{ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
		RegistryEvidence: evidenceOf("relation source"), StartedAt: timePoint(clock.Now()), State: v1.SourceCurrent, Revision: "1"}
	publishCutResources(t, ctx, local, []v1.SourceDescriptor{source}, detector)
	publishCutResources(t, ctx, remote, []v1.SourceDescriptor{source}, zone)
	// Commit the unrelated homes without starting a driver for each one.
	background, err := site.OpenOwnedPublication(ctx, backgroundSource)
	must(err)
	source.SourceID = backgroundSource
	for _, asset := range backgroundAssets {
		must(background.Publish(ctx, v1.PublicationBatch{AssetID: asset, SourceID: backgroundSource, SourceUpserts: []v1.SourceDescriptor{source}}))
	}

	input := local.SemanticInput()
	if _, err := input.Capture(ctx, driver.Filter{}); v1.ErrorIdentifier(err) != v1.BoundsExceeded {
		t.Fatalf("full capture = %v, want the member bound", err)
	}
	localFilter := driver.Filter{Assets: []v1.AssetID{localAsset}}
	cutWithout, err := input.Capture(ctx, localFilter)
	must(err)
	if len(cutWithout.Snapshots) != 1 || len(cutWithout.Snapshots[0].Relations) != 0 {
		t.Fatalf("endpoint-only capture = %+v", cutWithout)
	}

	definition := v1.PackElement(v1.DefinitionRef{Pack: v1.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}, ID: "thermal.relation.detector_member", Version: "1.0.0"})
	query := driver.RelationQuery{Ends: []v1.RelationAbsenceKey{{Definition: definition, Resource: detector.ResourceID, Side: v1.AbsenceTo}}}
	reader, supported := input.(driver.RelationSemanticInput)
	var empty driver.RelationRead
	if supported {
		empty, err = reader.ReadRelations(ctx, query)
		must(err)
		if empty.Cursor.Validate() != nil || len(empty.Relations) != 0 || len(empty.Absences) != 0 {
			t.Fatalf("before assignment = %+v", empty)
		}
	}
	operator := v1.RelationInstance{
		Definition: definition, From: zone.ResourceID, To: detector.ResourceID, State: v1.LinkQualified, Revision: "1",
		BasisClass: v1.RelationConfiguration, Basis: []v1.EvidenceRef{evidenceOf("operator assignment")},
		Origin: v1.OriginRef{OriginID: "origin:operator", Kind: v1.OriginOperator, Evidence: []v1.EvidenceRef{evidenceOf("operator statement")}},
	}
	publish := func(fill func(*v1.PublicationBatch)) {
		t.Helper()
		batch, err := remote.Prepare(fill)
		must(err)
		tx, err := remote.Publisher().Begin(ctx)
		must(err)
		defer tx.Abort(ctx)
		must(tx.Stage(batch))
		must(tx.Commit(ctx))
	}
	upsert := func(b *v1.PublicationBatch) { b.RelationUpserts = []v1.RelationInstance{operator} }
	publish(upsert)
	cutWith, err := input.Capture(ctx, localFilter)
	must(err)
	if !reflect.DeepEqual(cutWith, cutWithout) {
		t.Fatalf("endpoint-only captures differ: %+v / %+v", cutWithout, cutWith)
	}
	if !supported {
		t.Fatal("endpoint-only captures are identical across the remote assignment and the managed input has no relation read")
	}
	checkRead := func(previous driver.Cursor) driver.RelationRead {
		t.Helper()
		got, err := reader.ReadRelations(ctx, query)
		must(err)
		want := []driver.HeldRelation{{AssetID: remoteAsset, Relation: operator}}
		at, err := strconv.ParseUint(string(got.Cursor.Position), 10, 64)
		must(err)
		before, err := strconv.ParseUint(string(previous.Position), 10, 64)
		must(err)
		if got.Cursor.Incarnation != previous.Incarnation || at <= before || !reflect.DeepEqual(got.Relations, want) || len(got.Absences) != 0 {
			t.Fatalf("assignment at %+v = %+v, want %+v after %+v", got.Cursor, got, want, previous)
		}
		return got
	}
	assigned := checkRead(empty.Cursor)
	operator.Revision = "2"
	operator.Basis = []v1.EvidenceRef{evidenceOf("replacement assignment")}
	operator.Origin.Evidence = []v1.EvidenceRef{evidenceOf("replacement statement")}
	publish(upsert)
	replaced := checkRead(assigned.Cursor)
	if assigned.Relations[0].Relation.Revision != "1" || assigned.Relations[0].Relation.Basis[0] != evidenceOf("operator assignment") {
		t.Fatal("replacement changed the earlier result")
	}

	reject := func(ctx context.Context, reader driver.RelationSemanticInput, id v1.ErrorID, cause error) {
		t.Helper()
		got, err := reader.ReadRelations(ctx, query)
		if err == nil || !reflect.DeepEqual(got, driver.RelationRead{}) || (cause != nil && !errors.Is(err, cause)) || (cause == nil && v1.ErrorIdentifier(err) != id) {
			t.Fatalf("failed read returned %+v, %v", got, err)
		}
	}
	scoped := site.Tree().SemanticInput(localFilter)
	reject(ctx, scoped, v1.DanglingReference, nil)
	assets := append([]v1.AssetID{"asset:installation", localAsset, remoteAsset}, backgroundAssets...)
	complete := site.Tree().SemanticInput(driver.Filter{Assets: assets})
	explicit, err := complete.ReadRelations(ctx, query)
	must(err)
	if !reflect.DeepEqual(explicit, replaced) {
		t.Fatalf("explicit complete scope returned %+v, want %+v", explicit, replaced)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	reject(cancelled, reader, "", context.Canceled)

	key := v1.RelationKey{Definition: definition, From: zone.ResourceID, To: detector.ResourceID}
	publish(func(b *v1.PublicationBatch) { b.RelationWithdrawals = []v1.RelationKey{key} })
	withdrawn, err := reader.ReadRelations(ctx, query)
	must(err)
	if withdrawn.Cursor == replaced.Cursor || withdrawn.Cursor.Incarnation != replaced.Cursor.Incarnation || len(withdrawn.Relations) != 0 || len(withdrawn.Absences) != 0 {
		t.Fatalf("after withdrawal = %+v", withdrawn)
	}
	reject(ctx, scoped, v1.DanglingReference, nil)
	ref := life.Ref{Driver: relationPeerKind, Instance: "local"}
	status, err := site.Snapshot(ref)
	must(err)
	_, err = site.SetDesired(ctx, ref, life.MethodStop, status.DesiredRevision)
	must(err)
	waitStopped(t, site, ref)
	reject(ctx, reader, v1.StaleDriverGeneration, nil)
}
