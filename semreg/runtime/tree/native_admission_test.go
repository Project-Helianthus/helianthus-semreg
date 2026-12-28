package tree_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// holdingCuts adds the optional cut admission to the synthetic source. commits
// is the lock its publications take.
type holdingCuts struct {
	*fakeCuts
	commits   sync.Mutex
	before    func() // before the comparison, no lock held
	held      func() // after a successful comparison, commits held
	releasing func() // at release, commits still held
	holds     int
	releases  int
}

func (h *holdingCuts) HoldCut(expected tree.CutCondition) (func(), error) {
	if h.before != nil {
		h.before()
	}
	h.commits.Lock()
	h.mu.Lock()
	var snaps []semreg.Snapshot
	for id, spec := range h.assets {
		if len(expected.Scope.Assets) == 0 || slices.Contains(expected.Scope.Assets, id) {
			snaps = append(snaps, spec.snapshot(h.t))
		}
	}
	h.mu.Unlock()
	cut, err := graph.AssembleCut(snaps, h.catalog, graph.CutComplete)
	if err == nil && cut.ID() != expected.CutID {
		err = errors.New("another cut is committed")
	}
	if err != nil {
		h.commits.Unlock()
		return nil, err
	}
	h.holds++
	if h.held != nil {
		h.held()
	}
	return func() {
		h.releases++
		if h.releasing != nil {
			h.releasing()
		}
		h.commits.Unlock()
	}, nil
}

// admissionWorld has one native method with both callbacks and two assets.
type admissionWorld struct {
	*world
	cuts     *holdingCuts
	registry *tree.InstanceRegistry
	spec     driver.MethodSpec
	method   tree.MethodRef
	owner    *sharedMethod
	typed    *tree.TypedMethod
	cut      *tree.TreeCut
	claim    tree.CutCondition
}

func newAdmissionWorld(t *testing.T) *admissionWorld {
	t.Helper()
	w := &admissionWorld{world: newWorld(t), spec: methodSpec("settings"), owner: &sharedMethod{result: []byte("typed-result")}}
	w.cuts = &holdingCuts{fakeCuts: w.world.cuts}
	tr, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: installation, Bridge: bridge, Incarnation: incarnation, Lifecycle: w.life},
		Cuts:       w.cuts,
		Operations: w.ops,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.tree = tr
	w.cuts.add(siteAsset("asset:a", "site-a"))
	w.cuts.add(siteAsset("asset:b", "site-b"))
	w.reserve("kind_a", "ns_a", "inst.1")
	w.registry = w.bind("ns_a", "inst.1", 1)
	if err := w.owner.register(nativeOnlySession{native: w.registry}, w.registry.Root(), w.spec); err != nil {
		t.Fatal(err)
	}
	w.method = nativeRef(t, "ns_a", mustPath(t, w.registry.Root()), tree.KeywordMethods, string(w.spec.Local))
	w.typed = bindTyped(t, w.tree, w.method, w.spec.Scope, typedSchema)
	w.cut = w.capture()
	w.claim = w.claimOf(driver.Filter{})
	return w
}

// claimOf is the condition a reader of the scope states.
func (w *admissionWorld) claimOf(scope driver.Filter) tree.CutCondition {
	w.t.Helper()
	view, err := w.cuts.build(scope)
	if err != nil {
		w.t.Fatal(err)
	}
	return tree.CutCondition{CutID: view.Ref.CutID, Scope: scope}
}

func (w *admissionWorld) prepare() tree.Prepared {
	w.t.Helper()
	prepared, err := w.tree.Prepare(ctx, w.cut.ID(), w.method, tree.Input{Encoded: []byte("read")})
	if err != nil {
		w.t.Fatal(err)
	}
	return prepared
}

func (w *admissionWorld) receipts() string {
	w.t.Helper()
	index := tree.Ref(tree.Key{
		Node: tree.NodePath{Installation: installation}, Facet: tree.KeywordAttributes,
		Domain: tree.KeywordSem, Segment: mustSegment(w.t, tree.IndexPart, "outcomes"),
	}.String())
	value, err := w.cut.Read(ctx, index, tree.ReadOptions{})
	if err != nil {
		w.t.Fatal(err)
	}
	return string(value.Encoded)
}

// refuse checks that neither call form reaches the driver under the condition,
// and that the prepared handle can still be called afterwards.
func (w *admissionWorld) refuse(condition tree.CutCondition, want error) {
	w.t.Helper()
	before, receipts := w.owner.counts, w.receipts()
	if outcome, err := w.typed.InvokeExpecting(ctx, w.cut, []byte("typed:value"), condition); !errors.Is(err, want) || outcome.Receipt != "" || outcome.Native != nil {
		w.t.Fatalf("typed call = %+v, %v, want %v", outcome, err, want)
	}
	prepared := w.prepare()
	if receipt, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &condition}); !errors.Is(err, want) || receipt != (tree.Receipt{}) {
		w.t.Fatalf("manual call = %+v, %v, want %v", receipt, err, want)
	}
	w.owner.counts.check(w.t, before)
	if after := w.receipts(); after != receipts {
		w.t.Fatalf("a refusal issued a receipt: %s -> %s", receipts, after)
	}
	receipt, err := w.tree.Call(ctx, prepared, tree.CallOptions{})
	if err != nil || receipt.ID == "" {
		w.t.Fatalf("the refused handle was used up: %+v, %v", receipt, err)
	}
}

func TestConditionalNativeCallRefusesUnmatchedEvidence(t *testing.T) {
	w := newAdmissionWorld(t)
	scoped := w.claimOf(driver.Filter{Assets: []semreg.AssetID{"asset:a"}})
	for _, tc := range []struct {
		name      string
		condition tree.CutCondition
	}{
		{"no cut identifier", tree.CutCondition{}},
		{"malformed scope", tree.CutCondition{CutID: w.claim.CutID, Scope: driver.Filter{Assets: []semreg.AssetID{""}}}},
		{"another cut", tree.CutCondition{CutID: evidence("another cut").Digest}},
		{"narrow claim under the whole scope", tree.CutCondition{CutID: scoped.CutID}},
		{"whole claim under a narrow scope", tree.CutCondition{CutID: w.claim.CutID, Scope: scoped.Scope}},
		{"claim of another asset", tree.CutCondition{CutID: scoped.CutID, Scope: driver.Filter{Assets: []semreg.AssetID{"asset:b"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w.world.t, w.t = t, t
			w.refuse(tc.condition, tree.ErrCutCondition)
		})
	}
	w.world.t, w.t = t, t
	if w.cuts.holds != 0 || w.cuts.releases != 0 {
		t.Fatalf("refused conditions held commits: %d, %d", w.cuts.holds, w.cuts.releases)
	}
	for i, condition := range []tree.CutCondition{w.claim, scoped} {
		outcome, err := w.typed.InvokeExpecting(ctx, w.cut, []byte("typed:value"), condition)
		if err != nil {
			t.Fatal(err)
		}
		checkNativeOutcome(t, outcome, "typed-result", "")
		if _, err := w.tree.Call(ctx, w.prepare(), tree.CallOptions{ExpectedCut: &condition}); err != nil {
			t.Fatal(err)
		}
		if want := 2 * (i + 1); w.cuts.holds != want || w.cuts.releases != want {
			t.Fatalf("holds %d, releases %d, want %d", w.cuts.holds, w.cuts.releases, want)
		}
	}
}

func TestConditionalNativeCallRefusesASourceWithoutAdmission(t *testing.T) {
	w := newAdmissionWorld(t)
	plain, err := tree.New(tree.Config{
		Registry:   tree.RegistryConfig{Installation: installation, Bridge: bridge, Incarnation: incarnation, Lifecycle: w.life},
		Cuts:       w.cuts.fakeCuts,
		Operations: w.ops,
	})
	if err != nil {
		t.Fatal(err)
	}
	w.tree = plain
	w.reserve("kind_a", "ns_a", "inst.1")
	w.registry = w.bind("ns_a", "inst.1", 1)
	if err := w.owner.register(nativeOnlySession{native: w.registry}, w.registry.Root(), w.spec); err != nil {
		t.Fatal(err)
	}
	w.typed = bindTyped(t, plain, w.method, w.spec.Scope, typedSchema)
	w.cut = w.capture()
	w.refuse(w.claim, tree.ErrCutCondition)
	outcome, err := w.typed.Invoke(ctx, w.cut, []byte("typed:value"))
	if err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "typed-result", "")
}

func TestSemanticCallRefusesACutCondition(t *testing.T) {
	w := newAdmissionWorld(t)
	prepared, err := w.tree.Prepare(ctx, w.cut.ID(), semanticMethodRef(t, setCurrent), tree.Input{Request: &driver.OperationRequest{Timeout: time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim}); !errors.Is(err, tree.ErrCutCondition) || w.ops.calls != 0 {
		t.Fatalf("semantic call = %v with %d dispatches", err, w.ops.calls)
	}
	if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{}); err != nil || w.ops.calls != 1 {
		t.Fatalf("semantic call without the condition = %v with %d dispatches", err, w.ops.calls)
	}
}

// The cut stays the claimed one while the registration is replaced, before the
// comparison and between the comparison and the registration check.
func TestConditionalNativeCallChecksTheGenerationWithTheCut(t *testing.T) {
	for _, at := range []string{"before the comparison", "with the cut held"} {
		for _, form := range []string{"typed", "manual"} {
			t.Run(at+"/"+form, func(t *testing.T) {
				w := newAdmissionWorld(t)
				prepared := w.prepare()
				replacement := &sharedMethod{result: []byte("replacement")}
				replace := func() {
					instance := tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}
					w.life.fence(instance, 1, "stopped")
					next := w.bind("ns_a", "inst.1", 2)
					if err := replacement.register(nativeOnlySession{native: next}, next.Root(), w.spec); err != nil {
						t.Error(err)
					}
				}
				if at == "with the cut held" {
					w.cuts.held = replace
				} else {
					w.cuts.before = replace
				}
				var err error
				if form == "typed" {
					_, err = w.typed.InvokeExpecting(ctx, w.cut, []byte("typed:value"), w.claim)
				} else {
					_, err = w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim})
				}
				if !errors.Is(err, tree.ErrUnavailable) || errors.Is(err, tree.ErrCutCondition) || !strings.Contains(err.Error(), "another generation") {
					t.Fatalf("replaced generation = %v", err)
				}
				if w.cuts.holds != 1 || w.cuts.releases != 1 {
					t.Fatalf("holds %d, releases %d", w.cuts.holds, w.cuts.releases)
				}
				w.owner.counts.check(t, methodCounts{})
				replacement.counts.check(t, methodCounts{})
				if got := w.receipts(); got != "[]" {
					t.Fatalf("receipts = %s", got)
				}
			})
		}
	}
}

// The source holds its commits until the handle is claimed and the exact
// registration is admitted, and releases them before the driver runs.
func TestConditionalNativeCallHoldsCommitsUntilAdmitted(t *testing.T) {
	w := newAdmissionWorld(t)
	prepared := w.prepare()
	w.cuts.releasing = func() {
		if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{}); !errors.Is(err, tree.ErrUsed) {
			t.Errorf("commits were released before the handle was claimed: %v", err)
		}
		w.owner.counts.check(t, methodCounts{})
	}
	if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim}); err != nil {
		t.Fatal(err)
	}
	if w.cuts.holds != 1 || w.cuts.releases != 1 {
		t.Fatalf("holds %d, releases %d", w.cuts.holds, w.cuts.releases)
	}
	w.owner.counts.check(t, methodCounts{manualCalls: 1, manualSends: 1})
}

func TestConditionalNativeCallKeepsHandleAndCutChecks(t *testing.T) {
	w := newAdmissionWorld(t)
	prepared, late := w.prepare(), w.prepare()
	if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim}); !errors.Is(err, tree.ErrUsed) {
		t.Fatalf("second call = %v", err)
	}
	if err := w.cut.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.tree.Call(ctx, late, tree.CallOptions{ExpectedCut: &w.claim}); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
		t.Fatalf("call on the closed cut = %v", err)
	}
	if w.cuts.holds != w.cuts.releases {
		t.Fatalf("holds %d, releases %d", w.cuts.holds, w.cuts.releases)
	}
	w.owner.counts.check(t, methodCounts{manualCalls: 1, manualSends: 1})
}

func TestConditionalNativeCallKeepsCancellationRules(t *testing.T) {
	w := newAdmissionWorld(t)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := w.typed.InvokeExpecting(canceled, w.cut, []byte("typed:value"), w.claim); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled typed call = %v", err)
	}
	during, cancel := context.WithCancel(ctx)
	w.cuts.held = cancel
	if _, err := w.typed.InvokeExpecting(during, w.cut, []byte("typed:value"), w.claim); !errors.Is(err, context.Canceled) {
		t.Fatalf("typed call canceled during admission = %v", err)
	}
	w.cuts.held = nil
	w.owner.counts.check(t, methodCounts{})

	// A stale claim is reported as such. A valid one does not admit a manual
	// call whose context has ended, and the handle stays usable.
	prepared := w.prepare()
	stale := tree.CutCondition{CutID: evidence("another cut").Digest}
	if _, err := w.tree.Call(canceled, prepared, tree.CallOptions{ExpectedCut: &stale}); !errors.Is(err, tree.ErrCutCondition) {
		t.Fatalf("canceled manual call under a stale claim = %v", err)
	}
	w.owner.counts.check(t, methodCounts{})
	if receipt, err := w.tree.Call(canceled, prepared, tree.CallOptions{ExpectedCut: &w.claim}); !errors.Is(err, context.Canceled) || receipt != (tree.Receipt{}) {
		t.Fatalf("canceled manual call = %+v, %v", receipt, err)
	}
	w.owner.counts.check(t, methodCounts{})
	if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim}); err != nil {
		t.Fatal(err)
	}
	w.owner.counts.check(t, methodCounts{manualCalls: 1, manualSends: 1})
	if w.cuts.holds != w.cuts.releases {
		t.Fatalf("holds %d, releases %d", w.cuts.holds, w.cuts.releases)
	}
}

// conditional calls one form under the world's claim. A prepared handle is used
// by the manual form only.
func (w *admissionWorld) conditional(caller context.Context, form string, prepared tree.Prepared) (tree.ReceiptID, error) {
	if form == "typed" {
		outcome, err := w.typed.InvokeExpecting(caller, w.cut, []byte("typed:value"), w.claim)
		if outcome.Native != nil && err != nil {
			w.t.Errorf("refused typed call has the outcome %+v", outcome)
		}
		return outcome.Receipt, err
	}
	receipt, err := w.tree.Call(caller, prepared, tree.CallOptions{ExpectedCut: &w.claim})
	return receipt.ID, err
}

// refusedAtEnd checks a refusal before admission, and that the same handle and
// claim then admit exactly one call.
func (w *admissionWorld) refusedAtEnd(form string, prepared tree.Prepared, receipt tree.ReceiptID, err, want error) {
	w.t.Helper()
	if !errors.Is(err, want) || errors.Is(err, tree.ErrCutCondition) || receipt != "" {
		w.t.Fatalf("ended call = receipt %q, %v, want %v", receipt, err, want)
	}
	w.owner.counts.check(w.t, methodCounts{})
	if got := w.receipts(); got != "[]" {
		w.t.Fatalf("receipts = %s", got)
	}
	if w.cuts.holds != 1 || w.cuts.releases != 1 {
		w.t.Fatalf("holds %d, releases %d", w.cuts.holds, w.cuts.releases)
	}
	if got := w.claimOf(driver.Filter{}); got.CutID != w.claim.CutID {
		w.t.Fatalf("the cut changed: %s -> %s", w.claim.CutID, got.CutID)
	}
	w.cuts.before, w.cuts.held = nil, nil
	if _, err := w.conditional(ctx, form, prepared); err != nil {
		w.t.Fatal(err)
	}
	counts := methodCounts{typedCalls: 1, typedSends: 1}
	if form == "manual" {
		counts = methodCounts{manualCalls: 1, manualSends: 1}
		if _, err := w.conditional(ctx, form, prepared); !errors.Is(err, tree.ErrUsed) {
			w.t.Fatalf("second call = %v", err)
		}
	}
	w.owner.counts.check(w.t, counts)
}

// callerEnds are the ways a live caller context ends during a wait.
var callerEnds = []struct {
	name string
	want error
	open func() (context.Context, context.CancelFunc)
	end  func(context.CancelFunc)
}{
	{"canceled", context.Canceled, func() (context.Context, context.CancelFunc) { return context.WithCancel(ctx) }, func(cancel context.CancelFunc) { cancel() }},
	{"expired", context.DeadlineExceeded, func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 50*time.Millisecond)
	}, func(context.CancelFunc) {}},
}

func eachEndAndForm(t *testing.T, run func(t *testing.T, w *admissionWorld, form string, caller context.Context, end func(), want error)) {
	for _, tc := range callerEnds {
		for _, form := range []string{"typed", "manual"} {
			t.Run(tc.name+"/"+form, func(t *testing.T) {
				w := newAdmissionWorld(t)
				caller, cancel := tc.open()
				defer cancel()
				run(t, w, form, caller, func() {
					tc.end(cancel)
					<-caller.Done()
				}, tc.want)
			})
		}
	}
}

// The caller ends while the call waits for the commit lock. The cut is the
// claimed one before and after the wait.
func TestConditionalNativeCallRefusesACallerThatEndedInHoldCut(t *testing.T) {
	eachEndAndForm(t, func(t *testing.T, w *admissionWorld, form string, caller context.Context, end func(), want error) {
		prepared := w.prepare()
		waiting := make(chan struct{})
		w.cuts.before = func() { close(waiting) }
		w.cuts.commits.Lock()
		var receipt tree.ReceiptID
		var err error
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			receipt, err = w.conditional(caller, form, prepared)
		}()
		<-waiting
		end()
		w.cuts.commits.Unlock()
		<-finished
		w.refusedAtEnd(form, prepared, receipt, err, want)
	})
}

// The caller ends while the call, with its cut already verified, waits for the
// registry. Only a check made under the registry lock sees that.
func TestConditionalNativeCallRefusesACallerThatEndedAtTheRegistry(t *testing.T) {
	eachEndAndForm(t, func(t *testing.T, w *admissionWorld, form string, caller context.Context, end func(), want error) {
		prepared := w.prepare()
		registry := (*sync.Mutex)(unsafe.Pointer(reflect.ValueOf(w.tree.Registry).Elem().FieldByName("mu").UnsafeAddr()))
		held := make(chan struct{})
		w.cuts.held = func() {
			registry.Lock()
			close(held)
		}
		var receipt tree.ReceiptID
		var err error
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			receipt, err = w.conditional(caller, form, prepared)
		}()
		<-held
		time.Sleep(20 * time.Millisecond) // lets the call reach the registry lock
		end()
		registry.Unlock()
		<-finished
		w.refusedAtEnd(form, prepared, receipt, err, want)
	})
}

// lateTimer is a context whose deadline has passed and whose timer has not fired.
type lateTimer struct{ context.Context }

func (lateTimer) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

func TestConditionalNativeCallComparesTheDeadlineItself(t *testing.T) {
	for _, form := range []string{"typed", "manual"} {
		t.Run(form, func(t *testing.T) {
			w := newAdmissionWorld(t)
			prepared := w.prepare()
			receipt, err := w.conditional(lateTimer{ctx}, form, prepared)
			w.refusedAtEnd(form, prepared, receipt, err, context.DeadlineExceeded)
		})
	}
}

// reentrantContext uses the registry and the commit lock in every method, so a
// method called under one of them would not return.
type reentrantContext struct {
	context.Context
	use func()
}

func (c reentrantContext) Deadline() (time.Time, bool) { c.use(); return c.Context.Deadline() }
func (c reentrantContext) Done() <-chan struct{}       { c.use(); return c.Context.Done() }
func (c reentrantContext) Err() error                  { c.use(); return c.Context.Err() }
func (c reentrantContext) Value(key any) any           { c.use(); return c.Context.Value(key) }

func TestConditionalNativeCallUsesTheCallerContextOutsideLocks(t *testing.T) {
	for _, form := range []string{"typed", "manual"} {
		for _, end := range []string{"admitted", "ended", "fenced"} {
			if form == "manual" && end == "fenced" {
				continue // a fence cancels typed callbacks only
			}
			t.Run(form+"/"+end, func(t *testing.T) {
				w := newAdmissionWorld(t)
				inner, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				caller := reentrantContext{Context: inner, use: func() {
					w.cuts.commits.Lock()
					defer w.cuts.commits.Unlock()
					w.tree.Registry.Position()
					// An unknown handle takes and releases the tree lock.
					_, _ = w.tree.Call(ctx, tree.Prepared{ID: "unknown"}, tree.CallOptions{})
				}}
				prepared := w.prepare()
				want := error(nil)
				switch end {
				case "ended":
					w.cuts.held, want = cancel, context.Canceled
				case "fenced":
					// The fence arrives while the typed callback runs.
					w.reserve("kind_a", "ns_a", "inst.2")
					peer := w.bind("ns_a", "inst.2", 1)
					call := func(callCtx context.Context, _ []byte) ([]byte, error) {
						w.life.fence(tree.InstanceRef{Driver: "kind_a", Instance: "inst.2"}, 1, "stopped")
						return nil, callCtx.Err()
					}
					if err := peer.MethodWithTypedBinding(peer.Root(), w.spec, call, driver.TypedCallBinding{Schema: typedSchema, Call: call}); err != nil {
						t.Fatal(err)
					}
					method := nativeRef(t, "ns_a", mustPath(t, peer.Root()), tree.KeywordMethods, string(w.spec.Local))
					w.typed = bindTyped(t, w.tree, method, w.spec.Scope, typedSchema)
					w.cut = w.capture()
				}
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					if end == "fenced" {
						outcome, err := w.typed.InvokeExpecting(caller, w.cut, nil, w.claim)
						if err != nil || outcome.Error != context.Canceled.Error() {
							t.Errorf("fenced call = %+v, %v", outcome, err)
						}
						return
					}
					if _, err := w.conditional(caller, form, prepared); !errors.Is(err, want) {
						t.Errorf("call = %v, want %v", err, want)
					}
				}()
				select {
				case <-finished:
				case <-time.After(10 * time.Second):
					t.Fatal("a context method was called under an internal lock")
				}
			})
		}
	}
}

// Two typed callbacks run when a first fence arrives, and every method of their
// callers' contexts blocks from then on. A second fence of the same generation
// returns only when no callback has a live context.
func TestRepeatedFenceLeavesNoTypedCallbackLive(t *testing.T) {
	w := newAdmissionWorld(t)
	w.reserve("kind_a", "ns_a", "inst.2")
	peer := w.bind("ns_a", "inst.2", 1)
	running := make(chan context.Context, 2)
	finish := make(chan struct{})
	call := func(callCtx context.Context, _ []byte) ([]byte, error) {
		running <- callCtx
		<-finish
		return nil, callCtx.Err()
	}
	if err := peer.MethodWithTypedBinding(peer.Root(), w.spec, call, driver.TypedCallBinding{Schema: typedSchema, Call: call}); err != nil {
		t.Fatal(err)
	}
	method := nativeRef(t, "ns_a", mustPath(t, peer.Root()), tree.KeywordMethods, string(w.spec.Local))
	typed := bindTyped(t, w.tree, method, w.spec.Scope, typedSchema)
	cut := w.capture()

	var fencing atomic.Bool
	var once sync.Once
	paused, resume := make(chan struct{}), make(chan struct{})
	inner, cancel := context.WithCancel(ctx)
	defer cancel()
	caller := reentrantContext{Context: inner, use: func() {
		if fencing.Load() {
			once.Do(func() { close(paused) })
			<-resume
		}
	}}
	var calls sync.WaitGroup
	for range 2 {
		calls.Add(1)
		go func() {
			defer calls.Done()
			outcome, err := typed.Invoke(caller, cut, nil)
			if err != nil || outcome.Error != context.Canceled.Error() {
				t.Errorf("fenced call = %+v, %v", outcome, err)
			}
		}()
	}
	callbacks := []context.Context{<-running, <-running}

	fencing.Store(true)
	fence := tree.Fence{Instance: tree.InstanceRef{Driver: "kind_a", Instance: "inst.2"}, Generation: 1}
	first := make(chan struct{})
	go func() {
		defer close(first)
		w.tree.Registry.Fence(fence)
	}()
	select {
	case <-paused:
		t.Error("the fence called a method of a caller's context")
	case <-first:
	}
	w.tree.Registry.Fence(fence)
	for i, callCtx := range callbacks {
		select {
		case <-callCtx.Done():
		default:
			t.Errorf("callback %d has a live context after the second fence returned", i)
		}
	}
	close(resume)
	<-first
	close(finish)
	calls.Wait()
}

// The callback fails with the caller's own errors after it was admitted. That is
// an outcome of the call and not a refusal.
func TestConditionalNativeCallKeepsCallbackFailuresApart(t *testing.T) {
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(failure.Error(), func(t *testing.T) {
			w := newAdmissionWorld(t)
			calls := 0
			call := func(context.Context, []byte) ([]byte, error) {
				calls++
				return []byte("sent"), failure
			}
			w.reserve("kind_a", "ns_a", "inst.2")
			peer := w.bind("ns_a", "inst.2", 1)
			if err := peer.MethodWithTypedBinding(peer.Root(), w.spec, call, driver.TypedCallBinding{Schema: typedSchema, Call: call}); err != nil {
				t.Fatal(err)
			}
			w.method = nativeRef(t, "ns_a", mustPath(t, peer.Root()), tree.KeywordMethods, string(w.spec.Local))
			w.typed = bindTyped(t, w.tree, w.method, w.spec.Scope, typedSchema)
			w.cut = w.capture()
			outcome, err := w.typed.InvokeExpecting(ctx, w.cut, []byte("typed:value"), w.claim)
			if err != nil {
				t.Fatal(err)
			}
			checkNativeOutcome(t, outcome, "sent", failure.Error())
			prepared := w.prepare()
			receipt, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim})
			if err != nil || receipt.ID == "" {
				t.Fatalf("failed callback = %+v, %v", receipt, err)
			}
			if outcome, err = w.tree.Outcome(ctx, receipt.ID); err != nil {
				t.Fatal(err)
			}
			checkNativeOutcome(t, outcome, "sent", failure.Error())
			if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{ExpectedCut: &w.claim}); !errors.Is(err, tree.ErrUsed) || calls != 2 {
				t.Fatalf("second call = %v after %d callbacks", err, calls)
			}
		})
	}
}
