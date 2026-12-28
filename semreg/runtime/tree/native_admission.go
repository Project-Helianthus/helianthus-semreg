package tree

import (
	"context"
	"errors"
	"fmt"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// ErrCutCondition is wrapped by the refusal of a call whose expected cut does
// not match the committed one or cannot be verified. The driver was not called,
// there is no receipt and a prepared call stays unused.
var ErrCutCondition = errors.New("cut condition is not met")

// nativeAdmission is an admitted native call. An invocation without a call was
// not admitted, because live is no longer the prepared registration.
type nativeAdmission struct {
	invoke  nativeInvocation
	live    methodRecord
	cut     *TreeCut
	receipt ReceiptID
}

// admitNative is the one admission point of native calls. It checks the
// expected cut, the handle and the exact live registration as one step, and
// returns with every lock released. The locks are taken in the order commit,
// tree, registry.
func (t *Tree) admitNative(prepared *preparedCall, expected *CutCondition, callerErr error, cancel context.CancelFunc) (nativeAdmission, error) {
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
	admitted.invoke, admitted.live = t.Registry.beginNative(prepared, cancel)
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
