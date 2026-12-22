package runtime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestCaptureFreezesTheSourceTableWithTheCut(t *testing.T) {
	setup := func(t *testing.T) (*Service, *Session, driver.Source, v1.FactCandidate) {
		t.Helper()
		clock := newTestClock()
		svc, session, device := factService(t, clock)
		fact := keepFresh(observedFact(session.spec, "candidate:dhw.one", "binding:one", "1", "11111", clock.Now(), 100))
		source := declareFact(device, device, "path.dhw", 30, fact)
		publishFact(t, session, "binding:one", source, fact)
		return svc, session, source, fact
	}
	revise := func(t *testing.T, session *Session, source driver.Source, fact v1.FactCandidate) {
		t.Helper()
		fact.Revision = "2"
		value := kelvinQuantity("22222", -2)
		fact.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &value}
		commit(t, session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{fact} }, func(tx *transaction) {
			if err := tx.DeclareSource(source); err != nil {
				t.Fatal(err)
			}
			if err := tx.StageSample(driver.Sample{From: source, Candidate: fact}); err != nil {
				t.Fatal(err)
			}
		})
	}
	for name, inGap := range map[string]func(*testing.T, *Session, driver.Source, v1.FactCandidate){
		"revision": revise,
		"priority": func(t *testing.T, session *Session, source driver.Source, fact v1.FactCandidate) {
			source.Priority = 90
			revise(t, session, source, fact)
		},
		"withdrawal": func(t *testing.T, session *Session, source driver.Source, fact v1.FactCandidate) {
			commit(t, session, func(b *v1.PublicationBatch) { b.FactWithdrawals = []v1.CandidateID{fact.CandidateID} }, nil)
		},
		"generation stop": func(_ *testing.T, session *Session, _ driver.Source, _ v1.FactCandidate) {
			session.Fence()
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc, session, source, fact := setup(t)
			svc.afterFreeze = func() {
				svc.afterFreeze = nil
				inGap(t, session, source, fact)
			}
			view, err := svc.CaptureView(context.Background(), driver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			element := svc.Element(source.For, view)
			state := sourceState(element, "path.dhw")
			if state.Disposition != sources.DispositionCurrent || valueCoefficient(element.Value) != "11111" || state.Source.Priority != 30 {
				t.Fatalf("captured state %s value %q priority %d", state.Disposition, valueCoefficient(element.Value), state.Source.Priority)
			}
		})
	}
	t.Run("element declared later", func(t *testing.T) {
		svc, session, source, fact := setup(t)
		view, err := svc.CaptureView(context.Background(), driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		later := retitle(fact, "thermal.measurement.air_temperature", "candidate:later")
		laterSource := declareFact(source.Producer, source.Producer, "path.later", 30, later)
		commit(t, session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{later} }, func(tx *transaction) {
			if err := tx.DeclareSource(laterSource); err != nil {
				t.Fatal(err)
			}
		})
		if got := svc.Element(laterSource.For, view); got.Resolution.Winner != nil || len(got.States) != 0 {
			t.Fatalf("a source declared after the capture is in its view: %+v", got.States)
		}
	})
}

func TestReplayHistoryIsBoundedAndOlderCursorsResync(t *testing.T) {
	ctx := context.Background()
	if svc := openService(t, newTestClock()); svc.historyBudget != maxReplayHistory {
		t.Fatalf("history budget %d, want %d", svc.historyBudget, maxReplayHistory)
	}
	clock := newTestClock()
	svc := openService(t, clock)
	svc.historyBudget = 3
	leftNode := memberNode(t, svc, "unit.left", "slot.left")
	rightNode := memberNode(t, svc, "unit.right", "slot.right")
	left := openPlain(t, svc, "unit.left", "asset:left", "source:left", "epoch:left", "1")
	right := openPlain(t, svc, "unit.right", "asset:right", "source:right", "epoch:right", "1")
	publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "1", "11111")
	for _, revision := range []string{"1", "2", "3", "4", "5"} {
		publishNamed(t, right, rightNode, "binding:right", "path.right", "candidate:right", revision, "3"+revision+"1")
	}
	if len(svc.history) != 3 {
		t.Fatalf("history holds %d commits, want 3", len(svc.history))
	}
	kept, err := svc.Resume(ctx, svc.cursorAt(3), driver.Filter{})
	if err != nil || kept.Resync || len(kept.Commits) != 3 {
		t.Fatalf("resume inside the window: %+v %v", kept, err)
	}
	for _, filter := range []driver.Filter{{}, {Assets: []v1.AssetID{"asset:right"}}} {
		old, err := svc.Resume(ctx, svc.cursorAt(2), filter)
		if err != nil || !old.Resync || len(old.Commits) != 0 {
			t.Fatalf("resume outside the window %v: %+v %v", filter, old, err)
		}
	}

	// A caller waiting on a quiet asset is not pushed out of the window by
	// commits outside its filter.
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan driver.Changes, 1)
	go func() {
		changes, err := svc.Resume(wait, svc.cursorAt(6), driver.Filter{Assets: []v1.AssetID{"asset:left"}})
		if err != nil {
			t.Error(err)
		}
		done <- changes
	}()
	waiting := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			svc.mu.Lock()
			registered := len(svc.waiters) > 0
			svc.mu.Unlock()
			if registered {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("resume did not wait")
			}
			time.Sleep(time.Millisecond)
		}
	}
	for _, revision := range []string{"6", "7", "8", "9", "10"} {
		waiting()
		publishNamed(t, right, rightNode, "binding:right", "path.right", "candidate:right", revision, "4"+revision+"1")
	}
	waiting()
	publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "2", "22222")
	got := <-done
	if got.Resync || len(got.Commits) != 1 || commitCoefficient(got.Commits[0], "candidate:left") != "22222" {
		t.Fatalf("waiting filtered resume: %+v", got)
	}
}

// A replayed cut a session still reads expires the cut retention after the
// commit that superseded it, also once that commit has left the replay history.
func TestTrimmedHistoryKeepsTheExpiryOfReplayedCuts(t *testing.T) {
	for name, filter := range map[string]driver.Filter{
		"unfiltered": {},
		"filtered":   {Assets: []v1.AssetID{"asset:left"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			clock := newTestClock()
			svc := openService(t, clock)
			svc.historyBudget = 2
			leftNode := memberNode(t, svc, "unit.left", "slot.left")
			rightNode := memberNode(t, svc, "unit.right", "slot.right")
			left := openPlain(t, svc, "unit.left", "asset:left", "source:left", "epoch:left", "1")
			right := openPlain(t, svc, "unit.right", "asset:right", "source:right", "epoch:right", "1")
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "1", "11111")
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "2", "22222")
			_, views, err := (&hostCuts{svc: svc}).ResumeViews(ctx, svc.cursorAt(1), filter)
			if err != nil || len(views) != 1 {
				t.Fatalf("replayed views %d %v", len(views), err)
			}
			clock.advance(time.Second)
			superseded := clock.Now()
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "3", "33333")
			clock.advance(time.Second)
			publishNamed(t, right, rightNode, "binding:right", "path.right", "candidate:right", "1", "44444")
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "4", "55555")
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "5", "66666")
			expiry := superseded.Add(graph.CutRetention)
			clock.set(expiry.Add(-time.Nanosecond))
			if err := views[0].CheckRetention(); err != nil {
				t.Fatalf("inside the retention: %v", err)
			}
			expired := func() {
				t.Helper()
				var gone *tree.ExpiredError
				if err := views[0].CheckRetention(); !errors.As(err, &gone) {
					t.Fatalf("after the retention: %v", err)
				}
			}
			clock.set(expiry)
			var gone *tree.ExpiredError
			if err := views[0].CheckRetention(); !errors.As(err, &gone) || !gone.ExpiredAt.Equal(expiry) {
				t.Fatalf("at the expiry: %v, want expired at %s", err, expiry)
			}
			// The dates older than the retention are folded to one per asset.
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "6", "77777")
			clock.advance(graph.CutRetention)
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "7", "88888")
			// Only commits newer than the retention stay in the history now.
			publishNamed(t, left, leftNode, "binding:left", "path.left", "candidate:left", "8", "99999")
			if len(svc.trimmed) != 0 || len(svc.trimmedExpired) != 2 || len(svc.history) != 2 {
				t.Fatalf("trimmed %d, per asset %d, history %d", len(svc.trimmed), len(svc.trimmedExpired), len(svc.history))
			}
			expired()
		})
	}
}

func TestSessionGraphReadsStayInsideTheSessionScope(t *testing.T) {
	ctx := context.Background()
	request := graph.LensRequest{
		Lens: "lens.equipment_composition", Entry: graph.EntryPoint{Kind: graph.EntryLensRoots},
		Direction: graph.DirectionOutgoing, Depth: 4, PageSize: 64,
	}
	fact := v1.DefinitionRef{Pack: labPack, ID: "thermal.measurement.dhw_temperature", Version: "1.0.0"}
	setup := func(t *testing.T, scope ...v1.AssetID) (*Service, *Input) {
		t.Helper()
		clock := newTestClock()
		svc := openService(t, clock)
		if err := svc.Install(ctx, installationPlan(t)); err != nil {
			t.Fatal(err)
		}
		session := openScoped(t, svc, "unit.one", "asset:unit.one", "source:unit.one", "epoch:unit.one", "1", scope...)
		device := nodeOf(svc, "unit.one")
		observed := observedFact(session.spec, "candidate:dhw.one", "binding:one", "1", "32165", clock.Now(), 10)
		publishFact(t, session, "binding:one", declareFact(device, device, "path.dhw", 30, observed), observed)
		return svc, session.Input().(*Input)
	}
	outside := func(t *testing.T, err error) {
		t.Helper()
		if v1.ErrorIdentifier(err) != v1.DanglingReference || !strings.Contains(err.Error(), "session scope") {
			t.Fatalf("read outside the session scope = %v", err)
		}
	}
	siteOf := func(t *testing.T, view View) v1.ResourceID {
		t.Helper()
		snap, ok := snapOf(view.Members, installationAsset)
		if !ok || len(snap.Resources) == 0 {
			t.Fatal("no installation resource")
		}
		return snap.Resources[0].ResourceID
	}

	t.Run("broader member", func(t *testing.T) {
		svc, in := setup(t, "asset:unit.one")
		broad, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range []graph.CutRef{{}, broad.Ref} {
			_, err := in.RetrieveLens(ctx, ref, request)
			outside(t, err)
			_, err = in.SumMembers(ctx, ref, request, fact, siteOf(t, broad))
			outside(t, err)
		}
		own, err := in.Capture(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range []graph.CutRef{{}, own.Ref, {CutID: own.Ref.CutID}} {
			if page, err := in.RetrieveLens(ctx, ref, request); err != nil || page.Cut.CutID != own.Ref.CutID {
				t.Fatalf("read of the session's own cut %+v: %v", page.Cut, err)
			}
		}
		// An unscoped session reads the broad capture.
		wide := openPlain(t, svc, "unit.wide", "asset:unit.one", "source:wide", "epoch:wide", "1").Input()
		if _, err := wide.(*Input).RetrieveLens(ctx, broad.Ref, request); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("broader omission", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			scope   []v1.AssetID
			allowed bool
		}{
			{"omitted asset outside", []v1.AssetID{installationAsset, "asset:unit.one"}, false},
			{"omitted asset inside", []v1.AssetID{installationAsset, "asset:unit.one", "asset:unit.two"}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				svc, in := setup(t, tc.scope...)
				openPlain(t, svc, "unit.two", "asset:unit.two", "source:unit.two", "epoch:unit.two", "1")
				view, err := svc.CaptureView(ctx, driver.Filter{})
				if err != nil || len(view.Omissions) != 1 {
					t.Fatalf("omissions %v %v", view.Omissions, err)
				}
				_, err = in.RetrieveLens(ctx, view.Ref, request)
				if !tc.allowed {
					outside(t, err)
				} else if err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

// A declaration restored from the journal stops with the generation that
// published it, and with no other.
func TestRestoredDeclarationStopsWithItsGeneration(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	id := instanceOf("unit.alpha")
	store := life.NewMemoryStore()
	registerIDs(t, store, false, id)
	svc.BindRecovery(store)
	node := memberNode(t, svc, "unit.alpha", "slot.alpha")
	session := openPlain(t, svc, "unit.alpha", "asset:alpha", "source:alpha", "epoch:alpha", "1")
	fact := keepFresh(observedFact(session.spec, "candidate:alpha", "binding:alpha", "1", "32165", clock.Now(), 100))
	source := declareFact(node, node, "path.alpha", 30, fact)
	publishFact(t, session, "binding:alpha", source, fact)

	restored := openService(t, clock)
	memberNode(t, restored, "unit.alpha", "slot.alpha")
	again := openPlain(t, restored, "unit.alpha", "asset:alpha", "source:alpha", "epoch:alpha", "1")
	if err := restored.BindRecovery(life.NewMemoryStore()).Restore(ctx, store.Recovery()); err != nil {
		t.Fatal(err)
	}
	disposition := func() sources.Disposition {
		t.Helper()
		view, err := restored.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		return sourceState(restored.Element(source.For, view), "path.alpha").Disposition
	}
	for _, other := range []struct {
		source     v1.SourceID
		epoch      v1.SourceEpochID
		generation v1.Uint64
	}{
		{"source:other", "epoch:alpha", "1"},
		{"source:alpha", "epoch:other", "1"},
		{"source:alpha", "epoch:alpha", "2"},
	} {
		restored.mu.Lock()
		restored.stopGeneration(other.source, other.epoch, other.generation)
		restored.mu.Unlock()
		if got := disposition(); got != sources.DispositionCurrent {
			t.Fatalf("stopping %+v changed the restored source to %s", other, got)
		}
	}
	again.Fence()
	if got := disposition(); got != sources.DispositionStopped {
		t.Fatalf("restored source after its generation stopped: %s", got)
	}
}

func TestFormulaInputCandidateBelongsToItsSubject(t *testing.T) {
	ctx := context.Background()
	type input struct {
		name      string
		subject   driver.NodeRef
		candidate v1.CandidateID
		revision  v1.Uint64
		found     bool
	}
	resolve := func(t *testing.T, svc *Service, session *Session, cases []input) {
		t.Helper()
		view, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		session.Pin(view.Ref)
		other := view.Ref
		other.CutID = digestOf("cut.other")
		if _, found := session.resolveInput(driver.InputRef{At: other, Subject: cases[0].subject, Candidate: cases[0].candidate, Revision: cases[0].revision}); found {
			t.Error("another cut than the pinned one: found true, want false")
		}
		for _, tc := range cases {
			got, found := session.resolveInput(driver.InputRef{At: view.Ref, Subject: tc.subject, Candidate: tc.candidate, Revision: tc.revision})
			if found != tc.found || found && got.Candidate.CandidateID != tc.candidate {
				t.Errorf("%s: found %v, want %v", tc.name, found, tc.found)
			}
		}
	}
	for _, shared := range []bool{false, true} {
		name := "subjects with their own facts"
		if shared {
			name = "subjects with the same fact"
		}
		t.Run(name, func(t *testing.T) {
			clock := newTestClock()
			svc := openService(t, clock)
			a := memberNode(t, svc, "unit.pair", "slot.a")
			b := memberNode(t, svc, "unit.pair", "slot.b")
			session := openPlain(t, svc, "unit.pair", "asset:pair", "source:pair", "epoch:pair", "1")
			factA := keepFresh(observedFact(session.spec, "candidate:a", "binding:pair", "1", "11111", clock.Now(), 100))
			factB := keepFresh(observedFact(session.spec, "candidate:b", "binding:pair", "1", "22222", clock.Now(), 100))
			if !shared {
				factB = retitle(factB, "thermal.measurement.air_temperature", "candidate:b")
			}
			// Sampled by no source: only its key's declarations associate it.
			unsampled := keepFresh(observedFact(session.spec, "candidate:c", "binding:pair", "1", "33333", clock.Now(), 100))
			sourceA := declareFact(a, a, "path.a", 30, factA)
			sourceB := declareFact(b, b, "path.b", 30, factB)
			publishFact(t, session, "binding:pair", sourceA, factA)
			commit(t, session, func(batch *v1.PublicationBatch) {
				batch.FactUpserts = []v1.FactCandidate{factB, unsampled}
			}, func(tx *transaction) {
				if err := tx.DeclareSource(sourceB); err != nil {
					t.Fatal(err)
				}
				if err := tx.StageSample(driver.Sample{From: sourceB, Candidate: factB}); err != nil {
					t.Fatal(err)
				}
			})
			resolve(t, svc, session, []input{
				{"own candidate of a", a, "candidate:a", "1", true},
				{"own candidate of b", b, "candidate:b", "1", true},
				{"a's candidate for b", b, "candidate:a", "1", false},
				{"b's candidate for a", a, "candidate:b", "1", false},
				{"other bridge", driver.NodeRef{Bridge: "bridge.other", ID: a.ID}, "candidate:a", "1", false},
				{"other resource", driver.NodeRef{Bridge: a.Bridge, ID: "resource:other"}, "candidate:a", "1", false},
				{"absent candidate", a, "candidate:absent", "1", false},
				{"other revision", a, "candidate:a", "2", false},
				{"unsampled, only declaring subject", a, "candidate:c", "1", !shared},
				{"unsampled, not declaring the fact", b, "candidate:c", "1", false},
			})
		})
	}
	t.Run("subject named by the key", func(t *testing.T) {
		clock := newTestClock()
		svc := openService(t, clock)
		if err := svc.Install(ctx, installationPlan(t)); err != nil {
			t.Fatal(err)
		}
		session := openPlain(t, svc, "unit.one", "asset:unit.one", "source:unit.one", "epoch:unit.one", "1")
		keyed := func(id, resource string) v1.FactCandidate {
			fact := keepFresh(observedFact(session.spec, id, "binding:one", "1", "11111", clock.Now(), 100))
			fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.dhw", Value: v1.Value{Kind: v1.ValueText, Text: textPointer(resource)}}}
			return fact
		}
		commit(t, session, func(batch *v1.PublicationBatch) {
			batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "registry:one")}
			batch.BindingUpserts = []v1.NativeBinding{bindingOf(session.spec, "binding:one", "native:one")}
			batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(session.spec, "binding:one", "basis:one", nil)}
			batch.FactUpserts = []v1.FactCandidate{keyed("candidate:a", "resource:a"), keyed("candidate:b", "resource:b")}
			slices.SortFunc(batch.FactUpserts, func(x, y v1.FactCandidate) int { return strings.Compare(string(x.CandidateID), string(y.CandidateID)) })
		}, nil)
		bridge := nodeOf(svc, "unit.one").Bridge
		a := driver.NodeRef{Bridge: bridge, ID: "resource:a"}
		b := driver.NodeRef{Bridge: bridge, ID: "resource:b"}
		resolve(t, svc, session, []input{
			{"named by its key", a, "candidate:a", "1", true},
			{"named by the other key", b, "candidate:b", "1", true},
			{"a's candidate for b", b, "candidate:a", "1", false},
			{"b's candidate for a", a, "candidate:b", "1", false},
			{"other bridge", driver.NodeRef{Bridge: "bridge.other", ID: "resource:a"}, "candidate:a", "1", false},
		})
	})
	t.Run("resource of the member is not an association", func(t *testing.T) {
		clock := newTestClock()
		svc, session, device := factService(t, clock)
		publishRevision(t, session, device, "1", "11111", clock.Now())
		snap := assetSnap(t, svc, "asset:unit.one")
		snap.Resources = append(snap.Resources, v1.Resource{ResourceID: "resource:bystander"})
		ref := driver.InputRef{Subject: driver.NodeRef{Bridge: device.Bridge, ID: "resource:bystander"}, Candidate: "candidate:dhw.one", Revision: "1"}
		if homes(View{}, snap, ref) {
			t.Fatal("a resource held beside the candidate became its subject")
		}
	})
}

func TestCapturedRoutesAreDetachedFromTheRetainedView(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	fact := keepFresh(observedFact(session.spec, "candidate:dhw.one", "binding:one", "1", "32165", clock.Now(), 100))
	source := declareFact(device, device, "path.dhw", 30, fact)
	low, high, step := kelvinQuantity("30001", -2), kelvinQuantity("34001", -2), kelvinQuantity("51", -2)
	route := driver.SettingRoute{
		For:       source.For,
		Owner:     driver.SourceRef{For: source.For, Producer: device, PathKey: "path.dhw"},
		Operation: v1.DefinitionRef{Pack: labPack, ID: "thermal.operation.set_temperature", Version: "1.0.0"},
		Limits:    &driver.ValueLimits{Min: &low, Max: &high, Step: &step, Origin: driver.LimitSpecification, Evidence: []v1.EvidenceRef{testEvidence("limits")}},
		Route: operation.Route{
			CapabilityInstance: "cap:fixture", ServiceInstance: "service:fixture", BindingID: "binding:one",
			SourceID: session.spec.Source, SourceEpochID: session.spec.Epoch, DriverGeneration: session.spec.Generation,
		},
	}
	publishFact(t, session, "binding:one", source, fact)
	fact.Revision = "2"
	revised := kelvinQuantity("32265", -2)
	fact.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &revised}
	commit(t, session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{fact} }, func(tx *transaction) {
		if err := tx.DeclareSettingRoute(route); err != nil {
			t.Fatal(err)
		}
	})
	cut, err := svc.Capture(ctx, driver.Filter{})
	if err != nil || len(cut.SettingRoutes) != 1 {
		t.Fatalf("routes %d %v", len(cut.SettingRoutes), err)
	}
	want, err := cloneValue(cut.SettingRoutes)
	if err != nil {
		t.Fatal(err)
	}
	limits := cut.SettingRoutes[0].Limits
	limits.Origin = driver.LimitDeviceQuery
	limits.Min.Number.Coefficient, limits.Max.Number.Coefficient, limits.Step.Number.Coefficient = "1", "2", "3"
	limits.Evidence[0] = testEvidence("edited")
	held, err := svc.Lookup(ctx, cut.Ref)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(held.Routes, want) {
		t.Fatalf("an edit of a returned cut changed the retained routes: %+v", held.Routes[0].Limits)
	}
}

func TestRecoveryKeepsTheDeclaredRetirementReplay(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	id := instanceOf("unit.retire")
	store := life.NewMemoryStore()
	registerIDs(t, store, false, id)
	svc := openService(t, clock)
	svc.BindRecovery(store)
	session := openPlain(t, svc, "unit.retire", "asset:retire", "source:retire", "epoch:retire", "1")
	declared := func(candidate, resource string) v1.FactCandidate {
		fact := keepFresh(observedFact(session.spec, candidate, "binding:retire", "1", "32165", clock.Now(), 100))
		fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.dhw", Value: v1.Value{Kind: v1.ValueText, Text: textPointer(resource)}}}
		certification := testEvidence(candidate)
		certification.Kind = v1.EvidenceKindCertification
		fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
		fact.Quality.Assertion = v1.AssertionInferred
		fact.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + candidate), Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{certification}}
		fact.Evidence = []v1.EvidenceRef{certification}
		return fact
	}
	first, second := declared("candidate:first", "resource:first"), declared("candidate:second", "resource:second")
	commit(t, session, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "registry:retire")}
		b.FactUpserts = []v1.FactCandidate{first, second}
	}, nil)
	prepared, err := session.Prepare(nil)
	if err != nil {
		t.Fatal(err)
	}
	requests := []declaredRetirement{{key: first.Key, id: first.CandidateID}, {key: second.Key, id: second.CandidateID}}
	retire := func(session *Session, batch v1.PublicationBatch, requests []declaredRetirement) error {
		tx, err := session.Begin(ctx)
		if err != nil {
			return err
		}
		concrete := tx.(*transaction)
		if err := concrete.Stage(batch); err != nil {
			return err
		}
		for _, request := range requests {
			if err := concrete.RetireOwnedDeclaredCandidate(request.key, request.id); err != nil {
				return err
			}
		}
		return concrete.Commit(ctx)
	}
	if err := retire(session, prepared, requests); err != nil {
		t.Fatal(err)
	}

	restore := func(material *life.RecoveryMaterial) (*Service, *Session, *life.MemoryStore) {
		t.Helper()
		next := life.NewMemoryStore()
		registerIDs(t, next, false, id)
		restored := openService(t, clock)
		session := openPlain(t, restored, "unit.retire", "asset:retire", "source:retire", "epoch:retire", "1")
		if err := restored.BindRecovery(next).Restore(ctx, material); err != nil {
			t.Fatal(err)
		}
		return restored, session, next
	}
	restored, again, next := restore(store.Recovery())
	position := restored.positionUnsafe()

	change := func(edit func(*v1.FactKey)) []declaredRetirement {
		out := slices.Clone(requests)
		out[1].key.Dimensions = slices.Clone(out[1].key.Dimensions)
		edit(&out[1].key)
		return out
	}
	otherCandidate := slices.Clone(requests)
	otherCandidate[1].id = "candidate:other"
	otherBatch := prepared
	otherBatch.ObservedAt = wallPoint(clock.Now().Add(time.Second))
	if otherBatch.BatchDigest, err = otherBatch.ComputedDigest(); err != nil {
		t.Fatal(err)
	}
	otherOwner := openPlain(t, restored, "unit.other", "asset:retire", "source:retire", "epoch:retire", "1")
	for _, tc := range []struct {
		name     string
		session  *Session
		batch    v1.PublicationBatch
		requests []declaredRetirement
	}{
		{"pack ID", again, prepared, change(func(k *v1.FactKey) { k.PackID = "helianthus.pack.synthetic" })},
		{"pack version", again, prepared, change(func(k *v1.FactKey) { k.PackVersion = "1.0.1" })},
		{"fact ID", again, prepared, change(func(k *v1.FactKey) { k.FactID = "thermal.measurement.air_temperature" })},
		{"dimension ID", again, prepared, change(func(k *v1.FactKey) { k.Dimensions[0].ID = "thermal.dimension.zone" })},
		{"dimension value", again, prepared, change(func(k *v1.FactKey) { k.Dimensions[0].Value.Text = textPointer("resource:other") })},
		{"candidate", again, prepared, otherCandidate},
		{"fewer requests", again, prepared, requests[:1]},
		{"prepared digest", again, otherBatch, requests},
		{"issuing owner", otherOwner, prepared, requests},
	} {
		if got := v1.ErrorIdentifier(retire(tc.session, tc.batch, tc.requests)); got != v1.SequenceConflict {
			t.Errorf("%s: %q, want %q", tc.name, got, v1.SequenceConflict)
		}
	}
	if err := retire(again, prepared, requests); err != nil {
		t.Fatalf("exact replay after restart: %v", err)
	}
	if restored.positionUnsafe() != position {
		t.Fatal("the replayed retirement advanced the cursor")
	}
	// The journal now holds the replay too; a further restart keeps it.
	_, third, _ := restore(next.Recovery())
	if err := retire(third, prepared, requests); err != nil {
		t.Fatalf("exact replay after a second restart: %v", err)
	}
}
