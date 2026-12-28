package runtime

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

// afterFirstGroup lets the publisher run after the first cut is stored, at
// the next context check outside the service lock.
type afterFirstGroup struct {
	context.Context
	retained <-chan struct{}
	publish  func()
}

func (c *afterFirstGroup) Err() error {
	select {
	case <-c.retained:
		c.retained = nil
		c.publish()
	default:
	}
	return c.Context.Err()
}

func TestGroupedCaptureUsesFrozenHostInputsDuringPublication(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	openPlain(t, svc, "unit.held", "asset:held", "source:held", "epoch:held", "1")
	shared, err := svc.operatorResource("resource:shared", "resource.zone", "shared")
	if err != nil {
		t.Fatal(err)
	}

	type selectedFact struct {
		session *Session
		source  driver.Source
		fact    v1.FactCandidate
	}
	var records []selectedFact
	for _, suffix := range []string{"left", "right"} {
		session, err := svc.OpenSession(SessionSpec{
			Driver: testKind, Instance: driver.InstanceKey("unit." + suffix), Asset: v1.AssetID("asset:" + suffix),
			Source: v1.SourceID("source:" + suffix), Epoch: v1.SourceEpochID("epoch:" + suffix),
			Generation: "1", Graph: true, Validators: []v1.PackValidator{thermal.New()},
		})
		if err != nil {
			t.Fatal(err)
		}
		node := memberNode(t, svc, "unit."+suffix, "slot."+suffix)
		binding := "binding:" + suffix
		fact := keepFresh(observedFact(session.spec, "candidate:"+suffix, binding, "1", "29115", clock.Now(), 100))
		fact.Key.FactID = "thermal.measurement.air_temperature"
		subject := string(shared.ResourceID)
		fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.zone", Value: v1.Value{Kind: v1.ValueText, Text: &subject}}}
		source := declareFact(node, node, "path."+suffix, 30, fact)
		commit(t, session, func(b *v1.PublicationBatch) {
			b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, suffix)}
			b.ResourceUpserts = []v1.Resource{shared}
			b.BindingUpserts = []v1.NativeBinding{bindingOf(session.spec, binding, suffix)}
			b.IdentityLinkUpserts = []v1.IdentityLink{linkOf(session.spec, binding, suffix, &shared.ResourceID)}
			b.FactUpserts = []v1.FactCandidate{fact}
		}, func(tx *transaction) {
			if err := tx.DeclareSource(source); err != nil {
				t.Fatal(err)
			}
			if err := tx.StageSample(driver.Sample{From: source, Candidate: fact}); err != nil {
				t.Fatal(err)
			}
		})
		records = append(records, selectedFact{session, source, fact})
	}

	filters := []driver.Filter{{Assets: []v1.AssetID{"asset:left", "asset:held"}}, {Assets: []v1.AssetID{"asset:right"}}}
	api, err := tree.New(tree.Config{
		Registry: tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:     &hostCuts{svc: svc}, Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	reader := api.SemanticInput(driver.Filter{Assets: []v1.AssetID{"asset:left", "asset:right", "asset:held"}})
	joint, err := reader.Capture(ctx, driver.Filter{Assets: []v1.AssetID{"asset:left", "asset:right"}})
	if err != nil || len(joint.Snapshots) != 0 || !reflect.DeepEqual(joint.Ref.NotIncluded, []graph.NotIncludedAsset{
		{AssetID: "asset:left", Reason: graph.NotIncludedExcluded},
		{AssetID: "asset:right", Reason: graph.NotIncludedExcluded},
	}) {
		t.Fatalf("ordinary joint capture = %+v, %v", joint.Ref, err)
	}
	expected, err := reader.CaptureGroups(ctx, filters)
	if err != nil {
		t.Fatal(err)
	}
	firstRetained := make(chan struct{})
	svc.afterRetain = func() {
		svc.afterRetain = nil
		close(firstRetained)
	}
	startUpdates := make(chan struct{})
	updates := make(chan error, 1)
	go func() {
		<-startUpdates
		clock.advance(time.Microsecond)
		for _, record := range records {
			fact := record.fact
			fact.Revision = "2"
			value := kelvinQuantity("30215", -2)
			fact.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &value}
			var stageErr error
			err := commitErr(record.session, func(b *v1.PublicationBatch) {
				b.FactUpserts = []v1.FactCandidate{fact}
			}, func(tx *transaction) {
				stageErr = tx.StageSample(driver.Sample{From: record.source, Candidate: fact})
			})
			if err := errors.Join(stageErr, err); err != nil {
				updates <- err
				return
			}
		}
		updates <- nil
	}()
	var publicationErr error
	readCtx := &afterFirstGroup{Context: ctx, retained: firstRetained, publish: func() {
		close(startUpdates)
		publicationErr = <-updates
	}}
	frozen, err := reader.CaptureGroups(readCtx, filters)
	if readCtx.retained != nil {
		close(startUpdates)
		<-updates
		t.Fatalf("read never overlapped the updates: %v", err)
	}
	if err != nil || publicationErr != nil || !reflect.DeepEqual(frozen, expected) {
		t.Fatalf("grouped capture changed during publication: cursor %v vs %v, capture error %v, publication error %v",
			frozen.Cursor, expected.Cursor, err, publicationErr)
	}
	omissions := []graph.NotIncludedAsset{{AssetID: "asset:held", Reason: graph.NotIncludedSourceUnavailable}}
	if frozen.Groups[0].Ref.Completeness != graph.CutPartial || !reflect.DeepEqual(frozen.Groups[0].Ref.NotIncluded, omissions) ||
		len(frozen.Groups[1].Ref.NotIncluded) != 0 {
		t.Fatalf("scoped omissions changed: %v and %v", frozen.Groups[0].Ref, frozen.Groups[1].Ref)
	}
	latest, err := reader.CaptureGroups(ctx, filters)
	if err != nil || latest.Cursor == frozen.Cursor || latest.Evaluation == frozen.Evaluation || latest.Catalog != frozen.Catalog {
		t.Fatalf("latest capture did not see the new host state: %+v, %v", latest, err)
	}
	for i, record := range records {
		group := frozen.Groups[i]
		if len(group.Snapshots) != 1 || group.Snapshots[0].AssetID != record.session.spec.Asset ||
			len(group.Snapshots[0].Resources) != 1 || group.Snapshots[0].Resources[0].ResourceID != shared.ResourceID {
			t.Fatalf("group %d lost the colliding resource", i)
		}
		held, err := svc.Lookup(ctx, frozen.Groups[i].Ref)
		if err != nil {
			t.Fatal(err)
		}
		state := svc.Element(record.source.For, held)
		if held.Cursor != frozen.Cursor || held.Evaluation != frozen.Evaluation || valueCoefficient(state.Value) != "29115" ||
			sourceState(state, string(record.source.PathKey)).Disposition != sources.DispositionCurrent {
			t.Fatalf("group %d lost the frozen source disposition or value: %+v", i, state)
		}
		if commitCoefficient(latest.Groups[i].SemanticCut, record.fact.CandidateID) != "30215" ||
			latest.Groups[i].Ref.CutID == frozen.Groups[i].Ref.CutID {
			t.Fatalf("group %d did not advance: %v -> %v", i, frozen.Groups[i].Ref, latest.Groups[i].Ref)
		}
	}
}

func TestGroupedCaptureCancellationAndEmptySelections(t *testing.T) {
	ctx := context.Background()
	svc := openService(t, newTestClock())
	filters := []driver.Filter{{}, {}}
	freezeCount := 0
	svc.afterFreeze = func() { freezeCount++ }
	views, err := svc.captureGroupViews(ctx, nil)
	if err != nil || len(views) != 0 || freezeCount != 0 {
		t.Fatalf("empty request froze state: %d times, %d views, %v", freezeCount, len(views), err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if views, err := svc.captureGroupViews(cancelled, filters); !errors.Is(err, context.Canceled) || len(views) != 0 || freezeCount != 0 {
		t.Fatalf("cancelled request froze state: %d times, %d views, %v", freezeCount, len(views), err)
	}

	cancelled, cancel = context.WithCancel(ctx)
	svc.afterFreeze = cancel
	if views, err := svc.captureGroupViews(cancelled, filters); !errors.Is(err, context.Canceled) || len(views) != 0 {
		t.Fatalf("cancelled freeze returned %d views, %v", len(views), err)
	}

	cancelled, cancel = context.WithCancel(ctx)
	svc.afterFreeze = nil
	retained := 0
	svc.afterRetain = func() {
		retained++
		cancel()
	}
	if views, err := svc.captureGroupViews(cancelled, filters); !errors.Is(err, context.Canceled) || len(views) != 0 || retained != 1 {
		t.Fatalf("cancellation during grouping returned %d views after %d retentions, %v", len(views), retained, err)
	}
}

func TestGroupedCaptureExpiresSupersededSelections(t *testing.T) {
	ctx := context.Background()
	for _, limit := range []string{"time", "capacity"} {
		t.Run(limit, func(t *testing.T) {
			clock := newTestClock()
			svc, session, device := factService(t, clock)
			filters := []driver.Filter{{Assets: []v1.AssetID{installationAsset}}, {Assets: []v1.AssetID{session.spec.Asset}}}
			publishRevision(t, session, device, "1", "32001", clock.Now())
			capture := func() []View {
				t.Helper()
				views, err := svc.captureGroupViews(ctx, filters)
				if err != nil {
					t.Fatal(err)
				}
				for _, view := range views {
					if _, err := svc.Lookup(ctx, view.Ref); err != nil {
						t.Fatalf("fresh group %v: %v", view.Ref, err)
					}
				}
				return views
			}
			var ordinary View
			if limit == "time" {
				var err error
				ordinary, err = svc.CaptureView(ctx, filters[1])
				if err != nil {
					t.Fatal(err)
				}
			}
			first := capture()
			if limit == "time" && !reflect.DeepEqual(first[1].Ref, ordinary.Ref) {
				t.Fatalf("fixture did not capture the same reference: %v and %v", first[1].Ref, ordinary.Ref)
			}
			latest := first
			lastRevision := 2
			if limit == "capacity" {
				lastRevision = graph.MaxRetainedCuts + 1
			}
			for i := 2; i <= lastRevision; i++ {
				if limit == "capacity" {
					clock.advance(time.Millisecond)
				}
				publishRevision(t, session, device, strconv.Itoa(i), strconv.Itoa(32000+i), clock.Now())
				previous := latest
				latest = capture()
				if !reflect.DeepEqual(latest[0].Ref, first[0].Ref) || latest[1].Ref.CutID == previous[1].Ref.CutID {
					t.Fatalf("expected an unchanged first group and a new second cut: %v and %v", latest[0].Ref, latest[1].Ref)
				}
				if _, err := svc.Lookup(ctx, previous[1].Ref); err != nil {
					t.Fatalf("previous group was dropped before its retention limit: %v", err)
				}
			}
			if limit == "time" {
				clock.advance(graph.CutRetention - time.Nanosecond)
				latest = capture()
				if _, err := svc.Lookup(ctx, first[1].Ref); err != nil {
					t.Fatalf("previous group was dropped before its deadline: %v", err)
				}
				clock.advance(time.Nanosecond)
			}
			_, err := svc.Lookup(ctx, first[1].Ref)
			requireIdent(t, err, v1.RevisionConflict)
			for _, view := range latest {
				if _, err := svc.Lookup(ctx, view.Ref); err != nil {
					t.Fatalf("retention removed fresh group %v: %v", view.Ref, err)
				}
			}
		})
	}
}
