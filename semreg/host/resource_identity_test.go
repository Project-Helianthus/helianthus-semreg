package host

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type resourceFactory struct {
	*synthFactory
	mu        sync.Mutex
	instances map[life.Ref]*resourceInstance
}

func (f *resourceFactory) Construct(_ context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	i := &resourceInstance{plainInstance: plainInstance{f: f.synthFactory, plan: plan}}
	f.mu.Lock()
	f.instances[life.Ref{Driver: plan.Driver, Instance: plan.Instance}] = i
	f.mu.Unlock()
	return i, nil
}

type resourceInstance struct {
	plainInstance
	port driver.ResourceIdentity
	refs map[v1.DefinitionID]v1.ResourceID
	link v1.ResourceID
	err  error
}

func (i *resourceInstance) Start(ctx context.Context, session driver.Session) (err error) {
	defer func() { i.err = err }()
	scoped, ok := session.(driver.ResourceIdentitySession)
	if !ok {
		return errors.New("managed resource identity is unavailable")
	}
	i.port = scoped.ResourceIdentity()
	scope := i.port.Scope()
	base := driver.NodeKey{Installation: scope.Installation, Driver: i.plan.Driver, Instance: i.plan.Instance}
	if len(i.plan.Transports) != 0 {
		key := base
		key.Kind, key.Anchor.Slot = life.EquipmentKind, i.plan.Transports[0].LinkNodeSlot
		i.link, err = i.port.Allocate(key)
		if err != nil {
			return err
		}
	}
	i.refs = make(map[v1.DefinitionID]v1.ResourceID)
	var resources []v1.Resource
	for _, kind := range []v1.DefinitionID{"resource.inverter", "resource.meter", "resource.battery"} {
		key := base
		key.Kind, key.Anchor.Slot = kind, "fixture.primary"
		id, err := i.port.Allocate(key)
		if err != nil {
			return err
		}
		i.refs[kind] = id
		ev := []v1.EvidenceRef{evidenceOf("resource identity fixture")}
		resources = append(resources, v1.Resource{
			ResourceID: id, Kind: kind, State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &key.Anchor.Slot, Evidence: ev},
			Origin: v1.OriginRef{OriginID: "origin:operator:fixture", Kind: v1.OriginOperator, Evidence: ev},
		})
	}
	slices.SortFunc(resources, func(a, b v1.Resource) int {
		return cmp.Compare(a.ResourceID, b.ResourceID)
	})
	batch := v1.PublicationBatch{
		SourceUpserts: []v1.SourceDescriptor{{
			ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: evidenceOf("registry"), StartedAt: timePoint(i.f.clock.Now()), State: v1.SourceCurrent, Revision: "1",
		}},
		ResourceUpserts: resources,
	}
	tx, err := session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func openResourceHost(t *testing.T, cfg Config) (*Site, map[life.Ref]*resourceInstance) {
	t.Helper()
	ctx := context.Background()
	f := &resourceFactory{synthFactory: newSynthFactory(cfg.Clock.(*fixedClock)), instances: make(map[life.Ref]*resourceInstance)}
	f.groupZone = true
	site, err := Open(ctx, cfg, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	for _, spec := range cfg.Instances {
		ref := life.Ref{Driver: spec.Kind, Instance: spec.Instance}
		i := f.instances[ref]
		if i == nil {
			t.Fatalf("instance %s was not constructed", ref)
		}
		if i.err != nil || len(i.refs) != 3 {
			t.Fatalf("instance %s did not publish its resources: %v", ref, i.err)
		}
		want := driver.ResourceScope{Installation: cfg.InstallationKey, Driver: ref.Driver, Instance: ref.Instance, Bridge: cfg.BridgeID}
		if got := i.port.Scope(); got != want {
			t.Fatalf("scope = %+v, want %+v", got, want)
		}
	}
	return site, f.instances
}

func resourceConfig(t *testing.T) Config {
	cfg := baseConfig(t, newFixedClock(baseTime))
	cfg.Instances = []InstanceConfig{
		{Kind: kindPlain, Instance: "a", Enabled: true, Options: options(kindPlain), Transport: transport("a")},
		{Kind: kindPlain, Instance: "b", Enabled: true, Options: options(kindPlain)},
		{Kind: kindConsumer, Instance: "a", Enabled: true, Options: options(kindConsumer)},
	}
	return cfg
}

func assertPublishedResources(t *testing.T, site *Site, instances map[life.Ref]*resourceInstance) {
	t.Helper()
	ctx := context.Background()
	cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[v1.ResourceID]v1.DefinitionID{}
	for _, snapshot := range cut.Snapshots {
		for _, resource := range snapshot.Resources {
			seen[resource.ResourceID] = resource.Kind
		}
	}
	owners := map[v1.ResourceID]life.Ref{}
	for ref, i := range instances {
		for kind, id := range i.refs {
			if prior, duplicate := owners[id]; duplicate {
				t.Fatalf("%s and %s share %s", prior, ref, id)
			}
			owners[id] = ref
			if seen[id] != kind {
				t.Fatalf("capture lacks %s of %s: %s", kind, ref, id)
			}
		}
	}
}

func TestManagedResourceIdentityPublishesAndReopens(t *testing.T) {
	ctx := context.Background()
	cfg := resourceConfig(t)
	site, first := openResourceHost(t, cfg)
	assertPublishedResources(t, site, first)
	cut, err := site.Cut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	relays := cut.Relays()
	if err := cut.Close(); err != nil {
		t.Fatal(err)
	}
	linked := first[life.Ref{Driver: kindPlain, Instance: "a"}]
	if len(relays) != 1 || relays[0].To != (driver.NodeRef{Bridge: cfg.BridgeID, ID: linked.link}) {
		t.Fatalf("planned relay = %+v, driver link = %s", relays, linked.link)
	}
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	reopened, second := openResourceHost(t, cfg)
	assertPublishedResources(t, reopened, second)
	for ref, original := range first {
		if got := second[ref]; !reflect.DeepEqual(got.refs, original.refs) || got.link != original.link {
			t.Fatalf("%s reopened with changed resource or link identities", ref)
		}
	}

	other := cfg
	other.StateDir = t.TempDir()
	other.InstallationKey = "installation.other"
	otherSite, separate := openResourceHost(t, other)
	assertPublishedResources(t, otherSite, separate)
	for ref, original := range first {
		for kind, id := range original.refs {
			if separate[ref].refs[kind] == id {
				t.Fatalf("%s reused %s across installations", ref, kind)
			}
		}
	}

	otherBridge := cfg
	otherBridge.StateDir = t.TempDir()
	otherBridge.BridgeID = "bridge.other"
	bridgeSite, bridged := openResourceHost(t, otherBridge)
	assertPublishedResources(t, bridgeSite, bridged)
	for ref, original := range first {
		if got := bridged[ref]; !reflect.DeepEqual(got.refs, original.refs) {
			t.Fatalf("bridge-only change replaced resource identities for %s", ref)
		}
	}
}

func TestManagedResourceIdentityRefusesForeignKeysAndFailedWrites(t *testing.T) {
	ctx := context.Background()
	cfg := resourceConfig(t)
	site, instances := openResourceHost(t, cfg)
	owner := instances[life.Ref{Driver: kindPlain, Instance: "a"}]
	scope := owner.port.Scope()
	base := driver.NodeKey{Installation: scope.Installation, Driver: scope.Driver, Instance: scope.Instance,
		Kind: "resource.inverter", Anchor: driver.AnchorKey{Slot: "fixture.primary"}}
	peer := instances[life.Ref{Driver: kindPlain, Instance: "b"}]
	for name, change := range map[string]func(*driver.NodeKey){
		"installation": func(k *driver.NodeKey) { k.Installation = "installation.other" },
		"driver":       func(k *driver.NodeKey) { k.Driver = kindConsumer },
		"instance":     func(k *driver.NodeKey) { k.Instance = "b" },
		"kind":         func(k *driver.NodeKey) { k.Kind = "" },
		"anchor slot":  func(k *driver.NodeKey) { k.Anchor.Slot = "" },
		"foreign parent": func(k *driver.NodeKey) {
			k.Anchor.Parent = peer.refs[k.Kind]
			k.Kind = "resource.dc_input"
		},
		"unknown parent": func(k *driver.NodeKey) {
			k.Kind, k.Anchor.Parent = "resource.dc_input", "resource:unknown"
		},
	} {
		key := base
		change(&key)
		if got, err := owner.port.Allocate(key); got != "" || err == nil {
			t.Errorf("%s returned %q, %v", name, got, err)
		}
	}

	newKey := base
	newKey.Anchor.Slot = "fixture.secondary"
	checkpoint := filepath.Join(cfg.StateDir, "identity", "checkpoint.json")
	before, err := os.ReadFile(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	tmp := checkpoint + ".tmp"
	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 2; attempt++ {
		var pe *os.PathError
		if id, err := owner.port.Allocate(newKey); id != "" || !errors.As(err, &pe) || pe.Path != tmp {
			t.Fatalf("blocked checkpoint allocation = %q, %v", id, err)
		}
	}
	after, err := os.ReadFile(checkpoint)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("failed allocation changed the checkpoint: %v", err)
	}
	assertPublishedResources(t, site, instances)
	if err := os.Rename(tmp, tmp+".blocked"); err != nil {
		t.Fatal(err)
	}
	id, err := owner.port.Allocate(newKey)
	if err != nil || id == "" || id == owner.refs[base.Kind] {
		t.Fatalf("retry of new slot = %q, %v", id, err)
	}
	child := base
	child.Kind, child.Anchor.Parent = "resource.dc_input", owner.refs[base.Kind]
	first, err := owner.port.Allocate(child)
	if err != nil || first == "" {
		t.Fatalf("first child = %q, %v", first, err)
	}
	child.Anchor.Parent = id
	second, err := owner.port.Allocate(child)
	if err != nil || second == "" || second == first {
		t.Fatalf("second parent child = %q, %v", second, err)
	}
	assertManagedNativeAnchors(t, owner.port, base, owner.refs[base.Kind])
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := owner.port.Allocate(base); got != "" || err == nil {
		t.Fatalf("closed session returned %q, %v", got, err)
	}
	reopened, restored := openResourceHost(t, cfg)
	ref := life.Ref{Driver: kindPlain, Instance: "a"}
	restoredPort := restored[ref].port
	if got, err := restoredPort.Allocate(child); got != second || err != nil {
		t.Fatalf("reopened child allocation = %q, %v, want %s", got, err, second)
	}
	if got, err := restoredPort.Allocate(newKey); got != id || err != nil {
		t.Fatalf("reopened allocation = %q, %v, want %s", got, err, id)
	}
	status, err := reopened.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.SetDesired(ctx, ref, life.MethodStop, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	waitStopped(t, reopened, ref)
	if got, err := restoredPort.Allocate(newKey); got != "" || err == nil {
		t.Fatalf("retired generation returned %q, %v", got, err)
	}
	peerKey := base
	peerKey.Instance = "b"
	restoredPeer := restored[life.Ref{Driver: kindPlain, Instance: "b"}]
	if got, err := restoredPeer.port.Allocate(peerKey); got != peer.refs[base.Kind] || err != nil {
		t.Fatalf("the running peer returned %q, %v", got, err)
	}
}

func assertManagedNativeAnchors(t *testing.T, port driver.ResourceIdentity, configured driver.NodeKey, configuredID v1.ResourceID) {
	t.Helper()
	const scheme, issuer = "scheme.test", "fixture"
	digest, err := identity.IdentityKey(scheme, issuer, "token-a")
	if err != nil {
		t.Fatal(err)
	}
	key := configured
	key.Anchor = driver.AnchorKey{Scheme: scheme, Issuer: issuer, Key: digest}
	id, err := port.Allocate(key)
	if err != nil || id == "" || id == configuredID {
		t.Fatalf("native anchor = %q, %v", id, err)
	}
	for _, changed := range []driver.AnchorKey{
		{Scheme: "scheme.other", Issuer: issuer, Key: digest},
		{Scheme: scheme, Issuer: "other", Key: digest},
	} {
		conflicting := key
		conflicting.Anchor = changed
		if got, err := port.Allocate(conflicting); got != "" || !errors.Is(err, identity.ErrStoreConflict) {
			t.Fatalf("conflicting native anchor returned %q, %v", got, err)
		}
	}
	key.Anchor.Key, err = identity.IdentityKey(scheme, issuer, "token-b")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := port.Allocate(key); got == "" || got == id || err != nil {
		t.Fatalf("different native digest returned %q, %v", got, err)
	}
}

var _ interface {
	Allocate(driver.NodeKey) (v1.ResourceID, error)
} = (driver.ResourceIdentity)(nil)
