package host

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	configuredAsset v1.AssetID = "asset:operator:boiler"
	renamedAsset    v1.AssetID = "asset:operator:cellar"
)

var ownerRef = life.Ref{Driver: kindOwner, Instance: "owner.one"}

// derivedOwnerAsset is the identifier the host derives for owner.one.
func derivedOwnerAsset() v1.AssetID {
	sum := sha256.Sum256([]byte(`["synth.owner","owner.one"]`))
	return v1.AssetID(fmt.Sprintf("asset:instance:%x", sum[:8]))
}

func ownerConfig(t *testing.T, asset v1.AssetID, keys ...driver.InstanceKey) Config {
	t.Helper()
	cfg := Config{
		InstallationKey: "installation.asset", BridgeID: "bridge.asset", StateDir: t.TempDir(),
		Clock: newFixedClock(baseTime), Calendar: ptr("UTC"),
	}
	if len(keys) == 0 {
		keys = []driver.InstanceKey{"owner.one"}
	}
	for _, key := range keys {
		cfg.Instances = append(cfg.Instances, InstanceConfig{Kind: kindOwner, Instance: key, Enabled: true, Options: options(kindOwner), AssetID: asset})
	}
	return cfg
}

func startOwners(t *testing.T, cfg Config) *Site {
	t.Helper()
	site := openStarted(t, cfg, newSynthFactory(cfg.Clock.(*fixedClock)))
	t.Cleanup(func() { _ = site.Close(context.Background()) })
	return site
}

func closeSite(t *testing.T, site *Site) {
	t.Helper()
	if err := site.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func waitRunning(t *testing.T, site *Site, ref life.Ref) {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if st, _ := site.Snapshot(ref); st.ObservedState == life.ObservedRunning {
			return
		}
	}
	t.Fatal("the instance did not reach running")
}

func captureAll(t *testing.T, site *Site) driver.SemanticCut {
	t.Helper()
	cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(context.Background(), driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	return cut
}

// assertPublishedUnder reads the zone resource in the resource tree and the
// member that carries it: both name want, nothing is excluded and no member
// names one of the absent assets. A positive facts count is the number of zone
// setting facts, each under want.
func assertPublishedUnder(t *testing.T, site *Site, cut driver.SemanticCut, want v1.AssetID, facts int, absent ...v1.AssetID) {
	t.Helper()
	listed, err := site.Tree().ListResources(context.Background(), graph.ListRequest{PageSize: 64})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Page.Excluded) != 0 {
		t.Fatalf("excluded assets %v", listed.Page.Excluded)
	}
	found := false
	for _, resource := range listed.Page.Resources {
		if resource.ResourceID == zoneResource {
			found = true
			if resource.AssetID != want {
				t.Fatalf("zone resource is listed under %s, want %s", resource.AssetID, want)
			}
		}
	}
	if !found {
		t.Fatalf("zone resource is not listed: %+v", listed.Page.Resources)
	}
	got := 0
	for _, snapshot := range cut.Snapshots {
		for _, asset := range absent {
			if snapshot.AssetID == asset {
				t.Fatalf("the superseded asset %s is still served", asset)
			}
		}
		for _, envelope := range snapshot.Facts {
			if envelope.Key.FactID != thermalSetting(t).argument.FactID {
				continue
			}
			if envelope.AssetID != want {
				t.Fatalf("zone fact under %s, want %s", envelope.AssetID, want)
			}
			got += len(envelope.Candidates)
		}
	}
	if got != facts {
		t.Fatalf("%d zone facts under %s, want %d", got, want, facts)
	}
}

// crashImage copies the state directory of a running host, which is what a
// process that ended without closing leaves behind.
func crashImage(t *testing.T, dir string) string {
	t.Helper()
	out := t.TempDir()
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(out, path)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// restartAndReadStored opens cfg again and reads the restored publication
// before any instance starts, then the publication after the start.
func restartAndReadStored(t *testing.T, cfg Config, stored func(*Site, driver.SemanticCut)) *Site {
	t.Helper()
	ctx := context.Background()
	var site *Site
	read := false
	cfg.RestoreBeforeStart = func(context.Context) ([]life.Ref, error) {
		read = true
		stored(site, captureAll(t, site))
		return nil, nil
	}
	site, err := Open(ctx, cfg, newSynthFactory(cfg.Clock.(*fixedClock)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(context.Background()) })
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	if !read {
		t.Fatal("the restored publication was not read")
	}
	status, err := site.Snapshot(ownerRef)
	if err != nil || status.ObservedState != life.ObservedRunning {
		t.Fatalf("status after restart = %+v, %v", status, err)
	}
	return site
}

func TestConfiguredAssetNamesThePublication(t *testing.T) {
	cfg := ownerConfig(t, "")
	// The identifier arrives through its wire form.
	raw, err := json.Marshal(cfg.Instances[0])
	if err != nil || strings.Contains(string(raw), "asset_id") {
		t.Fatalf("wire form without an asset = %s, %v", raw, err)
	}
	var wired InstanceConfig
	if err := json.Unmarshal([]byte(`{"kind":"synth.owner","instance":"owner.one","enabled":true,"options":{"kind":"synth.owner"},"asset_id":"asset:operator:boiler"}`), &wired); err != nil || wired.AssetID != configuredAsset {
		t.Fatalf("decoded %+v, %v", wired, err)
	}
	cfg.Instances = []InstanceConfig{wired}

	first := startOwners(t, cfg)
	assertPublishedUnder(t, first, captureAll(t, first), configuredAsset, 1, derivedOwnerAsset())

	crashed := cfg
	crashed.StateDir = crashImage(t, cfg.StateDir)
	after := restartAndReadStored(t, crashed, func(site *Site, cut driver.SemanticCut) {
		assertPublishedUnder(t, site, cut, configuredAsset, 1, derivedOwnerAsset())
	})
	assertPublishedUnder(t, after, captureAll(t, after), configuredAsset, 1, derivedOwnerAsset())

	closeSite(t, first)
	closed := restartAndReadStored(t, cfg, func(site *Site, cut driver.SemanticCut) {
		// A clean close withdrew the facts; the resources stay stored.
		assertPublishedUnder(t, site, cut, configuredAsset, 0, derivedOwnerAsset())
	})
	assertPublishedUnder(t, closed, captureAll(t, closed), configuredAsset, 1, derivedOwnerAsset())
}

func TestConfiguredAssetReplacesTheStoredOne(t *testing.T) {
	derived := derivedOwnerAsset()
	for _, ending := range []string{"clean close", "crash"} {
		t.Run(ending, func(t *testing.T) {
			cfg := ownerConfig(t, "")
			first := startOwners(t, cfg)
			assertPublishedUnder(t, first, captureAll(t, first), derived, 1, configuredAsset)

			// Each step changes the asset of the same stored installation.
			previous := first
			dir := cfg.StateDir
			for _, step := range []struct {
				configured, want v1.AssetID
				gone             []v1.AssetID
			}{
				{configuredAsset, configuredAsset, []v1.AssetID{derived}},
				{configuredAsset, configuredAsset, []v1.AssetID{derived}},
				{renamedAsset, renamedAsset, []v1.AssetID{derived, configuredAsset}},
				{"", derived, []v1.AssetID{configuredAsset, renamedAsset}},
			} {
				if ending == "crash" {
					dir = crashImage(t, dir)
				} else {
					closeSite(t, previous)
				}
				next := cfg
				next.StateDir = dir
				next.Instances = append([]InstanceConfig(nil), cfg.Instances...)
				next.Instances[0].AssetID = step.configured
				previous = restartAndReadStored(t, next, func(_ *Site, cut driver.SemanticCut) {
					for _, snapshot := range cut.Snapshots {
						for _, gone := range step.gone {
							if snapshot.AssetID == gone {
								t.Fatalf("the stored publication under %s is still served", gone)
							}
						}
					}
				})
				assertPublishedUnder(t, previous, captureAll(t, previous), step.want, 1, step.gone...)
			}
		})
	}
}

func TestInvalidAssetIsRefusedWhenPlanned(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		cfg := ownerConfig(t, "not an identifier")
		cfg.Instances[0].Enabled = enabled
		site, err := Open(context.Background(), cfg, newSynthFactory(cfg.Clock.(*fixedClock)))
		if site != nil || err == nil {
			t.Fatalf("enabled=%v: an invalid asset was planned: %v", enabled, err)
		}
		var rejected *life.PlanError
		if !strings.Contains(err.Error(), "asset id") || !strings.Contains(err.Error(), "synth.owner/owner.one") ||
			!errors.As(err, &rejected) || len(rejected.Problems) != 1 || len(rejected.Problems[0].Instances) != 1 || rejected.Problems[0].Instances[0] != ownerRef {
			t.Fatalf("enabled=%v: %v", enabled, err)
		}
	}
}

// Two instances that name one asset are two sources of it. Stopping one
// withdraws what it published and leaves what the other published.
func TestInstancesSharingAnAssetKeepTheirOwnPublications(t *testing.T) {
	ctx := context.Background()
	cfg := ownerConfig(t, configuredAsset, "owner.one", "owner.two")
	site := startOwners(t, cfg)
	two := life.Ref{Driver: kindOwner, Instance: "owner.two"}

	published := func(site *Site, instances int) {
		t.Helper()
		cut := captureAll(t, site)
		assertPublishedUnder(t, site, cut, configuredAsset, instances, derivedOwnerAsset())
		services, capabilities := 0, 0
		for _, snapshot := range cut.Snapshots {
			if snapshot.AssetID != configuredAsset {
				continue
			}
			for _, service := range snapshot.Services {
				if service.Availability != v1.AvailabilityWithdrawn {
					services++
				}
			}
			for _, capability := range snapshot.Capabilities {
				if capability.Availability != v1.AvailabilityWithdrawn {
					capabilities++
				}
			}
		}
		if services != instances || capabilities != instances || len(cut.SettingRoutes) != instances {
			t.Fatalf("%d services, %d capabilities and %d routes, want %d of each", services, capabilities, len(cut.SettingRoutes), instances)
		}
	}
	for _, ref := range []life.Ref{ownerRef, two} {
		if status, err := site.Snapshot(ref); err != nil || status.ObservedState != life.ObservedRunning {
			t.Fatalf("%s status = %+v, %v", ref, status, err)
		}
	}
	published(site, 2)

	// Both sources' stored records replay into the one asset after a crash.
	crashed := cfg
	crashed.StateDir = crashImage(t, cfg.StateDir)
	restored := restartAndReadStored(t, crashed, func(site *Site, cut driver.SemanticCut) { published(site, 2) })
	published(restored, 2)
	closeSite(t, restored)

	status, err := site.Snapshot(ownerRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := site.SetDesired(ctx, ownerRef, life.MethodStop, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	waitStopped(t, site, ownerRef)
	published(site, 1)
	if status, err := site.Snapshot(two); err != nil || status.ObservedState != life.ObservedRunning {
		t.Fatalf("peer status = %+v, %v", status, err)
	}

	closeSite(t, site)
	reopened := startOwners(t, cfg)
	published(reopened, 1)
	status, err = reopened.Snapshot(ownerRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.SetDesired(ctx, ownerRef, life.MethodStart, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	if err := reopened.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	waitRunning(t, reopened, ownerRef)
	published(reopened, 2)
}
