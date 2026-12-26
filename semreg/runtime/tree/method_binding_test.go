package tree_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const typedSchema driver.SchemaRef = "schema.test.typed"

type methodCounts struct {
	typedCalls, manualCalls, typedSends, manualSends int
}

func (c *methodCounts) check(t *testing.T, want methodCounts) {
	t.Helper()
	if *c != want {
		t.Fatalf("callbacks and dispatches = %+v, want %+v", *c, want)
	}
}

// sharedMethod is a synthetic owner with independent validation and dispatch
// for each binding. Its replay state belongs to this registration.
type sharedMethod struct {
	counts   methodCounts
	replayed bool
	result   []byte
}

func (m *sharedMethod) manual(_ context.Context, input []byte) ([]byte, error) {
	m.counts.manualCalls++
	switch string(input) {
	case "read":
		m.counts.manualSends++
		return []byte("manual-read"), nil
	case "write:confirmed:key":
		if m.replayed {
			return []byte("manual-replay"), nil
		}
		m.replayed = true
		m.counts.manualSends++
		return []byte("manual-written"), nil
	default:
		return nil, errors.New("manual confirmation required")
	}
}

func (m *sharedMethod) typed(_ context.Context, input []byte) ([]byte, error) {
	m.counts.typedCalls++
	if string(input) != "typed:value" {
		return nil, errors.New("invalid typed arguments")
	}
	m.counts.typedSends++
	return m.result, nil
}

func (m *sharedMethod) register(session driver.Session, node driver.NodeRef, spec driver.MethodSpec) error {
	port, ok := session.Native().(driver.TypedNativeRegistry)
	if !ok {
		return tree.ErrUnavailable
	}
	return port.MethodWithTypedBinding(node, spec, m.manual, driver.TypedCallBinding{Schema: typedSchema, Call: m.typed})
}

func bindTyped(t *testing.T, tr *tree.Tree, method tree.MethodRef, scope driver.ScopeID, schema driver.SchemaRef) *tree.TypedMethod {
	t.Helper()
	binding, err := tr.BindTypedMethod(method, scope, schema)
	if err != nil {
		t.Fatal(err)
	}
	return binding
}

func callManual(t *testing.T, tr *tree.Tree, cut *tree.TreeCut, method tree.MethodRef, input string) tree.Outcome {
	t.Helper()
	prepared, err := tr.Prepare(ctx, cut.ID(), method, tree.Input{Encoded: []byte(input)})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := tr.Call(ctx, prepared, tree.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := tr.Outcome(ctx, receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	return outcome
}

func checkNativeOutcome(t *testing.T, got tree.Outcome, result, callbackError string) {
	t.Helper()
	if string(got.Native) != result || got.Error != callbackError || got.Operation != nil {
		t.Fatalf("outcome = %+v, want result %q and callback error %q", got, result, callbackError)
	}
}

func TestTypedNativeMethodKeepsItsOwnArguments(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	registry := w.bind("ns_a", "inst.1", 1)
	spec := methodSpec("settings")
	method := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, string(spec.Local))
	binding := bindTyped(t, w.tree, method, spec.Scope, typedSchema)

	owner := &sharedMethod{result: []byte("typed-result")}
	retainedSpec := memberSpec("retained")
	if err := registry.ReadMember(registry.Root(), retainedSpec, func(context.Context) ([]byte, error) {
		return []byte("retained"), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := owner.register(nativeOnlySession{native: registry}, registry.Root(), spec); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	page, err := cut.List(ctx, registry.Root(), tree.Page{Size: 10, Filter: tree.Filter{Kind: tree.EntryMethod}})
	if err != nil || len(page.Entries) != 1 || page.Entries[0].Ref != method || page.Entries[0].Schema != spec.Schema || page.Entries[0].Scope != spec.Scope {
		t.Fatalf("manual discovery = %+v, %v", page, err)
	}
	retainedRef := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordAttributes, string(retainedSpec.Local))
	if value, err := cut.Read(ctx, retainedRef, tree.ReadOptions{}); err != nil || string(value.Encoded) != "retained" {
		t.Fatalf("retained value = %+v, %v", value, err)
	}
	owner.counts.check(t, methodCounts{})

	input := []byte("typed:value")
	atDispatch := &beforeDispatch{Context: ctx, run: func() {
		if _, err := w.tree.Call(ctx, tree.Prepared{ID: "prepared-2", Method: method, Cut: cut.ID()}, tree.CallOptions{}); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
			t.Fatalf("a raw call found a typed preparation: %v", err)
		}
	}}
	outcome, err := binding.Invoke(atDispatch, cut, input)
	if err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "typed-result", "")
	if outcome.Receipt != "" {
		t.Fatalf("typed call exposed raw receipt %q", outcome.Receipt)
	}
	index := tree.Ref(tree.Key{
		Node: tree.NodePath{Installation: installation}, Facet: tree.KeywordAttributes,
		Domain: tree.KeywordSem, Segment: mustSegment(t, tree.IndexPart, "outcomes"),
	}.String())
	if outcomes, err := cut.Read(ctx, index, tree.ReadOptions{}); err != nil || string(outcomes.Encoded) != "[]" {
		t.Fatalf("raw receipt index = %+v, %v", outcomes, err)
	}
	owner.result[0] = 'X'
	checkNativeOutcome(t, outcome, "typed-result", "")
	owner.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1})

	checkNativeOutcome(t, callManual(t, w.tree, cut, method, "read"), "manual-read", "")
	owner.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1, manualCalls: 1, manualSends: 1})
	checkNativeOutcome(t, callManual(t, w.tree, cut, method, "typed:value"), "", "manual confirmation required")
	owner.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1, manualCalls: 2, manualSends: 1})
	checkNativeOutcome(t, callManual(t, w.tree, cut, method, "write:confirmed:key"), "manual-written", "")
	checkNativeOutcome(t, callManual(t, w.tree, cut, method, "write:confirmed:key"), "manual-replay", "")
	owner.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1, manualCalls: 4, manualSends: 2})

	outcome, err = binding.Invoke(ctx, cut, []byte("write:confirmed:key"))
	if err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "", "invalid typed arguments")
	owner.counts.check(t, methodCounts{typedCalls: 2, typedSends: 1, manualCalls: 4, manualSends: 2})
	if w.ops.prepares+w.ops.calls+w.ops.outcomes != 0 {
		t.Fatal("a native callback went through the semantic dispatcher")
	}
}

type manualOnlyRegistry struct{ driver.NativeRegistry }

func TestTypedNativeMethodRequiresTheOptionalBinding(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	registry := w.bind("ns_a", "inst.1", 1)
	spec := methodSpec("ordinary")
	method := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, string(spec.Local))
	binding := bindTyped(t, w.tree, method, spec.Scope, typedSchema)
	owner := &sharedMethod{}
	session := nativeOnlySession{native: manualOnlyRegistry{registry}}
	if err := owner.register(session, registry.Root(), spec); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("registration without optional port = %v", err)
	}
	empty := w.capture()
	if _, err := binding.Invoke(ctx, empty, []byte("typed:value")); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
		t.Fatalf("unregistered member = %v", err)
	}
	if err := session.Native().Method(registry.Root(), spec, owner.manual); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	if _, err := binding.Invoke(ctx, cut, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("ordinary method used as typed = %v", err)
	}
	owner.counts.check(t, methodCounts{})
	checkNativeOutcome(t, callManual(t, w.tree, cut, method, "read"), "manual-read", "")
	owner.counts.check(t, methodCounts{manualCalls: 1, manualSends: 1})
}

func TestTypedNativeMethodRegistrationIsAtomic(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1", "inst.2")
	registry := w.bind("ns_a", "inst.1", 1)
	other := w.bind("ns_a", "inst.2", 1)
	spec := methodSpec("settings")
	method := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, string(spec.Local))
	binding := bindTyped(t, w.tree, method, spec.Scope, typedSchema)
	owner := &sharedMethod{result: []byte("typed-result")}
	typed := driver.TypedCallBinding{Schema: typedSchema, Call: owner.typed}

	before := w.tree.Registry.Position()
	for _, tc := range []struct {
		name   string
		mutate func(*driver.NodeRef, *driver.MethodSpec, *driver.NativeMethod, *driver.TypedCallBinding)
		want   error
	}{
		{name: "manual schema", mutate: func(_ *driver.NodeRef, spec *driver.MethodSpec, _ *driver.NativeMethod, _ *driver.TypedCallBinding) {
			spec.Schema = ""
		}},
		{name: "typed schema", mutate: func(_ *driver.NodeRef, _ *driver.MethodSpec, _ *driver.NativeMethod, typed *driver.TypedCallBinding) {
			typed.Schema = ""
		}},
		{name: "manual callback", mutate: func(_ *driver.NodeRef, _ *driver.MethodSpec, manual *driver.NativeMethod, _ *driver.TypedCallBinding) {
			*manual = nil
		}},
		{name: "typed callback", mutate: func(_ *driver.NodeRef, _ *driver.MethodSpec, _ *driver.NativeMethod, typed *driver.TypedCallBinding) {
			typed.Call = nil
		}},
		{name: "other instance", mutate: func(ref *driver.NodeRef, _ *driver.MethodSpec, _ *driver.NativeMethod, _ *driver.TypedCallBinding) {
			*ref = other.Root()
		}, want: tree.ErrOutsideInstance},
		{name: "other bridge", mutate: func(ref *driver.NodeRef, _ *driver.MethodSpec, _ *driver.NativeMethod, _ *driver.TypedCallBinding) {
			ref.Bridge = "other.bridge"
		}, want: tree.ErrUnknownParent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref, manualSpec, manual, proposal := registry.Root(), spec, driver.NativeMethod(owner.manual), typed
			tc.mutate(&ref, &manualSpec, &manual, &proposal)
			if err := registry.MethodWithTypedBinding(ref, manualSpec, manual, proposal); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("registration = %v, want %v", err, tc.want)
			}
			if got := w.tree.Registry.Position(); got != before {
				t.Fatalf("invalid pair published a change at %d", got)
			}
			if _, err := w.capture().Describe(ctx, method); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
				t.Fatalf("invalid pair published a manual method: %v", err)
			}
		})
	}
	if err := registry.MethodWithTypedBinding(registry.Root(), spec, owner.manual, typed); err != nil {
		t.Fatal(err)
	}
	if got := w.tree.Registry.Position(); got != before+1 {
		t.Fatalf("a paired declaration published %d changes", got-before)
	}
	conflict := &sharedMethod{result: []byte("conflicting result")}
	if err := registry.MethodWithTypedBinding(registry.Root(), spec, conflict.manual, driver.TypedCallBinding{Schema: typedSchema, Call: conflict.typed}); !errors.Is(err, tree.ErrDuplicate) {
		t.Fatalf("paired conflict = %v", err)
	}
	if err := registry.Method(registry.Root(), spec, conflict.manual); !errors.Is(err, tree.ErrDuplicate) {
		t.Fatalf("ordinary conflict = %v", err)
	}
	plain := methodSpec("plain")
	if err := registry.Method(registry.Root(), plain, owner.manual); err != nil {
		t.Fatal(err)
	}
	if err := registry.MethodWithTypedBinding(registry.Root(), plain, conflict.manual, driver.TypedCallBinding{Schema: typedSchema, Call: conflict.typed}); !errors.Is(err, tree.ErrDuplicate) {
		t.Fatalf("pair over ordinary conflict = %v", err)
	}
	cut := w.capture()
	outcome, err := binding.Invoke(ctx, cut, []byte("typed:value"))
	if err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "typed-result", "")
	checkNativeOutcome(t, callManual(t, w.tree, cut, method, "read"), "manual-read", "")
	plainMethod := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, string(plain.Local))
	plainBinding := bindTyped(t, w.tree, plainMethod, plain.Scope, typedSchema)
	if _, err := plainBinding.Invoke(ctx, cut, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("ordinary method acquired a conflicting typed binding: %v", err)
	}
	owner.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1, manualCalls: 1, manualSends: 1})
	conflict.counts.check(t, methodCounts{})
}

func TestTypedNativeMethodChecksTheWholeBinding(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	registry := w.bind("ns_a", "inst.1", 1)
	transport, err := registry.Node(nodeSpec("transport.1", nil))
	if err != nil {
		t.Fatal(err)
	}
	parent, err := registry.Node(nodeSpec("parent.1", &transport))
	if err != nil {
		t.Fatal(err)
	}
	device, err := registry.Node(nodeSpec("device.1", &parent))
	if err != nil {
		t.Fatal(err)
	}
	spec := methodSpec("settings")
	owner := &sharedMethod{result: []byte("typed-result")}
	if err := owner.register(nativeOnlySession{native: registry}, device, spec); err != nil {
		t.Fatal(err)
	}
	method := nativeRef(t, "ns_a", mustPath(t, device), tree.KeywordMethods, string(spec.Local))
	cut := w.capture()
	for _, tc := range []struct {
		name   string
		mutate func(*tree.Key)
		badKey bool
	}{
		{"installation", func(k *tree.Key) { k.Node.Installation = "other" }, true},
		{"owner", func(k *tree.Key) { k.Node.Driver = "kind_b" }, false},
		{"instance", func(k *tree.Key) { k.Node.Instance = "inst.2" }, false},
		{"transport", func(k *tree.Key) { k.Node.Transport = "transport.2" }, false},
		{"parent device", func(k *tree.Key) { k.Node.Devices[0] = "parent.2" }, false},
		{"leaf device", func(k *tree.Key) { k.Node.Devices[1] = "device.2" }, false},
		{"namespace", func(k *tree.Key) { k.Segment, _ = tree.NativeSegment("ns_b", spec.Local) }, false},
		{"member", func(k *tree.Key) { k.Segment, _ = tree.NativeSegment("ns_a", "other") }, false},
		{"facet", func(k *tree.Key) { k.Facet = tree.KeywordAttributes }, true},
		{"domain", func(k *tree.Key) { k.Domain = tree.KeywordSem; k.Segment, _ = tree.EncodeSegment("settings") }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key, err := tree.ParseKey(string(method))
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(&key)
			bound, err := w.tree.BindTypedMethod(tree.MethodRef(key.String()), spec.Scope, typedSchema)
			if tc.badKey {
				if !errors.Is(err, tree.ErrKey) {
					t.Fatalf("invalid key bound: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := bound.Invoke(ctx, cut, []byte("typed:value")); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
				t.Fatalf("different key resolved the method: %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		scope  driver.ScopeID
		schema driver.SchemaRef
	}{
		{"scope", "other.scope", typedSchema},
		{"schema", spec.Scope, "other.schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bound := bindTyped(t, w.tree, method, tc.scope, tc.schema)
			if _, err := bound.Invoke(ctx, cut, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
				t.Fatalf("wrong contract admitted: %v", err)
			}
		})
	}
	bound := bindTyped(t, w.tree, method, spec.Scope, typedSchema)
	foreign := newWorld(t).capture()
	if _, err := bound.Invoke(ctx, foreign, []byte("typed:value")); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
		t.Fatalf("foreign cut admitted: %v", err)
	}
	owner.counts.check(t, methodCounts{})
	outcome, err := bound.Invoke(ctx, cut, []byte("typed:value"))
	if err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "typed-result", "")
	owner.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1})
}

type beforeDispatch struct {
	context.Context
	once sync.Once
	run  func()
}

func (c *beforeDispatch) Err() error {
	c.once.Do(c.run)
	return c.Context.Err()
}

func TestTypedNativeMethodRefusesStalePreparedAndCapturedCalls(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	instance := tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}
	w.life.set(instance, "running", 1)
	first := w.bind("ns_a", "inst.1", 1)
	spec := methodSpec("settings")
	method := nativeRef(t, "ns_a", mustPath(t, first.Root()), tree.KeywordMethods, string(spec.Local))
	bound := bindTyped(t, w.tree, method, spec.Scope, typedSchema)
	old := &sharedMethod{result: []byte("old")}
	if err := old.register(nativeOnlySession{native: first}, first.Root(), spec); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	manual, err := w.tree.Prepare(ctx, cut.ID(), method, tree.Input{Encoded: []byte("read")})
	if err != nil {
		t.Fatal(err)
	}
	replacement := &sharedMethod{result: []byte("replacement")}
	replace := &beforeDispatch{Context: ctx, run: func() {
		w.life.fence(instance, 1, "stopped")
		if err := old.register(nativeOnlySession{native: first}, first.Root(), methodSpec("late")); !errors.Is(err, tree.ErrFenced) {
			t.Fatalf("fenced registry = %v", err)
		}
		w.life.set(instance, "running", 2)
		second := w.bind("ns_a", "inst.1", 2)
		if err := replacement.register(nativeOnlySession{native: second}, second.Root(), spec); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := bound.Invoke(replace, cut, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("stale typed preparation = %v", err)
	}
	if _, err := w.tree.Call(ctx, manual, tree.CallOptions{}); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("stale manual preparation = %v", err)
	}
	if _, err := bound.Invoke(ctx, cut, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("stale captured typed member = %v", err)
	}
	if _, err := w.tree.Prepare(ctx, cut.ID(), method, tree.Input{Encoded: []byte("read")}); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("stale captured manual member = %v", err)
	}
	old.counts.check(t, methodCounts{})
	replacement.counts.check(t, methodCounts{})
	fresh := w.capture()
	input := []byte("typed:value")
	edit := &beforeDispatch{Context: ctx, run: func() { input[0] = 'X' }}
	outcome, err := bound.Invoke(edit, fresh, input)
	if err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "replacement", "")
	if err := fresh.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := bound.Invoke(ctx, fresh, []byte("typed:value")); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
		t.Fatalf("typed call on the closed cut = %v", err)
	}
	replacement.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1})

	w.life.fence(instance, 2, "stopped")
	withdrawn := w.capture()
	desc, err := withdrawn.Describe(ctx, method)
	if err != nil || !desc.Withdrawn {
		t.Fatalf("withdrawn descriptor = %+v, %v", desc, err)
	}
	if _, err := bound.Invoke(ctx, withdrawn, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("withdrawn typed binding = %v", err)
	}
	if _, err := w.tree.Prepare(ctx, withdrawn.ID(), method, tree.Input{}); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("withdrawn manual binding = %v", err)
	}
	replacement.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1})
}

func TestManualNativeMethodPreservesCanceledOutcome(t *testing.T) {
	for _, name := range []string{"ordinary", "paired"} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.reserve("kind_a", "ns_a", "inst.1")
			registry := w.bind("ns_a", "inst.1", 1)
			spec := methodSpec(name)
			method := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, name)
			owner := &sharedMethod{}
			canceled, cancel := context.WithCancel(ctx)
			cancel()
			caller := &beforeDispatch{Context: canceled, run: func() {
				if owner.counts.manualCalls == 0 {
					t.Error("call checked for cancellation before entering the manual callback")
				}
			}}
			manual := func(callCtx context.Context, input []byte) ([]byte, error) {
				owner.counts.manualCalls++
				if callCtx != caller || string(input) != "read" {
					t.Errorf("manual callback received context %T and input %q", callCtx, input)
				}
				return []byte("manual-canceled"), callCtx.Err()
			}
			var err error
			if name == "ordinary" {
				err = registry.Method(registry.Root(), spec, manual)
			} else {
				err = registry.MethodWithTypedBinding(registry.Root(), spec, manual, driver.TypedCallBinding{
					Schema: typedSchema, Call: owner.typed,
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			cut := w.capture()
			prepared, err := w.tree.Prepare(ctx, cut.ID(), method, tree.Input{Encoded: []byte("read")})
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := w.tree.Call(caller, prepared, tree.CallOptions{})
			if err != nil || receipt.ID == "" || receipt.Method != method {
				t.Fatalf("canceled manual call receipt = %+v, %v", receipt, err)
			}
			outcome, err := w.tree.Outcome(ctx, receipt.ID)
			if err != nil || outcome.Receipt != receipt.ID {
				t.Fatalf("stored manual outcome = %+v, %v", outcome, err)
			}
			checkNativeOutcome(t, outcome, "manual-canceled", context.Canceled.Error())
			if _, err := w.tree.Call(ctx, prepared, tree.CallOptions{}); !errors.Is(err, tree.ErrUsed) {
				t.Fatalf("repeated manual call = %v", err)
			}
			owner.counts.check(t, methodCounts{manualCalls: 1})
		})
	}
}

func TestTypedNativeMethodPropagatesCallerCancellation(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	registry := w.bind("ns_a", "inst.1", 1)
	spec := methodSpec("settings")
	method := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, string(spec.Local))
	bound := bindTyped(t, w.tree, method, spec.Scope, typedSchema)
	owner := &sharedMethod{}
	deadline := time.Now().Add(time.Minute)
	entered := make(chan struct{})
	if err := registry.MethodWithTypedBinding(registry.Root(), spec, owner.manual, driver.TypedCallBinding{
		Schema: typedSchema,
		Call: func(callCtx context.Context, _ []byte) ([]byte, error) {
			owner.counts.typedCalls++
			if got, ok := callCtx.Deadline(); !ok || !got.Equal(deadline) {
				t.Errorf("callback deadline = %v, want %v", got, deadline)
			}
			close(entered)
			<-callCtx.Done()
			return []byte("canceled-before-send"), callCtx.Err()
		},
	}); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := bound.Invoke(canceled, cut, []byte("typed:value")); !errors.Is(err, context.Canceled) {
		t.Fatalf("already canceled typed call = %v", err)
	}
	owner.counts.check(t, methodCounts{})

	caller, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		<-entered
		cancel()
	}()
	outcome, err := bound.Invoke(caller, cut, []byte("typed:value"))
	if err != nil {
		t.Fatal(err)
	}
	<-finished
	checkNativeOutcome(t, outcome, "canceled-before-send", context.Canceled.Error())
	owner.counts.check(t, methodCounts{typedCalls: 1})
}

func TestTypedNativeMethodFenceIsScopedToInstanceAndGeneration(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1", "inst.2")
	older := w.bind("ns_a", "inst.1", 1)
	newer := w.bind("ns_a", "inst.1", 2)
	peer := w.bind("ns_a", "inst.2", 1)
	type callResult struct {
		outcome tree.Outcome
		err     error
	}
	type invocation struct {
		bound    *tree.TypedMethod
		entered  chan struct{}
		release  chan struct{}
		finished chan callResult
		counts   methodCounts
	}
	register := func(registry *tree.InstanceRegistry, local string) *invocation {
		t.Helper()
		spec := methodSpec(local)
		method := nativeRef(t, "ns_a", mustPath(t, registry.Root()), tree.KeywordMethods, local)
		run := &invocation{
			bound:   bindTyped(t, w.tree, method, spec.Scope, typedSchema),
			entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan callResult, 1),
		}
		manual := func(context.Context, []byte) ([]byte, error) {
			run.counts.manualCalls++
			run.counts.manualSends++
			return nil, nil
		}
		typed := func(callCtx context.Context, _ []byte) ([]byte, error) {
			run.counts.typedCalls++
			close(run.entered)
			select {
			case <-callCtx.Done():
			case <-run.release:
			}
			if err := callCtx.Err(); err != nil {
				return nil, err
			}
			run.counts.typedSends++
			return []byte(local), nil
		}
		if err := registry.MethodWithTypedBinding(registry.Root(), spec, manual, driver.TypedCallBinding{Schema: typedSchema, Call: typed}); err != nil {
			t.Fatal(err)
		}
		return run
	}
	fenced := register(older, "settings")
	next := register(newer, "other")
	sibling := register(peer, "settings")
	cut := w.capture()
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, run := range []*invocation{fenced, next, sibling} {
		go func(run *invocation) {
			outcome, err := run.bound.Invoke(callCtx, cut, []byte("typed:value"))
			run.finished <- callResult{outcome, err}
		}(run)
		select {
		case <-run.entered:
		case result := <-run.finished:
			t.Fatalf("callback did not enter: %+v", result)
		case <-callCtx.Done():
			t.Fatal(callCtx.Err())
		}
	}
	w.life.fence(tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}, 1, "stopped")
	result := <-fenced.finished
	if result.err != nil || callCtx.Err() != nil {
		t.Fatalf("fence did not finish its invocation: %+v, caller context %v", result, callCtx.Err())
	}
	checkNativeOutcome(t, result.outcome, "", context.Canceled.Error())
	fenced.counts.check(t, methodCounts{typedCalls: 1})
	for _, tc := range []struct {
		run  *invocation
		want string
	}{{next, "other"}, {sibling, "settings"}} {
		close(tc.run.release)
		result := <-tc.run.finished
		if result.err != nil {
			t.Fatal(result.err)
		}
		checkNativeOutcome(t, result.outcome, tc.want, "")
		tc.run.counts.check(t, methodCounts{typedCalls: 1, typedSends: 1})
	}
}

type methodFactory struct {
	typed  driver.NativeMethod
	manual driver.NativeMethod
}

func (f methodFactory) Descriptor() driver.Descriptor {
	return driver.Descriptor{Kinds: []driver.DriverKind{"kind_a"}}
}

func (f methodFactory) Plan(c driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{Driver: "kind_a", Instance: driver.InstanceKey(c.Instance)}}, nil
}

func (f methodFactory) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return methodInstance{f}, nil
}

type methodInstance struct{ methodFactory }

func (i methodInstance) Start(_ context.Context, s driver.Session) error {
	registry, ok := s.Native().(driver.TypedNativeRegistry)
	if !ok {
		return tree.ErrUnavailable
	}
	return registry.MethodWithTypedBinding(registry.Root(), methodSpec("settings"), i.manual, driver.TypedCallBinding{Schema: typedSchema, Call: i.typed})
}

func (methodInstance) FenceWithdrawal() {}

func (methodInstance) Stop(context.Context) driver.CloseReport {
	return driver.CloseReport{Confirmed: true}
}

func TestTypedNativeMethodHostStopCancelsWorkAndKeepsEvidence(t *testing.T) {
	ref := life.Ref{Driver: "kind_a", Instance: "inst.1"}
	var typedCalls, typedSends atomic.Int32
	entered := make(chan struct{})
	owner := &sharedMethod{}
	factory := methodFactory{
		manual: owner.manual,
		typed: func(callCtx context.Context, _ []byte) ([]byte, error) {
			typedCalls.Add(1)
			if err := callCtx.Err(); err != nil {
				return nil, err
			}
			typedSends.Add(1)
			close(entered)
			<-callCtx.Done()
			return []byte("sent; readback unavailable"), callCtx.Err()
		},
	}
	hostCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rt, err := runtime.Open(hostCtx, life.Installation{
		Key: installation, Bridge: bridge, StateDir: t.TempDir(),
		Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	spec := methodSpec("settings")
	method := nativeRef(t, "kind_a", instancePath("kind_a", "inst.1"), tree.KeywordMethods, string(spec.Local))
	bound := bindTyped(t, rt.Tree(), method, spec.Scope, typedSchema)
	if err := rt.Start(hostCtx); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitInitial(hostCtx); err != nil {
		t.Fatal(err)
	}
	cut, err := rt.Cut(hostCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer cut.Close()
	manual, err := rt.Prepare(hostCtx, cut.ID(), method, tree.Input{Encoded: []byte("read")})
	if err != nil {
		t.Fatal(err)
	}

	stopped := make(chan error, 1)
	go func() {
		select {
		case <-entered:
		case <-hostCtx.Done():
			stopped <- hostCtx.Err()
			return
		}
		status, err := rt.Snapshot(ref)
		if err == nil {
			_, err = rt.SetDesired(hostCtx, ref, life.MethodStop, status.DesiredRevision)
		}
		if err != nil {
			stopped <- err
			cancel()
			return
		}
		for {
			status, changed, err := rt.Watch(ref)
			if err != nil || status.ObservedState == life.ObservedStopped {
				stopped <- err
				return
			}
			select {
			case <-changed:
			case <-hostCtx.Done():
				stopped <- hostCtx.Err()
				return
			}
		}
	}()
	outcome, err := bound.Invoke(hostCtx, cut.TreeCut, []byte("typed:value"))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	checkNativeOutcome(t, outcome, "sent; readback unavailable", context.Canceled.Error())
	if _, err := bound.Invoke(hostCtx, cut.TreeCut, []byte("typed:value")); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("typed binding after stop = %v", err)
	}
	if _, err := rt.Invoke(hostCtx, manual); !errors.Is(err, tree.ErrUnavailable) {
		t.Fatalf("prepared manual binding after stop = %v", err)
	}
	if gotCalls, gotSends := typedCalls.Load(), typedSends.Load(); gotCalls != 1 || gotSends != 1 {
		t.Fatalf("stop produced %d typed callbacks, %d sends", gotCalls, gotSends)
	}
	owner.counts.check(t, methodCounts{})
}
