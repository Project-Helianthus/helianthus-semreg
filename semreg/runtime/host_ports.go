package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// hostCuts is the tree's cut port over the SS07 service.
type hostCuts struct {
	svc *Service
	// The latest committed identity resolution, guarded by svc.mu.
	resolved   identity.Resolution
	resolvedAt driver.Cursor
}

// captureSink receives what one capture produced: the scoped cut reference and
// the identity resolution at that same cut, so a caller reads the values of its
// own capture. View is that capture, including the slot it stored.
type captureSink struct {
	Ref      graph.CutRef
	Cursor   driver.Cursor
	Identity identity.Resolution
	Links    []identity.Link
	View     View
	haveView bool
}

type refSinkKey struct{}

func withRefSink(ctx context.Context, sink *captureSink) context.Context {
	return context.WithValue(ctx, refSinkKey{}, sink)
}

var _ tree.CutSource = (*hostCuts)(nil)

func (h *hostCuts) viewOf(v View) tree.CutView {
	return tree.CutView{
		Ref: v.Ref, Cut: v.Cut, Members: v.graphMembers, Store: h.svc.store, Catalog: v.Catalog,
		Evaluation: v.Evaluation, Evaluations: lensContexts(v, v.evalFiltered), Cursor: v.Cursor, SettingRoutes: v.Routes,
		Seq: v.seq,
		UnwrapLensToken: func(token string) (string, bool) {
			raw, filtered := unwrapLensToken(token)
			return raw, filtered == v.evalFiltered
		},
		OnToken: func(ref graph.CutRef, eval semreg.EvaluationContext, token string) string {
			h.svc.noteLensToken(ref, eval, v.evalFiltered)
			return wrapLensToken(token, v.evalFiltered)
		},
	}
}

func (h *hostCuts) Capture(ctx context.Context, filter driver.Filter) (tree.CutView, error) {
	for {
		view, err := h.svc.CaptureView(ctx, filter)
		if err != nil {
			return tree.CutView{}, err
		}
		// Use the committed resolution if it pins this same position and cut.
		// For a different scope, resolve that scope while the position is still
		// held; if a commit intervened, take the capture again.
		h.svc.mu.Lock()
		if h.svc.cursorAt(h.svc.position) != view.Cursor {
			h.svc.mu.Unlock()
			if err := ctx.Err(); err != nil {
				return tree.CutView{}, err
			}
			continue
		}
		if sink, ok := ctx.Value(refSinkKey{}).(*captureSink); ok {
			resolution := h.resolved
			if h.resolvedAt == view.Cursor && resolution.Cut == view.Cut.ID() {
				resolution = cloneResolution(resolution)
			} else {
				resolution, err = h.svc.ledger.Resolve(view.Cut)
				if err != nil {
					h.svc.mu.Unlock()
					return tree.CutView{}, err
				}
			}
			sink.Ref, sink.Cursor, sink.Identity, sink.Links = view.Ref, view.Cursor, resolution, h.svc.ledger.Links()
			sink.View = view
			sink.haveView = true
		}
		h.svc.mu.Unlock()
		return h.viewOf(view), nil
	}
}

func (h *hostCuts) CaptureGroupViews(ctx context.Context, filters []driver.Filter) ([]tree.CutView, error) {
	views, err := h.svc.captureGroupViews(ctx, filters)
	if err != nil {
		return nil, err
	}
	out := make([]tree.CutView, len(views))
	for i, view := range views {
		out[i] = h.viewOf(view)
	}
	return out, nil
}

func cloneResolution(r identity.Resolution) identity.Resolution {
	r.Resources = cloneOf(r.Resources)
	for i := range r.Resources {
		r.Resources[i].Members = cloneOf(r.Resources[i].Members)
		for j := range r.Resources[i].Members {
			r.Resources[i].Members[j].Keys = cloneOf(r.Resources[i].Members[j].Keys)
		}
	}
	r.Findings = cloneOf(r.Findings)
	for i := range r.Findings {
		r.Findings[i].Members = cloneOf(r.Findings[i].Members)
	}
	return r
}

func (h *hostCuts) Lookup(ctx context.Context, ref graph.CutRef) (tree.CutView, error) {
	view, err := h.svc.Lookup(ctx, ref)
	if err != nil {
		return tree.CutView{}, err
	}
	out := h.viewOf(view)
	if idOnly(ref) {
		id, current := view.Ref.CutID, view.Ref
		out.LensAttempts = func() []tree.LensAttempt { return h.lensAttempts(id, current) }
	}
	return out, nil
}

func (h *hostCuts) lensAttempts(id semreg.Digest, current graph.CutRef) []tree.LensAttempt {
	others := h.svc.otherCaptures(id, current)
	if len(others) == 0 {
		return nil
	}
	out := make([]tree.LensAttempt, 0, len(others))
	for _, view := range others {
		out = append(out, tree.LensAttempt{
			Ref:         view.Ref,
			Cut:         view.Cut,
			Members:     append([]semreg.Snapshot(nil), view.graphMembers...),
			NotIncluded: append([]graph.NotIncludedAsset(nil), view.Omissions...),
			Evaluations: lensContexts(view, false),
		})
	}
	return out
}

func (h *hostCuts) Resume(ctx context.Context, cursor driver.Cursor, filter driver.Filter) (driver.Changes, error) {
	return h.svc.Resume(ctx, cursor, filter)
}

// hostLifecycle is the tree's lifecycle port over the supervisor. Fence
// callbacks fire when a generation actually stops.
type hostLifecycle struct {
	mu   sync.Mutex
	sup  *life.Supervisor
	next int
	subs map[int]func(tree.Fence)
}

var _ tree.LifecycleSource = (*hostLifecycle)(nil)

func (l *hostLifecycle) State(ref tree.InstanceRef) (tree.InstanceState, error) {
	l.mu.Lock()
	sup := l.sup
	l.mu.Unlock()
	if sup == nil {
		return tree.InstanceState{}, errors.New("runtime: the supervisor is not open")
	}
	status, err := sup.Snapshot(life.Ref{Driver: ref.Driver, Instance: ref.Instance})
	if err != nil {
		return tree.InstanceState{}, err
	}
	return tree.InstanceState{Name: string(status.ObservedState), Generation: uint64(status.Generation)}, nil
}

func (l *hostLifecycle) OnFence(fn func(tree.Fence)) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.subs == nil {
		l.subs = map[int]func(tree.Fence){}
	}
	l.next++
	id := l.next
	l.subs[id] = fn
	return func() {
		l.mu.Lock()
		delete(l.subs, id)
		l.mu.Unlock()
	}
}

func (l *hostLifecycle) fence(f tree.Fence) {
	l.mu.Lock()
	fns := make([]func(tree.Fence), 0, len(l.subs))
	for _, fn := range l.subs {
		fns = append(fns, fn)
	}
	l.mu.Unlock()
	for _, fn := range fns {
		fn(f)
	}
}

// hostOperations is the tree's operation port over the SS08 router.
type hostOperations struct {
	router *call.Router

	mu       sync.Mutex
	sequence uint64
	results  map[tree.ReceiptID]driver.OperationResult
}

var _ tree.OperationPort = (*hostOperations)(nil)

func (o *hostOperations) Prepare(_ context.Context, cut graph.CutRef, operation semreg.DefinitionRef, input tree.Input) (tree.PortPrepared, error) {
	if input.Request == nil {
		return tree.PortPrepared{}, errors.New("runtime: a semantic method takes an operation request")
	}
	if input.Request.Operation != operation {
		return tree.PortPrepared{}, errors.New("runtime: the request names another operation than the selected method")
	}
	inCut := false
	for _, member := range cut.Members {
		if member.AssetID == input.Request.AssetID {
			inCut = true
			break
		}
	}
	if !inCut {
		return tree.PortPrepared{}, errors.New("runtime: the request names an asset that is not in the selected cut")
	}
	// The prepared request keeps its own copy of the typed input, so a later
	// edit of the caller's slices leaves what was prepared unchanged.
	encoded, err := json.Marshal(input.Request)
	if err != nil {
		return tree.PortPrepared{}, err
	}
	var request driver.OperationRequest
	if err := json.Unmarshal(encoded, &request); err != nil {
		return tree.PortPrepared{}, err
	}
	request.Timeout = input.Request.Timeout
	o.mu.Lock()
	o.sequence++
	id := tree.PreparedID(fmt.Sprintf("op-prepared-%d", o.sequence))
	o.mu.Unlock()
	return tree.PortPrepared{ID: id, Request: request}, nil
}

func (o *hostOperations) Call(ctx context.Context, prepared tree.PortPrepared, options tree.CallOptions) (tree.PortReceipt, error) {
	request := prepared.Request
	if request.Timeout <= 0 {
		request.Timeout = options.Timeout
	}
	ctx = call.WithCaller(ctx, call.Caller{Surface: hostSurface()})
	result, err := o.router.Invoke(ctx, request)
	if err != nil {
		return tree.PortReceipt{}, err
	}
	o.mu.Lock()
	o.sequence++
	id := tree.ReceiptID(fmt.Sprintf("op-receipt-%d", o.sequence))
	if o.results == nil {
		o.results = map[tree.ReceiptID]driver.OperationResult{}
	}
	o.results[id] = cloneResult(result)
	o.mu.Unlock()
	returned := cloneResult(result)
	return tree.PortReceipt{ID: id, Result: &returned}, nil
}

func (o *hostOperations) Outcome(_ context.Context, id tree.ReceiptID) (driver.OperationResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	result, ok := o.results[id]
	if !ok {
		return driver.OperationResult{}, errors.New("runtime: no operation receipt")
	}
	return cloneResult(result), nil
}

// cloneResult copies the nested compound execution, so no holder of a returned
// receipt or outcome can edit the recorded result.
func cloneResult(r driver.OperationResult) driver.OperationResult {
	if r.CompoundExecution != nil {
		execution := *r.CompoundExecution
		execution.Steps = append([]driver.CompoundStep(nil), execution.Steps...)
		r.CompoundExecution = &execution
	}
	return r
}

// hostInput is the SemanticInput of one consuming session: SS07 capture and
// resume through SS09's scoped input over the same cut source, with the
// session's pin kept for later formula publication.
type hostInput struct {
	scoped  *tree.ScopedInput
	session *Session

	mu       sync.Mutex
	captured *driver.Cursor
	// afterScoped runs after the scoped view is saved and before this
	// session records the slot of that capture. Tests recreate the reference
	// in that gap. It is nil outside those tests. It runs without the service
	// lock and must not call this input.
	afterScoped func()
}

var _ driver.SemanticInput = (*hostInput)(nil)
var _ driver.GroupedSemanticInput = (*hostInput)(nil)

func (h *hostInput) Capture(ctx context.Context, filter driver.Filter) (driver.SemanticCut, error) {
	var sink captureSink
	cut, err := h.scoped.Capture(withRefSink(ctx, &sink), filter)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	if h.afterScoped != nil {
		h.afterScoped()
	}
	h.session.Pin(cut.Ref)
	// The slot is the one this capture stored. Looking it up again can observe
	// a replacement written after the scoped view was saved, and the digest
	// read would then keep the expired evaluation because the recorded slot
	// matches that replacement. When this session recaptures the expired
	// reference itself, the scoped view is the new slot, and the next lens
	// page reads that evaluation.
	if sink.haveView {
		h.session.svc.noteSessionCut(h.session, sink.View)
	}
	// The cut carries no cursor; the commit position of this very capture is
	// kept here, so the session resumes from its own baseline.
	cursor := sink.Cursor
	h.mu.Lock()
	h.captured = &cursor
	h.mu.Unlock()
	return cut, nil
}

// CaptureGroups forwards scoped group reads. The session's single-capture pin
// and implicit resume cursor still belong to its last ordinary Capture.
func (h *hostInput) CaptureGroups(ctx context.Context, filters []driver.Filter) (driver.GroupedCapture, error) {
	return h.scoped.CaptureGroups(ctx, filters)
}

// Resume returns the commits after the cursor. The zero cursor stands for the
// commit position of this session's latest capture; a session that has not
// captured has no such position.
func (h *hostInput) Resume(ctx context.Context, cursor driver.Cursor, filter driver.Filter) (driver.Changes, error) {
	if cursor == (driver.Cursor{}) {
		h.mu.Lock()
		own := h.captured
		h.mu.Unlock()
		if own == nil {
			return driver.Changes{}, errors.New("runtime: no capture to resume from")
		}
		cursor = *own
	}
	return h.scoped.Resume(ctx, cursor, filter)
}

func (h *hostInput) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	if err := h.rejectRecreatedSlot(ctx, ref); err != nil {
		return graph.LensResult{}, err
	}
	ref, err := boundSessionRef(h.session, ref)
	if err != nil {
		return graph.LensResult{}, err
	}
	return h.scoped.RetrieveLens(ctx, ref, request)
}

// rejectRecreatedSlot is the retained-slot check for a digest read. The
// scoped tree keeps the captured view whenever lookup of the reference
// succeeds, including when retention rewrote that reference as a new slot.
func (h *hostInput) rejectRecreatedSlot(ctx context.Context, ref graph.CutRef) error {
	if h.session == nil {
		return nil
	}
	_, ok, err := (&Input{svc: h.session.svc, session: h.session}).ownCapture(ctx, ref)
	if !ok {
		return nil
	}
	return err
}

func (h *hostInput) SumMembers(ctx context.Context, ref graph.CutRef, request graph.LensRequest, fact semreg.DefinitionRef, scope semreg.ResourceID) (graph.MemberSum, error) {
	if err := h.rejectRecreatedSlot(ctx, ref); err != nil {
		return graph.MemberSum{}, err
	}
	ref, err := boundSessionRef(h.session, ref)
	if err != nil {
		return graph.MemberSum{}, err
	}
	return h.scoped.SumMembers(ctx, ref, request, fact, scope)
}
