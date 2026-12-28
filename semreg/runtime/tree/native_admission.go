package tree

import (
	"context"
	"errors"
	"fmt"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// ErrCutCondition is wrapped by the refusal of a call whose expected cut does
// not match the committed one or cannot be verified. The driver was not called,
// there is no receipt and a prepared call stays unused.
var ErrCutCondition = errors.New("cut condition is not met")

// callerEnd is what tells that a caller's context has ended. It is read from the
// context before the admission locks, so checking it under them calls none of
// the context's methods.
type callerEnd struct {
	done     <-chan struct{}
	deadline time.Time
	bounded  bool
}

func endOf(ctx context.Context) *callerEnd {
	deadline, bounded := ctx.Deadline()
	return &callerEnd{done: ctx.Done(), deadline: deadline, bounded: bounded}
}

// reached compares the deadline itself too, because the context's timer may
// fire late. A nil end is never reached.
func (e *callerEnd) reached() bool {
	if e == nil {
		return false
	}
	select {
	case <-e.done:
		return true
	default:
		return e.bounded && !time.Now().Before(e.deadline)
	}
}

// endError is the error of a context whose end was reached. A context without
// an error yet has passed its deadline before its timer fired.
func endError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return context.DeadlineExceeded
}

// nativeAdmission is an admitted native call. An invocation without a call was
// not admitted: the caller's context had ended, or live is no longer the
// prepared registration.
type nativeAdmission struct {
	invoke  nativeInvocation
	live    methodRecord
	ended   bool
	cut     *TreeCut
	receipt ReceiptID
}

// admitNative is the one admission point of native calls. It checks the
// expected cut, the handle, the exact live registration and the end of a
// conditional caller as one step, and returns with every lock released. The
// locks are taken in the order commit, tree, registry.
func (t *Tree) admitNative(prepared *preparedCall, expected *CutCondition, callerErr error, end *callerEnd, cancel context.CancelFunc) (nativeAdmission, error) {
	release, conditionErr := t.holdCut(expected)
	defer release()
	t.mu.Lock()
	defer t.mu.Unlock()
	if prepared.used {
		return nativeAdmission{}, ErrUsed
	}
	cut, ok := t.cuts[prepared.cut]
	if !ok {
		return nativeAdmission{}, treeError(semreg.DanglingReference, "cut is not open")
	}
	if callerErr != nil {
		return nativeAdmission{}, callerErr
	}
	if conditionErr != nil {
		return nativeAdmission{}, conditionErr
	}
	admitted := nativeAdmission{cut: cut}
	admitted.invoke, admitted.live, admitted.ended = t.Registry.beginNative(prepared, end, cancel)
	if admitted.invoke.call == nil {
		return admitted, nil
	}
	prepared.used = true
	if !prepared.native.typed {
		t.sequence++
		admitted.receipt = ReceiptID(fmt.Sprintf("receipt-%d", t.sequence))
	}
	return admitted, nil
}

// holdCut verifies the condition against the cut source and holds its commits.
// The release function is never nil.
func (t *Tree) holdCut(expected *CutCondition) (func(), error) {
	none := func() {}
	if expected == nil {
		return none, nil
	}
	if err := expected.CutID.Validate(); err != nil {
		return none, fmt.Errorf("%w: cut id: %w", ErrCutCondition, err)
	}
	if err := expected.Scope.Validate(); err != nil {
		return none, fmt.Errorf("%w: scope: %w", ErrCutCondition, err)
	}
	holder, ok := t.cfg.Cuts.(CutHolder)
	if !ok {
		return none, fmt.Errorf("%w: the cut source cannot verify it", ErrCutCondition)
	}
	release, err := holder.HoldCut(*expected)
	if err != nil {
		return none, fmt.Errorf("%w: %w", ErrCutCondition, err)
	}
	return release, nil
}
