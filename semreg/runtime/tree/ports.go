package tree

import (
	"context"
	"fmt"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// CutView is one captured cut as the cut source hands it over: the scoped
// CutRef (identifier, completeness, member vector and the omission vector with
// each omitted asset's existing reason), the graph cut, the member snapshots the
// cut was assembled from, the retention context (the retained CutStore and the
// catalog held with that cut) and the evaluation context of the captured owner
// view, retained with that view.
type CutView struct {
	Ref        graph.CutRef
	Cut        *graph.Cut
	Members    []semreg.Snapshot
	Store      *graph.CutStore
	Catalog    *graph.Catalog
	Evaluation semreg.EvaluationContext
	// Evaluations are the contexts a lens page token of this cut may still
	// bind, beginning with Evaluation. Nil means only Evaluation is tried.
	// An empty list means a page token has no evaluation on this capture.
	Evaluations   []semreg.EvaluationContext
	Cursor        driver.Cursor
	SettingRoutes []driver.SettingRoute
	// Seq is the retained slot of this capture. Zero means the cut source
	// does not distinguish slots. A later capture of the same reference
	// replaces the session view only when the slot differs: the previous
	// slot expired, and the page is the new evaluation.
	Seq uint64
	// CheckRetention checks replay history without changing the source's
	// current capture or global pin. Nil uses the ordinary cut lookup.
	CheckRetention func() error
	// UnwrapLensToken checks the token's capture scope and returns the graph
	// token. Nil means the cut source uses graph tokens directly.
	UnwrapLensToken func(token string) (string, bool)
	// OnToken records the issuing evaluation and returns the continuation
	// token to hand to the caller. Nil leaves the graph token as issued.
	OnToken func(ref graph.CutRef, eval semreg.EvaluationContext, token string) string
	// LensAttempts returns other retained captures of this cut. A page token
	// binds the omission vector of the capture that issued it. Only a lens read
	// that carries a page token calls it. Nil means there are none.
	LensAttempts func() []LensAttempt
}

// LensAttempt is one retained capture a lens page token of the same cut may
// still bind. Cut and Members are the body of that capture. A continuation
// reads them, so a later capture of the same digest cannot change the
// completeness the token resumes.
type LensAttempt struct {
	Ref         graph.CutRef
	Cut         *graph.Cut
	Members     []semreg.Snapshot
	NotIncluded []graph.NotIncludedAsset
	Evaluations []semreg.EvaluationContext
}

// CutSource is the injected cut port. Capture reads the newest cut inside the
// filter; Lookup is the exact retained-cut lookup for a pinned cut; Resume
// returns the semantic commits after a cursor or an explicit resync.
type CutSource interface {
	Capture(context.Context, driver.Filter) (CutView, error)
	Lookup(context.Context, graph.CutRef) (CutView, error)
	Resume(context.Context, driver.Cursor, driver.Filter) (driver.Changes, error)
}

// CutCondition is the graph cut a native call expects at its admission. The call
// is admitted only while the committed snapshots of Scope still have this
// identity: sha256 over the graph cut contract and the members sorted by asset.
// The commit position, completeness and omissions are not part of it.
type CutCondition struct {
	CutID semreg.Digest
	// Scope is the filter the expected cut was captured with. An empty filter
	// is every asset, as in Capture.
	Scope driver.Filter
}

// CutHolder is an optional extension of CutSource for conditional native calls.
// HoldCut compares the condition with the snapshots committed at that moment,
// not with a retained capture. On success no commit takes effect until release
// is called. The tree calls release once, before it invokes a driver, and calls
// nothing else of the source in between. On error nothing is held.
type CutHolder interface {
	HoldCut(CutCondition) (release func(), err error)
}

// ExpiredError is what Lookup returns for a pinned cut it no longer retains.
type ExpiredError struct {
	CutID     semreg.Digest
	ExpiredAt time.Time
}

// Error reports the expiration of the pinned cut.
func (e *ExpiredError) Error() string {
	return fmt.Sprintf("cut %s expired at %s", e.CutID, e.ExpiredAt.UTC().Format(time.RFC3339Nano))
}

// InstanceRef names one instance of a driver kind.
type InstanceRef struct {
	Driver   driver.DriverKind
	Instance driver.InstanceKey
}

// InstanceState is the lifecycle state of an instance as its owner names it,
// with the generation it belongs to. The tree does not interpret the name.
type InstanceState struct {
	Name       string `json:"name"`
	Generation uint64 `json:"generation"`
}

// Fence is a generation-fence callback: every registration of the instance
// made at or before the generation is withdrawn.
type Fence struct {
	Instance   InstanceRef
	Generation uint64
}

// LifecycleSource is the injected lifecycle port.
type LifecycleSource interface {
	State(InstanceRef) (InstanceState, error)
	OnFence(func(Fence)) (stop func())
}

// ReceiptID identifies one call.
type ReceiptID string

// PreparedID identifies one prepared call.
type PreparedID string

// Input is the typed input of a method. A semantic method takes the operation
// request; a native method takes its encoded argument.
type Input struct {
	Request *driver.OperationRequest
	Encoded []byte
}

// CallOptions are the options of Call. Timeout is the finite authority of a
// semantic call that its request does not carry. ExpectedCut makes a native call
// conditional on that cut and on a caller context that has not ended at
// admission; nil leaves the call unconditional. A semantic call
// states its expected revisions in its request and is refused with a cut
// condition.
type CallOptions struct {
	Timeout     time.Duration
	ExpectedCut *CutCondition
}

// PortPrepared is what the dispatcher returns from Prepare.
type PortPrepared struct {
	ID      PreparedID
	Request driver.OperationRequest
}

// PortReceipt is what the dispatcher returns from Call: the one receipt and,
// when the dispatcher has it, the operation result.
type PortReceipt struct {
	ID     ReceiptID
	Result *driver.OperationResult
}

// OperationPort is the injected operation port: Prepare, Call and Outcome of the
// one dispatcher. The synchronous call-bound path is the scoped session's and is
// not on this port.
type OperationPort interface {
	Prepare(context.Context, graph.CutRef, semreg.DefinitionRef, Input) (PortPrepared, error)
	Call(context.Context, PortPrepared, CallOptions) (PortReceipt, error)
	Outcome(context.Context, ReceiptID) (driver.OperationResult, error)
}
