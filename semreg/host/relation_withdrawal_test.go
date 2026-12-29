package host

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"testing"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const relationPeerKind driver.DriverKind = "synth.relation"

// relationFactory plans the instances of its kind and keeps the session each
// one was started with.
type relationFactory struct {
	mu       sync.Mutex
	sessions map[string]driver.Session
}

type relationInstance struct {
	factory *relationFactory
	name    string
}

func (f *relationFactory) Descriptor() driver.Descriptor {
	return driver.Descriptor{Kinds: []driver.DriverKind{relationPeerKind}}
}
func (f *relationFactory) Plan(c driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{Driver: relationPeerKind, Instance: driver.InstanceKey(c.Instance)}}, nil
}
func (f *relationFactory) Construct(_ context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	return &relationInstance{factory: f, name: string(plan.Instance)}, nil
}
func (i *relationInstance) Start(_ context.Context, s driver.Session) error {
	i.factory.mu.Lock()
	defer i.factory.mu.Unlock()
	i.factory.sessions[i.name] = s
	return nil
}
func (i *relationInstance) FenceWithdrawal() {}
func (i *relationInstance) Stop(context.Context) driver.CloseReport {
	return driver.CloseReport{Confirmed: true}
}

// Two managed drivers share an asset. One prepares the withdrawal of its gate
// rule and the other states an operator relation at the same key.
func TestSiteKeepsAnOperatorRelationFromAnOlderWithdrawal(t *testing.T) {
	const asset v1.AssetID = "asset:shared"
	for _, moment := range []string{"before stage", "between stage and commit"} {
		t.Run(moment, func(t *testing.T) {
			ctx := context.Background()
			factory := &relationFactory{sessions: map[string]driver.Session{}}
			cfg := Config{InstallationKey: "installation.relation", BridgeID: "bridge.relation", StateDir: t.TempDir(), Clock: newFixedClock(baseTime)}
			for _, name := range []string{"driver", "operator"} {
				cfg.Instances = append(cfg.Instances, InstanceConfig{Kind: relationPeerKind, Instance: driver.InstanceKey(name), Enabled: true,
					AssetID: asset, Options: json.RawMessage(`{}`)})
			}
			site, err := Open(ctx, cfg, factory)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = site.Close(ctx) })
			if err := site.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := site.WaitInitial(ctx); err != nil {
				t.Fatal(err)
			}
			prepare := func(name string, fill func(*v1.PublicationBatch)) v1.PublicationBatch {
				t.Helper()
				batch, err := factory.sessions[name].Prepare(fill)
				if err != nil {
					t.Fatal(err)
				}
				return batch
			}
			publish := func(name string, batch v1.PublicationBatch) error {
				tx, err := factory.sessions[name].Publisher().Begin(ctx)
				if err != nil {
					return err
				}
				if err := tx.Stage(batch); err != nil {
					_ = tx.Abort(ctx)
					return err
				}
				return tx.Commit(ctx)
			}
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			capture := func() v1.Snapshot {
				t.Helper()
				cut, err := site.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{Assets: []v1.AssetID{asset}})
				if err != nil || len(cut.Snapshots) != 1 {
					t.Fatalf("capture has %d members, %v", len(cut.Snapshots), err)
				}
				return cut.Snapshots[0]
			}

			records := hostedRecords(t, asset, "source:stamped", "room")
			zone, binding := records.ResourceUpserts[0], records.BindingUpserts[0].BindingID
			detector := zone
			slot := "detector"
			detector.ResourceID, detector.Kind = "resource:detector", "resource.detector"
			detector.Anchor = v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: zone.Anchor.Evidence}
			// The host replaces these with the identifiers of the session.
			source, epoch := v1.SourceID("source:stamped"), v1.SourceEpochID("epoch:stamped")
			records.SourceUpserts[0].SourceEpochID = epoch
			records.IdentityLinkUpserts[0].AssetID = asset
			native := &records.BindingUpserts[0]
			native.AssetID, native.SourceEpochID, native.DriverGeneration = asset, epoch, "1"
			gateRule := v1.RelationInstance{
				Definition: v1.PackElement(v1.DefinitionRef{Pack: v1.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}, ID: "thermal.relation.detector_member", Version: "1.0.0"}),
				From:       zone.ResourceID, To: detector.ResourceID, State: v1.LinkQualified, Revision: "1",
				BasisClass: v1.RelationGateRule, Basis: []v1.EvidenceRef{evidenceOf("gate rule")},
				Origin: v1.OriginRef{OriginID: "origin:gate-rule", Kind: v1.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch,
					BindingID: &binding, Evidence: []v1.EvidenceRef{evidenceOf("gate rule origin")}},
			}
			operator := gateRule
			operator.BasisClass, operator.Basis = v1.RelationConfiguration, []v1.EvidenceRef{evidenceOf("operator assignment")}
			operator.Origin = v1.OriginRef{OriginID: "origin:operator", Kind: v1.OriginOperator, Evidence: []v1.EvidenceRef{evidenceOf("operator statement")}}
			key := v1.RelationKey{Definition: gateRule.Definition, From: gateRule.From, To: gateRule.To}

			must(publish("driver", prepare("driver", func(b *v1.PublicationBatch) {
				b.SourceUpserts, b.BindingUpserts, b.IdentityLinkUpserts = records.SourceUpserts, records.BindingUpserts, records.IdentityLinkUpserts
				b.ResourceUpserts = []v1.Resource{detector, zone}
				b.RelationUpserts = []v1.RelationInstance{gateRule}
			})))
			must(publish("operator", prepare("operator", func(b *v1.PublicationBatch) { b.SourceUpserts = records.SourceUpserts })))
			if got := capture().Relations; len(got) != 1 || got[0].BasisClass != v1.RelationGateRule {
				t.Fatalf("published relations = %+v", got)
			}

			extra := zone
			extraSlot := "extra"
			extra.ResourceID, extra.Anchor.Slot = "resource:extra", &extraSlot
			withdraw := func() v1.PublicationBatch {
				return prepare("driver", func(b *v1.PublicationBatch) {
					b.RelationWithdrawals = []v1.RelationKey{key}
					b.ResourceUpserts = []v1.Resource{extra}
				})
			}
			stale := withdraw()
			// The driver's other publication removes the gate rule first; only
			// then does the kernel let another source state the key.
			must(publish("driver", prepare("driver", func(b *v1.PublicationBatch) { b.RelationWithdrawals = []v1.RelationKey{key} })))
			assign := func() {
				must(publish("operator", prepare("operator", func(b *v1.PublicationBatch) { b.RelationUpserts = []v1.RelationInstance{operator} })))
			}
			if moment == "before stage" {
				assign()
			}
			before := capture()
			tx, err := factory.sessions["driver"].Publisher().Begin(ctx)
			must(err)
			err = tx.Stage(stale)
			if moment != "before stage" {
				must(err)
				assign()
				before = capture()
				err = tx.Commit(ctx)
			}
			if v1.ErrorIdentifier(err) != v1.RevisionConflict {
				t.Fatalf("older withdrawal returned %v", err)
			}
			must(tx.Abort(ctx))
			after := capture()
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("the refused withdrawal changed the asset:\n%+v\n%+v", before, after)
			}
			if !reflect.DeepEqual(after.Relations, []v1.RelationInstance{operator}) {
				t.Fatalf("relations = %+v, want %+v", after.Relations, operator)
			}

			// A batch prepared from the current relation has its usual authority.
			must(publish("driver", withdraw()))
			after = capture()
			if len(after.Relations) != 0 || !slices.ContainsFunc(after.Resources, func(r v1.Resource) bool { return r.ResourceID == extra.ResourceID }) {
				t.Fatalf("the new withdrawal did not apply: %+v", after.Relations)
			}
		})
	}
}
