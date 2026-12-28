package tree

import (
	"context"
	"errors"
	"fmt"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// MethodWithTypedBinding registers both callbacks as one native method.
func (b *InstanceRegistry) MethodWithTypedBinding(ref driver.NodeRef, spec driver.MethodSpec, manual driver.NativeMethod, typed driver.TypedCallBinding) error {
	if err := typed.Schema.Validate(); err != nil {
		return fmt.Errorf("typed binding: %w", err)
	}
	if typed.Call == nil {
		return errors.New("typed binding: method is required")
	}
	return b.registerMethod(ref, spec, manual, typed)
}

// TypedMethod is the host's binding of an existing typed entry point to one
// native method, its scope and its typed schema.
type TypedMethod struct {
	tree   *Tree
	method MethodRef
	scope  driver.ScopeID
	schema driver.SchemaRef
}

// BindTypedMethod fixes the target and contract at host composition. The
// member may register later. Each invocation requires the matching binding
// to be present in its cut and current in the registry.
func (t *Tree) BindTypedMethod(method MethodRef, scope driver.ScopeID, schema driver.SchemaRef) (*TypedMethod, error) {
	key, err := ParseKey(string(method))
	if err != nil {
		return nil, err
	}
	if key.Domain != KeywordNative || key.Facet != KeywordMethods || key.Node.Instance == "" || key.Node.Installation != t.cfg.Registry.Installation {
		return nil, keyError("%s is not an instance native method in this installation", method)
	}
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if err := schema.Validate(); err != nil {
		return nil, err
	}
	return &TypedMethod{tree: t, method: method, scope: scope, schema: schema}, nil
}

// Invoke synchronously calls the binding on an open capture of this tree.
// The host validates its public arguments and authority before invoking it.
// The driver validates the encoded input against its declared schema. The
// returned native outcome is detached and has no raw receipt.
func (b *TypedMethod) Invoke(ctx context.Context, cut *TreeCut, input []byte) (Outcome, error) {
	return b.invoke(ctx, cut, input, nil)
}

// InvokeExpecting is Invoke on the condition that the expected cut is still the
// committed one when the call is admitted. Otherwise it returns
// ErrCutCondition and the driver is not called. A context that ended by then
// refuses the call too, with the context's error.
func (b *TypedMethod) InvokeExpecting(ctx context.Context, cut *TreeCut, input []byte, expected CutCondition) (Outcome, error) {
	return b.invoke(ctx, cut, input, &expected)
}

func (b *TypedMethod) invoke(ctx context.Context, cut *TreeCut, input []byte, expected *CutCondition) (Outcome, error) {
	if b == nil || cut == nil || cut.tree != b.tree {
		return Outcome{}, treeError(semreg.DanglingReference, "cut belongs to another tree")
	}
	open, err := b.tree.openCut(cut.id)
	if err != nil {
		return Outcome{}, err
	}
	call, err := b.tree.prepareNative(open, b.method, input, b)
	if err != nil {
		return Outcome{}, err
	}
	defer open.takeNativeInput(call)
	return b.tree.callNative(ctx, call, expected)
}

type nativePreparation struct {
	registration uint64
	typed        bool
}

func (t *Tree) prepareNative(cut *TreeCut, method MethodRef, input []byte, binding *TypedMethod) (*preparedCall, error) {
	held, ok := cut.reg.methods[string(method)]
	if !ok {
		return nil, treeError(semreg.DanglingReference, "method is not in the cut")
	}
	live, _ := t.Registry.method(string(method))
	if !live.matches(held.registration) {
		return nil, t.nativeMethodUnavailable(method, live)
	}
	if binding != nil && (held.typed.Schema != binding.schema || held.spec.Scope != binding.scope) {
		return nil, fmt.Errorf("%w: method %s does not provide the selected typed schema and scope", ErrUnavailable, method)
	}
	call := &preparedCall{
		method: method, cut: cut.id,
		native: &nativePreparation{registration: held.registration, typed: binding != nil},
	}
	cut.nativeInput(call, input)
	return call, nil
}

func (m methodRecord) matches(registration uint64) bool {
	return m.call != nil && !m.withdrawn && m.registration == registration
}

func (t *Tree) nativeMethodUnavailable(method MethodRef, live methodRecord) error {
	if live.call == nil || live.withdrawn {
		return fmt.Errorf("%w: method %s is withdrawn (%s)", ErrUnavailable, method, t.stateText(live.instance))
	}
	return fmt.Errorf("%w: method %s was replaced by another generation", ErrUnavailable, method)
}

type nativeInvocation struct {
	call   driver.NativeMethod
	finish func()
}

// beginNative checks the exact registration and enrolls a typed callback's
// cancel function under the same lock used to withdraw that registration. The
// caller's end is checked last, after every wait for a lock.
func (r *Registry) beginNative(prepared *preparedCall, end *callerEnd, cancel context.CancelFunc) (nativeInvocation, methodRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.methods[string(prepared.method)]
	if m == nil {
		return nativeInvocation{}, methodRecord{}, false
	}
	if !m.matches(prepared.native.registration) {
		return nativeInvocation{}, *m, false
	}
	if end.reached() {
		return nativeInvocation{}, methodRecord{}, true
	}
	if !prepared.native.typed {
		return nativeInvocation{call: m.call, finish: func() {}}, methodRecord{}, false
	}
	if m.runningTyped == nil {
		m.runningTyped = make(map[*context.CancelFunc]struct{})
	}
	m.runningTyped[&cancel] = struct{}{}
	return nativeInvocation{call: m.typed.Call, finish: func() {
		r.mu.Lock()
		delete(m.runningTyped, &cancel)
		r.mu.Unlock()
	}}, methodRecord{}, false
}

func (t *Tree) callNative(ctx context.Context, prepared *preparedCall, expected *CutCondition) (Outcome, error) {
	// Manual callbacks receive the caller's context and decide how to handle cancellation.
	// Under a cut condition, a context that ended before admission refuses the call.
	// The caller's context is only used outside the admission locks.
	caller := ctx
	var end *callerEnd
	if expected != nil {
		end = endOf(caller)
	}
	var callerErr error
	var cancel context.CancelFunc
	if prepared.native.typed {
		callerErr = ctx.Err()
		// A fence cancels under the registry lock. Canceling a context calls
		// methods of its parent, so the parent of the canceled one is a context
		// of our own and not the caller's.
		parent, release := context.WithCancel(ctx)
		defer release()
		ctx, cancel = context.WithCancel(parent)
		defer cancel()
	}
	admitted, err := t.admitNative(prepared, expected, callerErr, end, cancel)
	if err != nil {
		return Outcome{}, err
	}
	if admitted.ended {
		return Outcome{}, endError(caller)
	}
	if admitted.invoke.call == nil {
		return Outcome{}, t.nativeMethodUnavailable(prepared.method, admitted.live)
	}
	defer admitted.invoke.finish()
	input := admitted.cut.takeNativeInput(prepared)
	if prepared.native.typed {
		if err := ctx.Err(); err != nil {
			return Outcome{}, err
		}
	}
	outcome := Outcome{Receipt: admitted.receipt}
	result, err := admitted.invoke.call(ctx, input)
	outcome.Native = cloneBytes(result)
	if err != nil {
		outcome.Error = err.Error()
	}
	return outcome, nil
}
