package runtime

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

const (
	admissionSchema driver.SchemaRef = "schema.test.typed"
	admissionScope  driver.ScopeID   = "scope.test"
	admissionLeft   v1.AssetID       = "asset:left"
	admissionRight  v1.AssetID       = "asset:right"
)

// interleavedCuts is the host's cut source with one step placed after the
// caller stated its claim and immediately before the admission compares it.
type interleavedCuts struct {
	*hostCuts
	before   func()
	captures int
}

func (c *interleavedCuts) Capture(ctx context.Context, filter driver.Filter) (tree.CutView, error) {
	c.captures++
	return c.hostCuts.Capture(ctx, filter)
}

func (c *interleavedCuts) HoldCut(expected tree.CutCondition) (func(), error) {
	if c.before != nil {
		c.before()
	}
	return c.hostCuts.HoldCut(expected)
}

// admissionRig is a native method with both callbacks on a tree over the real
// cut service.
type admissionRig struct {
	t      *testing.T
	svc    *Service
	cuts   *interleavedCuts
	tree   *tree.Tree
	cut    *tree.TreeCut
	method tree.MethodRef
	typed  *tree.TypedMethod
	calls  atomic.Int32
	during func() // runs inside the driver callback
}

func newAdmissionRig(t *testing.T, svc *Service) *admissionRig {
	t.Helper()
	r := &admissionRig{t: t, svc: svc, cuts: &interleavedCuts{hostCuts: &hostCuts{svc: svc}}}
	var err error
	r.tree, err = tree.New(tree.Config{
		Registry: tree.RegistryConfig{Installation: "installation.test", Bridge: "bridge.test", Incarnation: "incarnation.test", Lifecycle: &hostLifecycle{}},
		Cuts:     r.cuts, Operations: &hostOperations{},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.register(r.tree)
	return r
}

func (r *admissionRig) register(tr *tree.Tree) {
	r.t.Helper()
	if err := tr.Registry.Reserve(driver.Namespace{Owner: testKind, Key: "ns.test"}, []driver.InstanceKey{"unit.native"}); err != nil {
		r.t.Fatal(err)
	}
	registry, err := tr.Registry.Bind("ns.test", "unit.native", 1)
	if err != nil {
		r.t.Fatal(err)
	}
	call := func(context.Context, []byte) ([]byte, error) {
		r.calls.Add(1)
		if r.during != nil {
			r.during()
		}
		return []byte("done"), nil
	}
	spec := driver.MethodSpec{Local: "settings", Schema: "schema.test", Scope: admissionScope}
	if err := registry.MethodWithTypedBinding(registry.Root(), spec, call, driver.TypedCallBinding{Schema: admissionSchema, Call: call}); err != nil {
		r.t.Fatal(err)
	}
	node, err := tree.ParseNodePath("/" + string(registry.Root().ID))
	if err != nil {
		r.t.Fatal(err)
	}
	segment, err := tree.NativeSegment("ns.test", spec.Local)
	if err != nil {
		r.t.Fatal(err)
	}
	r.method = tree.Ref(tree.Key{Node: node, Facet: tree.KeywordMethods, Domain: tree.KeywordNative, Segment: segment}.String())
	if r.typed, err = tr.BindTypedMethod(r.method, admissionScope, admissionSchema); err != nil {
		r.t.Fatal(err)
	}
	if r.cut, err = tr.Capture(context.Background(), tree.CutOptions{}); err != nil {
		r.t.Fatal(err)
	}
}

// claim is the condition of a reader that captured the scope.
func (r *admissionRig) claim(assets ...v1.AssetID) tree.CutCondition {
	r.t.Helper()
	scope := driver.Filter{Assets: assets}
	view, err := r.svc.CaptureView(context.Background(), scope)
	if err != nil {
		r.t.Fatal(err)
	}
	return tree.CutCondition{CutID: view.Ref.CutID, Scope: scope}
}

func (r *admissionRig) prepare() tree.Prepared {
	r.t.Helper()
	prepared, err := r.tree.Prepare(context.Background(), r.cut.ID(), r.method, tree.Input{Encoded: []byte("input")})
	if err != nil {
		r.t.Fatal(err)
	}
	return prepared
}

func (r *admissionRig) callTyped(condition tree.CutCondition) error {
	_, err := r.typed.InvokeExpecting(context.Background(), r.cut, []byte("input"), condition)
	return err
}

func (r *admissionRig) callManual(prepared tree.Prepared, condition tree.CutCondition) (tree.Receipt, error) {
	return r.tree.Call(context.Background(), prepared, tree.CallOptions{ExpectedCut: &condition})
}

// check calls both forms and expects both to be admitted or both refused.
func (r *admissionRig) check(condition tree.CutCondition, admitted bool) {
	r.t.Helper()
	before := r.calls.Load()
	typed := r.callTyped(condition)
	receipt, manual := r.callManual(r.prepare(), condition)
	calls := r.calls.Load() - before
	if admitted {
		if typed != nil || manual != nil || receipt.ID == "" || calls != 2 {
			r.t.Fatalf("admission = %v, %v with %d native calls", typed, manual, calls)
		}
		return
	}
	if !errors.Is(typed, tree.ErrCutCondition) || !errors.Is(manual, tree.ErrCutCondition) || receipt.ID != "" || calls != 0 {
		r.t.Fatalf("refusal = %v, %v with receipt %q and %d native calls", typed, manual, receipt.ID, calls)
	}
}

func (r *admissionRig) position() uint64 {
	r.svc.mu.Lock()
	defer r.svc.mu.Unlock()
	return r.svc.position
}

// admissionHome publishes resources of one asset.
type admissionHome struct {
	t       *testing.T
	session *Session
}

func openAdmissionHome(t *testing.T, svc *Service, asset v1.AssetID) *admissionHome {
	t.Helper()
	name := string(asset)[len("asset:"):]
	session, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: driver.InstanceKey("unit." + name), Asset: asset,
		Source: v1.SourceID("source:" + name), Epoch: v1.SourceEpochID("epoch:" + name), Generation: "1", Graph: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := &admissionHome{t: t, session: session}
	commit(t, session, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, name)}
		b.ResourceUpserts = h.resources(name + ".first")
	}, nil)
	return h
}

func (h *admissionHome) resources(name string) []v1.Resource {
	return ownedVehicle(h.session.spec.Asset, h.session.spec.Source, name).ResourceUpserts
}

func (h *admissionHome) publishErr(name string) error {
	return commitErr(h.session, func(b *v1.PublicationBatch) { b.ResourceUpserts = h.resources(name) }, nil)
}

func (h *admissionHome) publish(name string) {
	h.t.Helper()
	if err := h.publishErr(name); err != nil {
		h.t.Fatal(err)
	}
}

// A publication lands after the last capture and immediately before the
// admission. Nothing captures in between, so the newest retained capture is
// still the claimed cut.
func TestCutConditionRefusesAPublicationWithoutACapture(t *testing.T) {
	for _, form := range []string{"typed", "manual"} {
		t.Run(form, func(t *testing.T) {
			svc := openService(t, newTestClock())
			left := openAdmissionHome(t, svc, admissionLeft)
			openAdmissionHome(t, svc, admissionRight)
			r := newAdmissionRig(t, svc)
			prepared := r.prepare()
			claim := r.claim()
			captures, position := r.cuts.captures, r.position()
			r.cuts.before = func() { left.publish("left.second") }

			var err error
			var receipt tree.Receipt
			if form == "typed" {
				err = r.callTyped(claim)
			} else {
				receipt, err = r.callManual(prepared, claim)
			}
			if !errors.Is(err, tree.ErrCutCondition) || receipt.ID != "" || r.calls.Load() != 0 {
				t.Fatalf("stale call = %v with receipt %q and %d native calls", err, receipt.ID, r.calls.Load())
			}
			if r.position() != position+1 || r.cuts.captures != captures || svc.newest != claim.CutID {
				t.Fatalf("position %d -> %d, captures %d -> %d, newest is the claim: %t", position, r.position(), captures, r.cuts.captures, svc.newest == claim.CutID)
			}

			// The refused handle is unused: it is admitted under a current claim.
			r.cuts.before = nil
			if receipt, err = r.callManual(prepared, r.claim()); err != nil || receipt.ID == "" || r.calls.Load() != 1 {
				t.Fatalf("call under the current cut = %+v, %v with %d native calls", receipt, err, r.calls.Load())
			}
		})
	}
}

func TestCutConditionComparesIdentityInItsScope(t *testing.T) {
	svc := openService(t, newTestClock())
	openAdmissionHome(t, svc, admissionLeft)
	right := openAdmissionHome(t, svc, admissionRight)
	r := newAdmissionRig(t, svc)
	whole, narrow := r.claim(), r.claim(admissionLeft)
	r.check(whole, true)
	r.check(narrow, true)
	r.check(tree.CutCondition{CutID: narrow.CutID}, false)
	r.check(tree.CutCondition{CutID: whole.CutID, Scope: narrow.Scope}, false)
	r.check(tree.CutCondition{CutID: narrow.CutID, Scope: driver.Filter{Assets: []v1.AssetID{admissionRight}}}, false)

	// A commit outside the scope moves the position and not the identity.
	position := r.position()
	right.publish("right.second")
	if r.position() != position+1 {
		t.Fatalf("position %d -> %d", position, r.position())
	}
	r.check(narrow, true)
	r.check(whole, false)

	// An asset that joins the scope changes its membership.
	whole = r.claim()
	r.check(whole, true)
	openAdmissionHome(t, svc, "asset:third")
	r.check(whole, false)
	r.check(narrow, true)

	// An asset that recovery withholds leaves it.
	whole = r.claim()
	svc.mu.Lock()
	svc.hidden["asset:third"] = true
	svc.mu.Unlock()
	r.check(whole, false)
	r.check(r.claim(), true)
}

func TestCutConditionCoversEveryIdentityField(t *testing.T) {
	svc := openService(t, newTestClock())
	openAdmissionHome(t, svc, admissionLeft)
	openAdmissionHome(t, svc, admissionRight)
	r := newAdmissionRig(t, svc)
	view, err := svc.CaptureView(context.Background(), driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*committedCut)
	}{
		{"unchanged", nil},
		{"contract", func(c *committedCut) { c.Contract = "helianthus.semantic.other/v1" }},
		{"asset", func(c *committedCut) { c.Members[0].AssetID = "asset:earlier" }},
		{"snapshot", func(c *committedCut) { c.Members[1].SnapshotID = c.Members[0].SnapshotID }},
		{"fewer members", func(c *committedCut) { c.Members = c.Members[:1] }},
		{"more members", func(c *committedCut) {
			c.Members = append(c.Members, graph.CutMember{AssetID: "asset:zulu", SnapshotID: c.Members[0].SnapshotID})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.t = t
			identity := committedCut{Contract: graph.CutContract, Members: slices.Clone(view.Ref.Members)}
			if tc.mutate != nil {
				tc.mutate(&identity)
			}
			id, err := v1.DigestRecord(identity)
			if err != nil {
				t.Fatal(err)
			}
			if (id == view.Ref.CutID) != (tc.mutate == nil) {
				t.Fatalf("identity %s for cut %s", id, view.Ref.CutID)
			}
			r.check(tree.CutCondition{CutID: id}, tc.mutate == nil)
		})
	}
}

// A cut identifies every snapshot it read, including the members excluded for
// a duplicate identity, and an installation without a snapshot has a cut too.
func TestCutConditionMatchesExcludedAndEmptyCuts(t *testing.T) {
	svc := openService(t, newTestClock())
	r := newAdmissionRig(t, svc)
	empty := r.claim()
	r.check(empty, true)
	left := openAdmissionHome(t, svc, admissionLeft)
	right := openAdmissionHome(t, svc, admissionRight)
	r.check(empty, false)
	left.publish("shared")
	right.publish("shared")
	view, err := svc.CaptureView(context.Background(), driver.Filter{})
	if err != nil || len(view.Cut.Excluded()) != 2 || len(view.Members) != 0 {
		t.Fatalf("excluded %v, visible %d, %v", view.Cut.Excluded(), len(view.Members), err)
	}
	r.check(tree.CutCondition{CutID: view.Ref.CutID}, true)
	left.publish("left.second")
	r.check(tree.CutCondition{CutID: view.Ref.CutID}, false)
}

// The admission holds no lock while the driver runs: a commit completes inside
// the callback, and the admitted call still finishes.
func TestCutConditionLetsPublicationsRunAfterAdmission(t *testing.T) {
	svc := openService(t, newTestClock())
	left := openAdmissionHome(t, svc, admissionLeft)
	r := newAdmissionRig(t, svc)
	names := []string{"left.second", "left.third"}
	r.during = func() {
		name := names[0]
		names = names[1:]
		done := make(chan error, 1)
		go func() { done <- left.publishErr(name) }()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(30 * time.Second):
			t.Error("a publication waits for the running native call")
		}
	}
	first := r.claim()
	if err := r.callTyped(first); err != nil {
		t.Fatal(err)
	}
	r.check(first, false)
	second := r.claim()
	receipt, err := r.callManual(r.prepare(), second)
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := r.tree.Outcome(context.Background(), receipt.ID)
	if err != nil || string(outcome.Native) != "done" || outcome.Error != "" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	r.check(second, false)
	if r.calls.Load() != 2 {
		t.Fatalf("%d native calls", r.calls.Load())
	}
}

// Conditional calls race with commits and captures. Every admission compares
// with the state no commit can change until it is released.
func TestCutConditionUnderConcurrentPublication(t *testing.T) {
	svc := openService(t, newTestClock())
	left := openAdmissionHome(t, svc, admissionLeft)
	r := newAdmissionRig(t, svc)
	const rounds = 12
	published := make(chan error, 1)
	go func() {
		for i := range rounds {
			if err := left.publishErr("left.round-" + string(rune('a'+i))); err != nil {
				published <- err
				return
			}
		}
		published <- nil
	}()
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range rounds {
				view, err := svc.CaptureView(context.Background(), driver.Filter{})
				if err != nil {
					t.Error(err)
					return
				}
				switch err := r.callTyped(tree.CutCondition{CutID: view.Ref.CutID}); {
				case err == nil:
					admitted.Add(1)
				case !errors.Is(err, tree.ErrCutCondition):
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if admitted.Load() != r.calls.Load() {
		t.Fatalf("%d admissions, %d native calls", admitted.Load(), r.calls.Load())
	}
	r.check(r.claim(), true)
}

// The assembled host answers conditions itself, for ordinary and for related
// host-owned commits through its durable journal.
func TestHostAnswersCutConditions(t *testing.T) {
	ctx := context.Background()
	rt := openOwnedRuntime(t, t.TempDir(), ownedOptions())
	publisher := openOwned(t, rt, ownedSource)
	if err := publisher.Publish(ctx, ownedVehicle(ownedHomeA, ownedSource, "vehicle.a")); err != nil {
		t.Fatal(err)
	}
	r := &admissionRig{t: t, svc: rt.svc, tree: rt.Tree()}
	r.register(rt.Tree())
	cut, err := rt.Cut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cut.Close()
	whole, home := tree.CutCondition{CutID: cut.Ref.CutID}, r.claim(ownedHomeA)
	r.check(whole, true)
	r.check(home, true)
	if err := publisher.Publish(ctx, ownedVehicle(ownedHomeB, ownedSource, "vehicle.b")); err != nil {
		t.Fatal(err)
	}
	r.check(whole, false)
	r.check(home, true)
	whole = r.claim()
	related, err := publisher.Stage(ctx, ownedVehicle(ownedHomeA, ownedSource, "vehicle.c"), ownedVehicle(ownedHomeB, ownedSource, "vehicle.d"))
	if err != nil {
		t.Fatal(err)
	}
	r.check(whole, true)
	if err := related.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r.check(whole, false)
	r.check(home, false)
	r.check(r.claim(), true)
}

// The caller ends while the call waits for the host's own commit lock, and the
// unchanged cut is released afterwards.
func TestCutConditionRefusesACallerThatEndedInTheWait(t *testing.T) {
	for _, want := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, form := range []string{"typed", "manual"} {
			t.Run(want.Error()+"/"+form, func(t *testing.T) {
				svc := openService(t, newTestClock())
				openAdmissionHome(t, svc, admissionLeft)
				r := newAdmissionRig(t, svc)
				prepared, claim := r.prepare(), r.claim()
				caller, cancel := context.WithCancel(context.Background())
				if want == context.DeadlineExceeded {
					caller, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
				}
				defer cancel()
				waiting := make(chan struct{})
				r.cuts.before = func() { close(waiting) }
				svc.mu.Lock()
				var receipt tree.Receipt
				var err error
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					if form == "typed" {
						_, err = r.typed.InvokeExpecting(caller, r.cut, []byte("input"), claim)
					} else {
						receipt, err = r.tree.Call(caller, prepared, tree.CallOptions{ExpectedCut: &claim})
					}
				}()
				<-waiting
				if want == context.Canceled {
					cancel()
				}
				<-caller.Done()
				svc.mu.Unlock()
				<-finished
				if !errors.Is(err, want) || receipt != (tree.Receipt{}) || r.calls.Load() != 0 {
					t.Fatalf("ended call = %+v, %v with %d native calls", receipt, err, r.calls.Load())
				}
				r.cuts.before = nil
				if now := r.claim(); now.CutID != claim.CutID {
					t.Fatalf("the cut changed: %s -> %s", claim.CutID, now.CutID)
				}
				if receipt, err = r.callManual(prepared, claim); err != nil || receipt.ID == "" || r.calls.Load() != 1 {
					t.Fatalf("call under the same cut = %+v, %v with %d native calls", receipt, err, r.calls.Load())
				}
			})
		}
	}
}
