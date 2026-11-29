// Package runtime captures one coherent cut of an installation and resumes
// from that cut's cursor. Publication goes through each instance session's own
// transaction. The graph cut, its retention and its paging are the v1 store's.
package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// Options is the installation clock, the incarnation of this process and the
// monotonic point the owner supplies for evaluation. The cut store is the v1
// store timed by that clock. The catalog defaults to the embedded catalog.
type Options struct {
	Incarnation       string
	Clock             life.Clock
	EvaluateMonotonic v1.MonotonicPoint
	Catalog           *graph.Catalog
}

// View is one captured cut: the graph cut, the member snapshots of that same
// capture, the catalog, the evaluation context, the overlay and the omissions.
// Scope is part of the view, so two captures that share a graph digest and
// differ in scope stay distinct.
type View struct {
	Ref        graph.CutRef
	Cut        *graph.Cut
	Members    []v1.Snapshot
	Catalog    *graph.Catalog
	Evaluation v1.EvaluationContext
	Cursor     driver.Cursor
	Routes     []driver.SettingRoute
	Omissions  []graph.NotIncludedAsset
	Evals      map[sources.SourceKey]sources.MemberEvaluation
	Overlay    []OverlayLink
	Sources    []driver.Source
	Filter     driver.Filter
	Nodes      []placedNode
	Elements   []elementHold
	// evaluations are contexts a lens page token still names, other than
	// Evaluation. Evaluation itself stays the context a read without a page
	// token serves. until is the token retention of each of those contexts,
	// and evalHeld is that retention for Evaluation. A capture that issued
	// no page token adds nothing here.
	// evalFiltered is set when Evaluation came from a filtered capture.
	// holdFiltered is that fact for evaluations[i]. A graph pin does not
	// continue a filtered capture's token. seq is this retained slot: an
	// in-place recapture keeps it, a capture stored after the slot was
	// dropped is a different one, and so is a capture the store recreated
	// because Retain ran at the demoted cut's deadline.
	// suppressTokenEval is set on a copy a pin read is about to serve. The
	// current evaluation compares equal to a filtered capture's page token,
	// and this pin has not issued that token. recordPinIssue is set on that
	// same copy so a page the pin issues is recorded as its own.
	evaluations       []v1.EvaluationContext
	until             []time.Time
	evalHeld          time.Time
	evalFiltered      bool
	holdFiltered      []bool
	seq               uint64
	suppressTokenEval bool
	recordPinIssue    bool
}

// elementHold is the source resolution of one element at the capture, so a
// later publication does not rewrite that cut's view.
type elementHold struct {
	Element driver.Element
	State   sources.ElementState
}

// Service is the SemReg runtime a host or a consuming driver reads and
// publishes through.
type Service struct {
	mu             sync.Mutex
	catalog        *graph.Catalog
	store          *graph.CutStore
	storeClock     *storeClock
	clock          life.Clock
	eval           v1.MonotonicPoint
	opened         uint64
	incarnation    string
	ledger         *identity.Ledger
	table          *sources.Table
	receipt        *receiptClock
	kernels        map[v1.AssetID]*v1.PublicationKernel
	known          map[v1.AssetID]graph.NotIncludedReason
	hidden         map[v1.AssetID]bool
	ownerOf        map[v1.AssetID]life.InstanceID
	owners         map[string]factOwner
	basis          map[string]v1.Snapshot
	stopped        map[string]bool
	assetOf        map[string]v1.AssetID
	declared       map[string]driver.Source
	overlay        []OverlayLink
	routes         []routeRec
	position       uint64
	history        []histRec
	waiters        []chan struct{}
	views          map[string]*View
	unfilteredByID map[v1.Digest]*View
	lastByID       map[v1.Digest]*View
	keysByID       map[v1.Digest][]string
	demoted        map[v1.Digest]time.Time
	storeDemoted   map[v1.Digest]time.Time
	demotedOrder   []demotion
	newest         v1.Digest
	recovery       *Recovery
	failed         map[life.InstanceID]bool
	fencedGen      map[string]bool
	sessions       []*Session
	sessionCut     map[*Session]View
	// filteredIssued are evaluations a filtered capture issued a page token
	// for. pinIssued are evaluations a graph-pin read has since issued.
	// The token carries no filter. When the filtered capture and the
	// unfiltered capture share one clock sample, the pin must not continue
	// that token until a pin read has issued it.
	filteredIssued map[v1.Digest][]v1.EvaluationContext
	pinIssued      map[v1.Digest][]v1.EvaluationContext
	nextSeq        uint64
	// beforeRetain, when set, runs after the store clock is armed and before
	// Retain reads it. Tests place a store read in that gap. It is nil
	// outside those tests. It runs while the service lock is held and must
	// not call the service.
	beforeRetain func()
	// afterRetain, when set, runs after the store accepts a cut and before
	// the expiry decision reads the clock sample that retain took. Tests
	// place a store read in that gap. It is nil outside those tests.
	afterRetain  func()
	nodes        []placedNode
	installation string
	bridge       driver.BridgeID
}

// placedNode is one node this runtime allocated for the installation.
type placedNode struct {
	Ref  driver.NodeRef
	Kind v1.DefinitionID
	Key  driver.NodeKey
}

type factOwner struct {
	Ref      driver.SourceRef
	Asset    v1.AssetID
	ID       v1.CandidateID
	Revision v1.Uint64
	Inferred bool
}

type routeRec struct {
	Route      driver.SettingRoute
	Asset      v1.AssetID
	Source     v1.SourceID
	Epoch      v1.SourceEpochID
	Generation v1.Uint64
	Live       bool
}

type histRec struct {
	Position  uint64
	Changed   v1.AssetID
	Snapshots []v1.Snapshot
	Routes    []driver.SettingRoute
}

// demotion is one time a cut stopped being the newest. The queue is in the
// order those times were recorded, so dropping expired cuts does not walk
// every capture the process has made.
type demotion struct {
	id v1.Digest
	at time.Time
}

type receiptClock struct {
	mu          sync.Mutex
	sample      func() v1.MonotonicPoint
	forced      *v1.MonotonicPoint
	publication *v1.MonotonicPoint
}

func (c *receiptClock) now() v1.MonotonicPoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.forced != nil {
		return *c.forced
	}
	return c.sample()
}

func (c *receiptClock) force(p v1.MonotonicPoint) {
	c.mu.Lock()
	c.forced = &p
	c.mu.Unlock()
}

func (c *receiptClock) pinPublication(p v1.MonotonicPoint) {
	c.mu.Lock()
	c.publication = &p
	c.mu.Unlock()
}

func (c *receiptClock) publicationPoint() (v1.MonotonicPoint, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.publication == nil {
		return v1.MonotonicPoint{}, false
	}
	return *c.publication, true
}

func (c *receiptClock) clear() {
	c.mu.Lock()
	c.forced = nil
	c.publication = nil
	c.mu.Unlock()
}

// NewCutService builds a runtime over the owner's clock and evaluation point.
func NewCutService(opts Options) (*Service, error) {
	if opts.Clock == nil {
		return nil, errors.New("runtime: a clock is required")
	}
	if opts.Incarnation == "" {
		return nil, errors.New("runtime: an incarnation is required")
	}
	if err := opts.EvaluateMonotonic.Validate(); err != nil {
		return nil, fmt.Errorf("runtime: evaluate monotonic: %w", err)
	}
	opened, err := opts.Clock.Sample()
	if err != nil {
		return nil, fmt.Errorf("runtime: clock: %w", err)
	}
	catalog := opts.Catalog
	if catalog == nil {
		loaded, err := graph.Embedded()
		if err != nil {
			return nil, err
		}
		catalog = loaded
	}
	alloc, err := identity.NewAllocator(identity.NewMemoryStore(), catalog)
	if err != nil {
		return nil, err
	}
	ledger, err := identity.NewLedger(alloc)
	if err != nil {
		return nil, err
	}
	svc := &Service{
		catalog:        catalog,
		clock:          opts.Clock,
		eval:           opts.EvaluateMonotonic,
		opened:         opened,
		incarnation:    opts.Incarnation,
		ledger:         ledger,
		kernels:        map[v1.AssetID]*v1.PublicationKernel{},
		known:          map[v1.AssetID]graph.NotIncludedReason{},
		hidden:         map[v1.AssetID]bool{},
		ownerOf:        map[v1.AssetID]life.InstanceID{},
		owners:         map[string]factOwner{},
		basis:          map[string]v1.Snapshot{},
		stopped:        map[string]bool{},
		assetOf:        map[string]v1.AssetID{},
		declared:       map[string]driver.Source{},
		views:          map[string]*View{},
		unfilteredByID: map[v1.Digest]*View{},
		lastByID:       map[v1.Digest]*View{},
		keysByID:       map[v1.Digest][]string{},
		demoted:        map[v1.Digest]time.Time{},
		storeDemoted:   map[v1.Digest]time.Time{},
		failed:         map[life.InstanceID]bool{},
		fencedGen:      map[string]bool{},
	}
	svc.storeClock = &storeClock{now: func() time.Time { return svc.clock.Now() }}
	svc.store = graph.NewCutStore(svc.storeClock.Now)
	svc.receipt = &receiptClock{sample: svc.receiptSample}
	table, err := sources.NewTable(svc.receipt.now)
	if err != nil {
		return nil, err
	}
	svc.table = table
	return svc, nil
}

func (s *Service) receiptSample() v1.MonotonicPoint {
	sample, err := s.clock.Sample()
	if err != nil {
		return s.eval
	}
	return v1.MonotonicPoint{ClockEpochID: s.eval.ClockEpochID, Nanoseconds: v1.Uint64(strconv.FormatUint(sample, 10))}
}

// Ledger is the identity ledger this runtime allocates and admits through.
func (s *Service) Ledger() *identity.Ledger { return s.ledger }

// Element resolves one element against the resolution frozen with the capture.
// A view that has no frozen resolution reads the live source table.
func (s *Service) Element(el driver.Element, v View) sources.ElementState {
	key := elementText(el)
	for _, held := range v.Elements {
		if elementText(held.Element) == key {
			return held.State
		}
	}
	return s.table.Element(el, v.Evals)
}

func (s *Service) wall() v1.TimePoint {
	return v1.TimePoint{
		UnixNanoseconds: v1.Int64(strconv.FormatInt(s.clock.Now().UnixNano(), 10)),
		ClockID:         "clock.utc", UncertaintyNS: "0",
	}
}

func (s *Service) context() (v1.EvaluationContext, error) {
	mono, err := s.liveMono()
	if err != nil {
		return v1.EvaluationContext{}, err
	}
	return v1.EvaluationContext{EvaluatedAt: s.wall(), EvaluateMonotonic: mono}, nil
}

// liveMono is the owner's evaluation point plus the clock's elapsed sample
// since Open. A captured view keeps the point it stored. A pinned publication
// point belongs to replay and is not used here.
func (s *Service) liveMono() (v1.MonotonicPoint, error) {
	sample, err := s.clock.Sample()
	if err != nil {
		return v1.MonotonicPoint{}, fmt.Errorf("runtime: clock: %w", err)
	}
	if sample < s.opened {
		return v1.MonotonicPoint{}, errors.New("runtime: the evaluation clock moved backward")
	}
	return addMono(s.eval, sample-s.opened)
}

func addMono(base v1.MonotonicPoint, delta uint64) (v1.MonotonicPoint, error) {
	n, err := strconv.ParseUint(string(base.Nanoseconds), 10, 64)
	if err != nil {
		return v1.MonotonicPoint{}, fmt.Errorf("runtime: evaluate monotonic: %w", err)
	}
	sum := n + delta
	if sum < n {
		return v1.MonotonicPoint{}, errors.New("runtime: the evaluation clock overflowed")
	}
	return v1.MonotonicPoint{ClockEpochID: base.ClockEpochID, Nanoseconds: v1.Uint64(strconv.FormatUint(sum, 10))}, nil
}

func (s *Service) cursorAt(position uint64) driver.Cursor {
	return driver.Cursor{Incarnation: s.incarnation, Position: v1.Uint64(strconv.FormatUint(position, 10))}
}

// Capture reads every current committed snapshot in the filter under one
// consistent view and assembles them with the v1 cut.
func (s *Service) Capture(ctx context.Context, filter driver.Filter) (driver.SemanticCut, error) {
	view, err := s.CaptureView(ctx, filter)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	return semanticOf(view), nil
}

// CaptureView is Capture plus the retained snapshots, catalog, overlay,
// omissions and evaluation context of that capture.
func (s *Service) CaptureView(ctx context.Context, filter driver.Filter) (View, error) {
	if err := ctx.Err(); err != nil {
		return View{}, err
	}
	if err := filter.Validate(); err != nil {
		return View{}, err
	}
	s.mu.Lock()
	snaps, position, known := s.consistent()
	eval, err := s.context()
	if err != nil {
		s.mu.Unlock()
		return View{}, err
	}
	overlay := append([]OverlayLink(nil), s.overlay...)
	sourcesNow := s.ledger.Sources()
	nodes := append([]placedNode(nil), s.nodes...)
	routes := append([]routeRec(nil), s.routes...)
	basis := map[string]v1.Snapshot{}
	for k, v := range s.basis {
		basis[k] = v
	}
	stopped := map[string]bool{}
	for k, v := range s.stopped {
		stopped[k] = v
	}
	assetOf := map[string]v1.AssetID{}
	for k, v := range s.assetOf {
		assetOf[k] = v
	}
	declared := map[string]driver.Source{}
	for k, v := range s.declared {
		declared[k] = v
	}
	catalog := s.catalog
	s.mu.Unlock()

	scoped := filterSnaps(snaps, filter)
	omissions := omissionsFor(known, snaps, filter)
	completeness := graph.CutComplete
	if len(omissions) > 0 {
		completeness = graph.CutPartial
	}
	cut, err := graph.AssembleCut(scoped, catalog, completeness)
	if err != nil {
		return View{}, err
	}
	omissions = append([]graph.NotIncludedAsset(nil), omissions...)
	omissions = mergeFindings(cut, scoped, omissions)
	if len(omissions) > 0 && cut.Completeness() == graph.CutComplete {
		// AssembleCut keeps the completeness it was given when it excludes
		// nobody. A non-empty omission list is a partial cut (CUT-4).
		cut, err = graph.AssembleCut(scoped, catalog, graph.CutPartial)
		if err != nil {
			return View{}, err
		}
	}
	evals, err := memberEvals(eval, scoped, declared, basis, stopped, assetOf)
	if err != nil {
		return View{}, err
	}
	visible := visibleSnaps(scoped, cut)
	ref := graph.CutRef{
		CutID: cut.ID(), Completeness: cut.Completeness(),
		Members: cut.Members(), NotIncluded: sortOmissions(omissions),
	}
	view := &View{
		Ref: ref, Cut: cut, Members: cloneSnaps(visible), Catalog: catalog,
		Evaluation: eval, Cursor: s.cursorAt(position),
		Routes: routeViews(routes, visible, cut), Omissions: sortOmissions(omissions),
		Evals: evals, Overlay: overlay, Sources: sourcesNow, Filter: cloneFilter(filter),
		Nodes: nodes, Elements: s.elementStates(declared, evals),
	}
	return s.remember(view)
}

func (s *Service) consistent() (snaps []v1.Snapshot, position uint64, known map[v1.AssetID]graph.NotIncludedReason) {
	for asset, kernel := range s.kernels {
		if s.hidden[asset] {
			continue
		}
		if cur, _, ok := kernel.Current(); ok {
			snaps = append(snaps, cur)
		}
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[i].AssetID < snaps[j].AssetID })
	known = map[v1.AssetID]graph.NotIncludedReason{}
	for id, reason := range s.known {
		known[id] = reason
	}
	return snaps, s.position, known
}

func (s *Service) remember(view *View) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	view.evalFiltered = len(view.Filter.Assets) != 0
	now := s.clock.Now()
	s.pruneExpiredLocked(now)
	id := view.Cut.ID()
	// A cut the store has already dropped is not a view a pin can serve.
	// Leaving it in place made a filtered recapture skip Retain and then
	// answer lookup of the reference it just returned with revision_conflict.
	if !s.retained(id) {
		s.dropCutLocked(id)
	}
	previous := s.newest
	storedAt, err := s.retainCutLocked(id, view)
	if err != nil {
		return View{}, err
	}
	// Retain drops a demoted cut once its sample is at the store deadline
	// and writes the cut again. That is a new slot. Keeping the old seq
	// let the session that captured the expired cut keep serving it.
	recreated := s.unfilteredExpired(id, storedAt)
	// Retain stamps the previous cut on the store's own clock sample. Using
	// the earlier sample made this index expire first, so a pin in the gap
	// was revision_conflict while the store still held the cut.
	indexed := s.clock.Now()
	if previous != "" && previous != id {
		if _, ok := s.demoted[previous]; !ok {
			s.demoted[previous] = indexed
			s.demotedOrder = append(s.demotedOrder, demotion{id: previous, at: indexed})
		}
		// storedAt is the sample the store used to demote the previous cut.
		// It can be earlier than indexed. A filtered recapture compares
		// against this earlier expiry, so it does not write that body back
		// in the gap before indexed.
		if _, ok := s.storeDemoted[previous]; !ok && !storedAt.IsZero() {
			s.storeDemoted[previous] = storedAt
		}
	}
	delete(s.demoted, id)
	delete(s.storeDemoted, id)
	s.newest = id
	key := viewKey(view.Ref)
	prior := s.views[key]
	if recreated && prior != nil {
		prior.seq = s.takeSeq()
	}
	// A filtered capture can share the unfiltered reference. The graph pin
	// keeps that unfiltered evaluation. A formula pin resolves the shared
	// reference, so the stored view serves this capture's evaluation. An
	// empty reference still reads this capture, whose filter is the scope.
	if prior != nil && len(prior.Filter.Assets) == 0 && len(view.Filter.Assets) != 0 {
		if s.unfilteredByID[id] == prior {
			s.unfilteredByID[id] = detachPin(prior)
		}
		s.keepEvaluationLocked(prior, view)
		// The detached pin keeps the unfiltered cursor. Lookup of this stored
		// view is the full reference, so its cursor is this capture's: a
		// publication outside the filter advances it without changing the
		// reference, and a resume from the old cursor would replay those
		// changes.
		prior.Cursor = view.Cursor
		copyHolds(view, prior)
		view.seq = prior.seq
		s.lastByID[id] = view
		return serveView(view), nil
	}
	// The same full reference keeps one stored view. This capture's evaluation
	// is what a token-less read and a formula pin resolve. An evaluation a
	// lens page token still names stays beside it. A filtered view at that
	// reference yields to an unfiltered one, so the pin still finds an empty
	// filter. A pin that names a different omission vector follows this
	// capture: leaving it served those omissions beside the restored body.
	if prior != nil && (len(prior.Filter.Assets) == 0 || len(view.Filter.Assets) != 0) {
		if len(view.Filter.Assets) == 0 {
			if pin := s.unfilteredByID[id]; pin != nil && pin != prior && viewKey(pin.Ref) == key {
				s.keepEvaluationLocked(pin, view)
			}
		}
		s.keepEvaluationLocked(prior, view)
		// Lookup of this stored view is how the full reference and the empty
		// reference are answered. The evaluation above is this capture's.
		// The cursor has to be as well: a publication outside the filter
		// advances it without changing the reference.
		prior.Cursor = view.Cursor
		copyHolds(view, prior)
		view.seq = prior.seq
		s.lastByID[id] = prior
		if len(view.Filter.Assets) == 0 {
			if pin := s.unfilteredByID[id]; pin == nil || (pin != prior && viewKey(pin.Ref) != key) {
				s.unfilteredByID[id] = prior
			}
		}
		return serveView(view), nil
	}
	if prior != nil {
		// The stored view was a filtered capture of this reference and this
		// capture is unfiltered. The stored view serves this capture and keeps
		// a filtered page token's evaluation, so the full reference still
		// continues that token. The graph pin is a separate copy of this
		// capture. That token's evaluation is not on the pin, so a digest
		// read cannot answer it from this capture or from one taken later.
		s.keepEvaluationLocked(prior, view)
		heldEvaluations := append([]v1.EvaluationContext(nil), prior.evaluations...)
		heldUntil := append([]time.Time(nil), prior.until...)
		heldFlags := append([]bool(nil), prior.holdFiltered...)
		heldEval := prior.evalHeld
		keptSeq := prior.seq
		*prior = *view
		prior.evaluations = heldEvaluations
		prior.until = heldUntil
		prior.holdFiltered = heldFlags
		prior.evalHeld = heldEval
		prior.seq = keptSeq
		// The pin is this unfiltered capture with none of the filtered
		// token's evaluations. Empty-reference lookup stays on the stored
		// reference, which still holds that token.
		pin := *view
		pin.evaluations = nil
		pin.until = nil
		pin.holdFiltered = nil
		pin.evalHeld = time.Time{}
		pin.evalFiltered = false
		pin.seq = keptSeq
		s.unfilteredByID[id] = &pin
		s.lastByID[id] = prior
		return serveView(&pin), nil
	}
	view.seq = s.takeSeq()
	s.views[key] = view
	s.keysByID[id] = append(s.keysByID[id], key)
	s.lastByID[id] = view
	if len(view.Filter.Assets) == 0 {
		s.unfilteredByID[id] = view
	}
	// Copy under the lock. The stored view's evaluation list is appended on
	// a later capture of this reference; a copy after the unlock races that
	// append.
	return serveView(view), nil
}

// retainCutLocked makes id newest in the shared store. A filtered capture
// whose digest already has an unfiltered view refreshes that stored body
// instead of replacing it and instead of skipping the refresh. Skipping the
// refresh left the previous digest newest in the store while the runtime
// index had already moved on, so the two dropped different cuts at the
// original expiry. A digest the store no longer holds is retained from the
// capture in hand, filtered or not.
func (s *Service) retainCutLocked(id v1.Digest, view *View) (time.Time, error) {
	body := view
	if len(view.Filter.Assets) != 0 {
		if kept := s.unfilteredByID[id]; kept != nil {
			body = kept
		}
	}
	if s.storeClock != nil {
		s.storeClock.arm()
	}
	if s.beforeRetain != nil {
		s.beforeRetain()
	}
	if s.storeClock != nil {
		s.storeClock.accept()
	}
	if err := s.store.Retain(body.Cut, body.Members, body.Catalog); err != nil {
		if s.storeClock != nil {
			s.storeClock.disarm()
		}
		return time.Time{}, err
	}
	if s.afterRetain != nil {
		s.afterRetain()
	}
	// The probe that decided the unfiltered view was still retained and
	// Retain read the clock separately. When Retain's own sample is already
	// at the store's expiry it drops that view and then writes the body it
	// was given, which is the expired unfiltered view. That store expiry can
	// be earlier than this runtime's demotion deadline. Keep the capture in
	// hand instead, and do not leave the expired view as the digest-only pin.
	// The sample is the one Retain took while it held the store lock. A
	// store read before that lock, or one after Retain returns, samples the
	// clock at a different instant and is not this decision.
	var at time.Time
	if s.storeClock != nil {
		at = s.storeClock.sampleHeld()
	}
	if body == view || at.IsZero() || !s.unfilteredExpired(id, at) {
		return at, nil
	}
	s.forgetUnfilteredLocked(id, view.Ref)
	if err := s.store.Retain(view.Cut, view.Members, view.Catalog); err != nil {
		return time.Time{}, err
	}
	return at, nil
}

// unfilteredExpired reports that id's demotion had reached the cut retention
// at the store sample Retain used. The store's own demotion sample is the
// one that decides: the runtime index is recorded on a later sample, and a
// retain between the two deadlines would otherwise put the expired body back.
func (s *Service) unfilteredExpired(id v1.Digest, at time.Time) bool {
	demoted, ok := s.storeDemoted[id]
	if !ok {
		demoted, ok = s.demoted[id]
	}
	if !ok || at.IsZero() {
		return false
	}
	return !at.Before(demoted.Add(graph.CutRetention))
}

// forgetUnfilteredLocked drops every unfiltered view of id. The capture whose
// reference is keep stays, so a lookup of that reference still resolves. An
// earlier unfiltered reference of the same digest is expired with the latest
// one: leaving it made that full reference answer again after this capture
// put the digest back.
func (s *Service) forgetUnfilteredLocked(id v1.Digest, keep graph.CutRef) {
	delete(s.unfilteredByID, id)
	keepKey := viewKey(keep)
	kept := make([]string, 0, len(s.keysByID[id]))
	for _, key := range s.keysByID[id] {
		view := s.views[key]
		if key != keepKey && (view == nil || len(view.Filter.Assets) == 0) {
			delete(s.views, key)
			continue
		}
		kept = append(kept, key)
	}
	if len(kept) == 0 {
		delete(s.keysByID, id)
		return
	}
	s.keysByID[id] = kept
}

// storeClock records the sample Retain takes. The retention probe and Retain
// both read the clock, and those two samples are not one instant. arm opens
// the gap before Retain holds the store lock. accept marks the goroutine
// that is about to call Retain. Only that goroutine's sample is kept. A
// store read in the gap, including one that runs first, does not supply it,
// and a sample after Retain returns does not replace it.
type storeClock struct {
	mu        sync.Mutex
	now       func() time.Time
	accepting bool
	owner     int64
	got       bool
	held      time.Time
}

func (c *storeClock) Now() time.Time {
	sample := c.now()
	c.mu.Lock()
	accepting := c.accepting && !c.got
	owner := c.owner
	c.mu.Unlock()
	if !accepting || currentGID() != owner {
		return sample
	}
	c.mu.Lock()
	if c.accepting && !c.got && c.owner == owner {
		c.held = sample
		c.got = true
	}
	c.mu.Unlock()
	return sample
}

func (c *storeClock) arm() {
	c.mu.Lock()
	c.accepting = false
	c.owner = 0
	c.got = false
	c.held = time.Time{}
	c.mu.Unlock()
}

// accept marks the calling goroutine as the one whose next clock sample is
// Retain's. A sample taken before this, or by another goroutine, is not it.
func (c *storeClock) accept() {
	owner := currentGID()
	c.mu.Lock()
	c.accepting = true
	c.owner = owner
	c.got = false
	c.held = time.Time{}
	c.mu.Unlock()
}

func (c *storeClock) disarm() {
	c.mu.Lock()
	c.accepting = false
	c.mu.Unlock()
}

func (c *storeClock) sampleHeld() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.accepting = false
	if !c.got {
		return time.Time{}
	}
	return c.held
}

// currentGID is the calling goroutine. The store clock uses it so a
// concurrent read cannot supply the sample Retain takes.
func currentGID() int64 {
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	// The first line is "goroutine <id> [running]:".
	line := buf[:n]
	const prefix = "goroutine "
	if len(line) < len(prefix) || string(line[:len(prefix)]) != prefix {
		return 0
	}
	line = line[len(prefix):]
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	id, _ := strconv.ParseInt(string(line[:i]), 10, 64)
	return id
}

// keepEvaluationLocked serves view's evaluation from the stored reference.
// The evaluation it replaces stays only when a lens page token still names
// it. A capture that issued no page token does not grow that list.
func (s *Service) keepEvaluationLocked(prior, view *View) {
	previous := prior.Evaluation
	prevFiltered := prior.evalFiltered
	held := prior.evalHeld
	prior.Evaluation = view.Evaluation
	prior.evalFiltered = len(view.Filter.Assets) != 0
	prior.evalHeld = time.Time{}
	prior.Evals = view.Evals
	prior.Elements = view.Elements
	now := s.clock.Now()
	if !held.IsZero() && now.Before(held) {
		if previous == prior.Evaluation {
			prior.evalHeld = held
			prior.evalFiltered = prevFiltered
		} else {
			s.rememberHoldLocked(prior, previous, held, prevFiltered)
		}
	}
	s.pruneHoldsLocked(prior, now)
}

// noteLensToken records that a lens page token bound to eval of ref was
// issued. The evaluation stays through the cut retention measured from this
// issuance, including when its own wall time is already older than that.
// A filtered capture can share the unfiltered reference. Its evaluation is
// recorded on the stored view only. The unfiltered pin keeps an evaluation
// it already serves, so a digest continuation does not accept the filtered
// token.
func (s *Service) noteLensToken(ref graph.CutRef, eval v1.EvaluationContext, issuedFiltered bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	until := now.Add(graph.CutRetention)
	stored := s.views[viewKey(ref)]
	filtered := issuedFiltered
	if servesEvaluation(stored, eval) {
		filtered = holdIsFiltered(stored, eval)
	}
	if filtered {
		s.rememberFilteredTokenLocked(ref.CutID, eval)
	}
	s.markHeldLocked(stored, eval, until, now, filtered)
	if filtered {
		return
	}
	pin := s.unfilteredByID[ref.CutID]
	if pin != nil && pin != stored && viewKey(pin.Ref) == viewKey(ref) && servesEvaluation(pin, eval) {
		s.markHeldLocked(pin, eval, until, now, false)
	}
}

func (s *Service) rememberFilteredTokenLocked(id v1.Digest, eval v1.EvaluationContext) {
	if evalSeen(s.filteredIssued[id], eval) {
		return
	}
	if s.filteredIssued == nil {
		s.filteredIssued = map[v1.Digest][]v1.EvaluationContext{}
	}
	s.filteredIssued[id] = append(s.filteredIssued[id], eval)
}

func (s *Service) notePinIssued(id v1.Digest, eval v1.EvaluationContext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if evalSeen(s.pinIssued[id], eval) {
		return
	}
	if s.pinIssued == nil {
		s.pinIssued = map[v1.Digest][]v1.EvaluationContext{}
	}
	s.pinIssued[id] = append(s.pinIssued[id], eval)
}

func evalSeen(list []v1.EvaluationContext, eval v1.EvaluationContext) bool {
	for _, have := range list {
		if have == eval {
			return true
		}
	}
	return false
}

// preparePinTokenRead drops evaluations a filtered capture issued and this
// pin has not. The copy is what the pin read tries, so a token of the
// filtered capture is not answered from an unfiltered evaluation that
// compares equal to it.
func (s *Service) preparePinTokenRead(view View) View {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preparePinTokenReadLocked(view)
}

func (s *Service) preparePinTokenReadLocked(view View) View {
	if s.tokenBlockedLocked(view.Ref.CutID, view.Evaluation) {
		view.suppressTokenEval = true
	}
	var evals []v1.EvaluationContext
	var until []time.Time
	var flags []bool
	for i, eval := range view.evaluations {
		if s.tokenBlockedLocked(view.Ref.CutID, eval) {
			continue
		}
		evals = append(evals, eval)
		if i < len(view.until) {
			until = append(until, view.until[i])
		}
		if i < len(view.holdFiltered) {
			flags = append(flags, view.holdFiltered[i])
		}
	}
	view.evaluations = evals
	view.until = until
	view.holdFiltered = flags
	return view
}

func (s *Service) tokenBlockedLocked(id v1.Digest, eval v1.EvaluationContext) bool {
	if evalSeen(s.pinIssued[id], eval) {
		return false
	}
	return evalSeen(s.filteredIssued[id], eval)
}

// servesEvaluation reports that view answers a read with eval, either as the
// evaluation a token-less read uses or as one a page token still names.
func servesEvaluation(view *View, eval v1.EvaluationContext) bool {
	if view == nil {
		return false
	}
	if view.Evaluation == eval {
		return true
	}
	for _, have := range view.evaluations {
		if have == eval {
			return true
		}
	}
	return false
}

func (s *Service) markHeldLocked(view *View, eval v1.EvaluationContext, until time.Time, now time.Time, issuedFiltered bool) {
	if view == nil {
		return
	}
	s.pruneHoldsLocked(view, now)
	// An evaluation this view does not serve keeps the issuer's provenance.
	// Calling it unfiltered let a later pin continue a filtered session's
	// token through another capture of the same digest.
	filtered := issuedFiltered
	if servesEvaluation(view, eval) {
		filtered = holdIsFiltered(view, eval)
	}
	s.rememberHoldLocked(view, eval, until, filtered)
}

func (s *Service) rememberHoldLocked(view *View, eval v1.EvaluationContext, until time.Time, filtered bool) {
	if view == nil || until.IsZero() {
		return
	}
	if view.Evaluation == eval && view.evalFiltered == filtered {
		if view.evalHeld.Before(until) {
			view.evalHeld = until
		}
		return
	}
	for i, have := range view.evaluations {
		if have != eval {
			continue
		}
		flagged := i < len(view.holdFiltered) && view.holdFiltered[i]
		if flagged != filtered {
			continue
		}
		if i < len(view.until) && view.until[i].Before(until) {
			view.until[i] = until
		}
		return
	}
	view.evaluations = append(view.evaluations, eval)
	view.until = append(view.until, until)
	view.holdFiltered = append(view.holdFiltered, filtered)
}

// holdIsFiltered reports whether eval on view came from a filtered capture.
// A token the view does not already serve is not one of those.
func holdIsFiltered(view *View, eval v1.EvaluationContext) bool {
	if view == nil {
		return false
	}
	if view.Evaluation == eval {
		return view.evalFiltered
	}
	for i, have := range view.evaluations {
		if have == eval {
			return i < len(view.holdFiltered) && view.holdFiltered[i]
		}
	}
	return false
}

// pruneHoldsLocked drops page-token evaluations whose retention has passed.
func (s *Service) pruneHoldsLocked(view *View, now time.Time) {
	if view == nil {
		return
	}
	if !view.evalHeld.IsZero() && !now.Before(view.evalHeld) {
		view.evalHeld = time.Time{}
	}
	n := 0
	for i, eval := range view.evaluations {
		if i >= len(view.until) || !now.Before(view.until[i]) {
			continue
		}
		view.evaluations[n] = eval
		view.until[n] = view.until[i]
		filtered := i < len(view.holdFiltered) && view.holdFiltered[i]
		if n < len(view.holdFiltered) {
			view.holdFiltered[n] = filtered
		} else {
			view.holdFiltered = append(view.holdFiltered, filtered)
		}
		n++
	}
	for i := n; i < len(view.evaluations); i++ {
		view.evaluations[i] = v1.EvaluationContext{}
	}
	for i := n; i < len(view.until); i++ {
		view.until[i] = time.Time{}
	}
	if n == 0 {
		view.evaluations = nil
		view.until = nil
		view.holdFiltered = nil
		return
	}
	view.evaluations = view.evaluations[:n]
	view.until = view.until[:n]
	if len(view.holdFiltered) > n {
		view.holdFiltered = view.holdFiltered[:n]
	}
}

// detachPin copies the unfiltered view the graph pin serves, so a later
// write of the shared reference does not move the pin's evaluation.
func detachPin(prior *View) *View {
	pin := *prior
	pin.evaluations = nil
	pin.until = nil
	pin.holdFiltered = nil
	copyHolds(&pin, prior)
	return &pin
}

func copyHolds(dst, src *View) {
	if len(src.evaluations) == 0 {
		dst.evaluations = nil
		dst.until = nil
		dst.holdFiltered = nil
		return
	}
	dst.evaluations = append([]v1.EvaluationContext(nil), src.evaluations...)
	dst.until = append([]time.Time(nil), src.until...)
	dst.holdFiltered = append([]bool(nil), src.holdFiltered...)
}

// pruneExpiredLocked drops cuts whose demotion time is at least the cut
// retention ago. The queue is in demotion order, so this stops at the first
// cut that is still inside the retention.
func (s *Service) pruneExpiredLocked(now time.Time) {
	for len(s.demotedOrder) > 0 {
		front := s.demotedOrder[0]
		at, ok := s.demoted[front.id]
		if !ok || front.id == s.newest || !at.Equal(front.at) {
			s.demotedOrder = s.demotedOrder[1:]
			continue
		}
		if now.Before(at.Add(graph.CutRetention)) {
			return
		}
		s.demotedOrder = s.demotedOrder[1:]
		s.dropCutLocked(front.id)
	}
}

// dropCutLocked removes the stored views of one cut. The demotion time stays,
// so a later conflict can still name the expiry.
func (s *Service) dropCutLocked(id v1.Digest) {
	for _, key := range s.keysByID[id] {
		delete(s.views, key)
	}
	delete(s.keysByID, id)
	delete(s.unfilteredByID, id)
	delete(s.lastByID, id)
	delete(s.filteredIssued, id)
	delete(s.pinIssued, id)
}

func serveView(view *View) View {
	out := *view
	copyHolds(&out, view)
	return out
}

// lensContexts is the evaluation of view followed by contexts a lens page
// token of this capture still names.
func lensContexts(view View) []v1.EvaluationContext {
	out := make([]v1.EvaluationContext, 0, 1+len(view.evaluations))
	if !view.suppressTokenEval {
		out = append(out, view.Evaluation)
	}
	for _, eval := range view.evaluations {
		if eval != view.Evaluation {
			out = append(out, eval)
		}
	}
	return out
}

func filterSnaps(snaps []v1.Snapshot, filter driver.Filter) []v1.Snapshot {
	if len(filter.Assets) == 0 {
		return append([]v1.Snapshot(nil), snaps...)
	}
	out := make([]v1.Snapshot, 0, len(snaps))
	for _, snap := range snaps {
		if containsAsset(filter.Assets, snap.AssetID) {
			out = append(out, snap)
		}
	}
	return out
}

func omissionsFor(known map[v1.AssetID]graph.NotIncludedReason, snaps []v1.Snapshot, filter driver.Filter) []graph.NotIncludedAsset {
	have := map[v1.AssetID]bool{}
	for _, snap := range snaps {
		have[snap.AssetID] = true
	}
	var out []graph.NotIncludedAsset
	for asset := range known {
		if have[asset] || !inFilter(filter, asset) {
			continue
		}
		out = append(out, graph.NotIncludedAsset{AssetID: asset, Reason: graph.NotIncludedSourceUnavailable})
	}
	return sortOmissions(out)
}

func mergeFindings(cut *graph.Cut, snaps []v1.Snapshot, omissions []graph.NotIncludedAsset) []graph.NotIncludedAsset {
	seen := map[v1.AssetID]bool{}
	for _, row := range omissions {
		seen[row.AssetID] = true
	}
	have := map[v1.AssetID]bool{}
	for _, snap := range snaps {
		have[snap.AssetID] = true
	}
	for _, asset := range cut.Excluded() {
		if seen[asset] {
			continue
		}
		omissions = append(omissions, graph.NotIncludedAsset{AssetID: asset, Reason: graph.NotIncludedExcluded})
		seen[asset] = true
	}
	for _, finding := range cut.Findings() {
		if finding.Kind != graph.CutUngraphed {
			continue
		}
		for _, asset := range finding.Assets {
			if have[asset] || seen[asset] {
				continue
			}
			omissions = append(omissions, graph.NotIncludedAsset{AssetID: asset, Reason: graph.NotIncludedUngraphed})
			seen[asset] = true
		}
	}
	return sortOmissions(omissions)
}

func sortOmissions(in []graph.NotIncludedAsset) []graph.NotIncludedAsset {
	out := append([]graph.NotIncludedAsset(nil), in...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].AssetID != out[j].AssetID {
			return out[i].AssetID < out[j].AssetID
		}
		return out[i].Reason < out[j].Reason
	})
	return out
}

func visibleSnaps(snaps []v1.Snapshot, cut *graph.Cut) []v1.Snapshot {
	excluded := map[v1.AssetID]bool{}
	for _, id := range cut.Excluded() {
		excluded[id] = true
	}
	out := make([]v1.Snapshot, 0, len(snaps))
	for _, snap := range snaps {
		if !excluded[snap.AssetID] {
			out = append(out, snap)
		}
	}
	return out
}

func memberEvals(eval v1.EvaluationContext, snaps []v1.Snapshot, declared map[string]driver.Source, basis map[string]v1.Snapshot, stopped map[string]bool, assetOf map[string]v1.AssetID) (map[sources.SourceKey]sources.MemberEvaluation, error) {
	byAsset := map[v1.AssetID]v1.Snapshot{}
	for _, snap := range snaps {
		byAsset[snap.AssetID] = snap
	}
	out := map[sources.SourceKey]sources.MemberEvaluation{}
	for key, src := range declared {
		ref := driver.SourceRef{For: src.For, Producer: src.Producer, PathKey: src.PathKey}
		var member v1.Snapshot
		var ok bool
		if stopped[key] {
			member, ok = basis[key]
		} else if asset, have := assetOf[key]; have {
			member, ok = byAsset[asset]
		}
		if !ok {
			continue
		}
		view, err := v1.EvaluateSnapshot(member, eval)
		if err != nil {
			return nil, err
		}
		out[sources.KeyOf(ref)] = sources.MemberEvaluation{Member: member, View: view}
	}
	return out, nil
}

func routeViews(routes []routeRec, snaps []v1.Snapshot, cut *graph.Cut) []driver.SettingRoute {
	excluded := map[v1.AssetID]bool{}
	for _, id := range cut.Excluded() {
		excluded[id] = true
	}
	byAsset := map[v1.AssetID]v1.Snapshot{}
	for _, snap := range snaps {
		byAsset[snap.AssetID] = snap
	}
	var out []driver.SettingRoute
	for _, route := range routes {
		if !route.Live || excluded[route.Asset] {
			continue
		}
		snap, ok := byAsset[route.Asset]
		if !ok || !bindingCurrent(snap, route) {
			continue
		}
		out = append(out, route.Route)
	}
	return out
}

func bindingCurrent(snap v1.Snapshot, route routeRec) bool {
	for _, binding := range snap.Bindings {
		if binding.SourceID == route.Source && binding.SourceEpochID == route.Epoch && binding.DriverGeneration == route.Generation && binding.State == v1.BindingCurrent {
			return true
		}
	}
	return false
}

func semanticOf(view View) driver.SemanticCut {
	routes := append([]driver.SettingRoute(nil), view.Routes...)
	if routes == nil {
		routes = []driver.SettingRoute{}
	}
	return driver.SemanticCut{Ref: view.Ref, Snapshots: cloneSnaps(view.Members), SettingRoutes: routes}
}

// Lookup is the pinned retained-cut read. An unpinned ref (empty cut id)
// returns the newest capture. A ref that carries nothing but the cut id is
// the graph caller's pin and resolves to the retained unfiltered view of
// that cut, the capture whose filter is empty. A ref that also carries
// completeness, members or omissions resolves by that full reference, which
// is how a scoped consumer looks a capture up. A pin that is not retained,
// including a cut id whose unfiltered view was never stored, answers
// revision_conflict naming that revision. The expiry time is included only
// when this package recorded the cut expiring by time. Lookup does not
// capture and does not build a view.
func (s *Service) Lookup(ctx context.Context, ref graph.CutRef) (View, error) {
	if err := ctx.Err(); err != nil {
		return View{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpiredLocked(s.clock.Now())
	if ref.CutID == "" {
		if s.newest == "" {
			return View{}, &v1.Error{ID: v1.RevisionConflict, Detail: "pinned revision "}
		}
		view := s.lastByID[s.newest]
		if view == nil {
			return View{}, &v1.Error{ID: v1.RevisionConflict, Detail: "pinned revision " + string(s.newest)}
		}
		s.pruneHoldsLocked(view, s.clock.Now())
		return serveView(view), nil
	}
	var view *View
	if idOnly(ref) {
		view = s.unfilteredByID[ref.CutID]
	} else {
		view = s.views[viewKey(ref)]
	}
	kept := s.retained(ref.CutID)
	if view != nil && kept && view.Ref.CutID == ref.CutID {
		s.pruneHoldsLocked(view, s.clock.Now())
		return serveView(view), nil
	}
	if !kept {
		s.dropCutLocked(ref.CutID)
	}
	return View{}, s.conflict(ref.CutID)
}

// idOnly reports that ref names a cut and carries no completeness, member
// vector or omission vector. A captured reference always carries completeness.
// The graph pin uses this shape. A scoped session does not: its read resolves
// a digest-only ref to the capture that session pinned.
func idOnly(ref graph.CutRef) bool {
	return ref.CutID != "" && ref.Completeness == "" && len(ref.Members) == 0 && len(ref.NotIncluded) == 0
}

// RetrieveLens reads one lens page of a retained capture. The page is checked
// against that capture's own cut, catalog and evaluation, not against whatever
// the v1 store last retained under the same digest. A page token is matched
// to the evaluation that issued it when a later capture of the same reference
// recorded another context. A token issued before a later unfiltered capture
// changed the omission vector is tried against that earlier capture as well:
// the token binds the omissions of the capture that issued it.
func (s *Service) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	view, err := s.Lookup(ctx, ref)
	if err != nil {
		return graph.LensResult{}, err
	}
	if idOnly(ref) {
		view = s.preparePinTokenRead(view)
		view.recordPinIssue = true
	}
	views := []View{view}
	if request.PageToken != "" && idOnly(ref) {
		extras := s.otherCaptures(view.Ref.CutID, view.Ref)
		for i := range extras {
			extras[i].recordPinIssue = true
		}
		views = append(views, extras...)
	}
	var last error
	for _, candidate := range views {
		result, err := s.retrieveLensView(candidate, request)
		if err == nil {
			return result, nil
		}
		last = err
		if request.PageToken == "" || v1.ErrorIdentifier(err) != v1.RevisionConflict {
			return graph.LensResult{}, err
		}
	}
	return graph.LensResult{}, last
}

func (s *Service) retrieveLensView(view View, request graph.LensRequest) (graph.LensResult, error) {
	op := graph.NewCutStore(func() time.Time { return evaluationWall(view.Evaluation) })
	if err := op.Retain(view.Cut, view.Members, view.Catalog); err != nil {
		return graph.LensResult{}, err
	}
	id := view.Ref.CutID
	request.CutID = &id
	request.Members = view.Members
	request.NotIncluded = append([]graph.NotIncludedAsset(nil), view.Omissions...)
	evals := []v1.EvaluationContext{view.Evaluation}
	if request.PageToken != "" {
		evals = lensContexts(view)
	}
	if len(evals) == 0 {
		return graph.LensResult{}, &v1.Error{ID: v1.RevisionConflict, Detail: "pinned revision " + string(view.Ref.CutID)}
	}
	var last error
	for _, eval := range evals {
		result, err := graph.RetrieveLens(op, view.Catalog, request, eval)
		if err == nil {
			if result.NextPage != nil {
				s.noteLensToken(view.Ref, eval, issuedAsFiltered(view, eval))
				if view.recordPinIssue {
					s.notePinIssued(view.Ref.CutID, eval)
				}
			}
			return result, nil
		}
		last = err
		if request.PageToken == "" || v1.ErrorIdentifier(err) != v1.RevisionConflict {
			return graph.LensResult{}, err
		}
	}
	return graph.LensResult{}, last
}

// otherCaptures returns retained unfiltered views of id other than the
// capture current names. A page token of a graph pin binds an unfiltered
// capture. A filtered capture of the same digest is not returned: accepting
// its token would serve that capture's completeness and omissions.
func (s *Service) otherCaptures(id v1.Digest, current graph.CutRef) []View {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := map[string]bool{viewKey(current): true}
	var out []View
	add := func(view *View) {
		if view == nil || view.Ref.CutID != id || len(view.Filter.Assets) != 0 {
			return
		}
		key := viewKey(view.Ref)
		if seen[key] {
			return
		}
		seen[key] = true
		s.pruneHoldsLocked(view, s.clock.Now())
		served, ok := dropFilteredEvaluations(serveView(view))
		if !ok {
			return
		}
		out = append(out, s.preparePinTokenReadLocked(served))
	}
	for _, key := range s.keysByID[id] {
		add(s.views[key])
	}
	add(s.unfilteredByID[id])
	return out
}

// dropFilteredEvaluations removes evaluations that came from a filtered
// capture. The graph pin answers only from an unfiltered evaluation. A view
// whose current evaluation is filtered is kept only when an earlier
// unfiltered token of that reference is still held.
func dropFilteredEvaluations(view View) (View, bool) {
	if len(view.Filter.Assets) != 0 {
		return View{}, false
	}
	var evals []v1.EvaluationContext
	var until []time.Time
	for i, eval := range view.evaluations {
		if i < len(view.holdFiltered) && view.holdFiltered[i] {
			continue
		}
		evals = append(evals, eval)
		if i < len(view.until) {
			until = append(until, view.until[i])
		}
	}
	view.evaluations = evals
	view.until = until
	view.holdFiltered = nil
	if !view.evalFiltered {
		return view, true
	}
	if len(evals) == 0 {
		return View{}, false
	}
	view.Evaluation = evals[0]
	view.evalHeld = time.Time{}
	if len(until) > 0 {
		view.evalHeld = until[0]
		view.until = append([]time.Time(nil), until[1:]...)
	} else {
		view.until = nil
	}
	view.evaluations = append([]v1.EvaluationContext(nil), evals[1:]...)
	if len(view.evaluations) == 0 {
		view.evaluations = nil
		view.until = nil
	}
	view.evalFiltered = false
	return view, true
}

func (s *Service) takeSeq() uint64 {
	s.nextSeq++
	return s.nextSeq
}

// retained reports whether the store still holds id. The probe names a kind
// no resource has, so the listing has no continuation and registers no page
// token. A one-item listing of a multi-resource cut would register one, and
// that token would keep the oldest cut when a newer one should leave at the cap.
func (s *Service) retained(id v1.Digest) bool {
	kind := v1.DefinitionID("resource.retention_probe")
	page, err := s.store.ListResources(graph.ListRequest{CutID: &id, PageSize: 1, Kind: &kind})
	return err == nil && page.CutID == id
}

func (s *Service) conflict(id v1.Digest) error {
	detail := "pinned revision " + string(id)
	if demoted, ok := s.demoted[id]; ok {
		expiry := demoted.Add(graph.CutRetention)
		if !s.clock.Now().Before(expiry) {
			detail += " expired at " + expiry.UTC().Format(time.RFC3339Nano)
		}
	}
	return &v1.Error{ID: v1.RevisionConflict, Detail: detail}
}

// Resume returns every ordered commit after the cursor, or an explicit resync
// when that history is not available. It waits under the caller context when
// the cursor is current and no matching commit has landed.
func (s *Service) Resume(ctx context.Context, cursor driver.Cursor, filter driver.Filter) (driver.Changes, error) {
	if err := ctx.Err(); err != nil {
		return driver.Changes{}, err
	}
	if err := cursor.Validate(); err != nil {
		return driver.Changes{}, err
	}
	if err := filter.Validate(); err != nil {
		return driver.Changes{}, err
	}
	for {
		s.mu.Lock()
		changes, wait, err := s.collect(cursor, filter)
		if err != nil || !wait {
			s.mu.Unlock()
			if err != nil {
				return driver.Changes{}, err
			}
			return changes, nil
		}
		ch := make(chan struct{}, 1)
		s.waiters = append(s.waiters, ch)
		changes, wait, err = s.collect(cursor, filter)
		if err != nil || !wait {
			s.removeWaiter(ch)
			s.mu.Unlock()
			if err != nil {
				return driver.Changes{}, err
			}
			return changes, nil
		}
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			s.mu.Lock()
			s.removeWaiter(ch)
			s.mu.Unlock()
			return driver.Changes{}, ctx.Err()
		}
	}
}

func (s *Service) collect(cursor driver.Cursor, filter driver.Filter) (driver.Changes, bool, error) {
	if cursor.Incarnation != s.incarnation {
		return driver.Changes{Cursor: cursor, Resync: true}, false, nil
	}
	start, err := strconv.ParseUint(string(cursor.Position), 10, 64)
	if err != nil {
		return driver.Changes{Cursor: cursor, Resync: true}, false, nil
	}
	if start > s.position {
		return driver.Changes{Cursor: cursor, Resync: true}, false, nil
	}
	var matched []histRec
	end := start
	for _, rec := range s.history {
		if rec.Position <= start {
			continue
		}
		if rec.Position != end+1 {
			return driver.Changes{Cursor: cursor, Resync: true}, false, nil
		}
		end = rec.Position
		if historyMatches(rec, filter) {
			matched = append(matched, rec)
		}
	}
	if len(matched) == 0 {
		if end == s.position {
			return driver.Changes{}, true, nil
		}
		return driver.Changes{Cursor: cursor, Resync: true}, false, nil
	}
	last := matched[len(matched)-1].Position
	commits := make([]driver.SemanticCut, 0, len(matched))
	for _, rec := range matched {
		if rec.Position > last {
			break
		}
		cut, err := s.replayCut(rec, filter)
		if err != nil {
			return driver.Changes{}, false, err
		}
		commits = append(commits, cut)
	}
	return driver.Changes{Cursor: s.cursorAt(last), Commits: commits}, false, nil
}

func historyMatches(rec histRec, filter driver.Filter) bool {
	if len(filter.Assets) == 0 {
		return true
	}
	if rec.Changed != "" {
		return containsAsset(filter.Assets, rec.Changed)
	}
	for _, snap := range rec.Snapshots {
		if containsAsset(filter.Assets, snap.AssetID) {
			return true
		}
	}
	return false
}

func (s *Service) replayCut(rec histRec, filter driver.Filter) (driver.SemanticCut, error) {
	snaps := filterSnaps(rec.Snapshots, filter)
	completeness := graph.CutComplete
	cut, err := graph.AssembleCut(snaps, s.catalog, completeness)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	routes := make([]driver.SettingRoute, 0)
	for _, route := range rec.Routes {
		routes = append(routes, route)
	}
	return driver.SemanticCut{
		Ref:           graph.CutRef{CutID: cut.ID(), Completeness: cut.Completeness(), Members: cut.Members()},
		Snapshots:     cloneSnaps(snaps),
		SettingRoutes: routes,
	}, nil
}

func (s *Service) signal() {
	for _, ch := range s.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.waiters = nil
}

func (s *Service) removeWaiter(ch chan struct{}) {
	out := s.waiters[:0]
	for _, waiter := range s.waiters {
		if waiter != ch {
			out = append(out, waiter)
		}
	}
	s.waiters = out
}

func (s *Service) advance(changed v1.AssetID, snaps []v1.Snapshot, routes []driver.SettingRoute) {
	s.position++
	s.history = append(s.history, histRec{Position: s.position, Changed: changed, Snapshots: cloneSnaps(snaps), Routes: routes})
	s.signal()
}

func (s *Service) hasPosition(position uint64) bool {
	for _, rec := range s.history {
		if rec.Position == position {
			return true
		}
	}
	return false
}

// Input is the scoped SemanticInput of one session.
type Input struct {
	svc     *Service
	session *Session
	scope   driver.Filter
}

// Input returns the session's scoped read.
func (s *Session) Input() driver.SemanticInput {
	return &Input{svc: s.svc, session: s, scope: cloneFilter(s.scope)}
}

func (in *Input) narrow(filter driver.Filter) (driver.Filter, error) {
	if err := filter.Validate(); err != nil {
		return driver.Filter{}, err
	}
	if len(in.scope.Assets) == 0 {
		return filter, nil
	}
	if len(filter.Assets) == 0 {
		return cloneFilter(in.scope), nil
	}
	for _, asset := range filter.Assets {
		if !containsAsset(in.scope.Assets, asset) {
			return driver.Filter{}, &v1.Error{ID: v1.DanglingReference, Detail: "asset outside the session scope"}
		}
	}
	return filter, nil
}

// Capture is the session's scoped capture. The ref it returns is the cut a
// later formula publication of this session resolves against.
func (in *Input) Capture(ctx context.Context, filter driver.Filter) (driver.SemanticCut, error) {
	narrowed, err := in.narrow(filter)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	view, err := in.svc.CaptureView(ctx, narrowed)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	if in.session != nil {
		in.session.Pin(view.Ref)
		in.svc.noteSessionCut(in.session, view)
	}
	return semanticOf(view), nil
}

// noteSessionCut keeps the capture this session took. A later capture of the
// same reference, by this session or another caller, replaces the stored
// view's evaluation. A digest read of this session answers from the capture
// it took, not from that later evaluation.
func (s *Service) noteSessionCut(session *Session, view View) {
	if session == nil {
		return
	}
	// The capture in hand is this session's evaluation. Holds copied from the
	// stored reference belong to earlier captures. Keeping them let this
	// session continue a token issued before it captured, including after
	// that hold had expired.
	held := view
	held.evaluations = nil
	held.until = nil
	held.holdFiltered = nil
	held.evalHeld = time.Time{}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessionCut == nil {
		s.sessionCut = map[*Session]View{}
	}
	s.sessionCut[session] = held
}

func issuedAsFiltered(view View, eval v1.EvaluationContext) bool {
	if view.Evaluation == eval {
		return view.evalFiltered
	}
	for i, have := range view.evaluations {
		if have == eval {
			return i < len(view.holdFiltered) && view.holdFiltered[i]
		}
	}
	return view.evalFiltered || len(view.Filter.Assets) != 0
}

// ownCapture is the session's own capture when ref names only its cut id and
// that capture is still retained. A full reference, a session that has not
// captured, and a cut the server no longer retains are not this view.
func (in *Input) ownCapture(ctx context.Context, ref graph.CutRef) (View, bool, error) {
	if in.session == nil || !idOnly(ref) {
		return View{}, false, nil
	}
	expanded, err := boundSessionRef(in.session, ref)
	if err != nil {
		return View{}, false, nil
	}
	in.svc.mu.Lock()
	frozen, ok := in.svc.sessionCut[in.session]
	in.svc.mu.Unlock()
	if !ok || frozen.Ref.CutID != ref.CutID || viewKey(frozen.Ref) != viewKey(expanded) {
		return View{}, false, nil
	}
	held, err := in.svc.Lookup(ctx, frozen.Ref)
	if err != nil {
		return View{}, true, err
	}
	// The reference can be stored again after this capture expired. That
	// later capture is not the session's evaluation.
	if held.seq != frozen.seq {
		in.svc.mu.Lock()
		err = in.svc.conflict(ref.CutID)
		in.svc.mu.Unlock()
		return View{}, true, err
	}
	return frozen, true, nil
}

// Resume is the session's scoped resume.
func (in *Input) Resume(ctx context.Context, cursor driver.Cursor, filter driver.Filter) (driver.Changes, error) {
	narrowed, err := in.narrow(filter)
	if err != nil {
		return driver.Changes{}, err
	}
	return in.svc.Resume(ctx, cursor, narrowed)
}

// RetrieveLens continues a lens read against the captured view the ref names,
// including after the clock moves and after a later capture records a
// different omission list for the same graph digest.
func (in *Input) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	if frozen, ok, err := in.ownCapture(ctx, ref); ok {
		if err != nil {
			return graph.LensResult{}, err
		}
		return in.svc.retrieveLensView(frozen, request)
	}
	ref, err := in.boundRef(ref)
	if err != nil {
		return graph.LensResult{}, err
	}
	return in.svc.RetrieveLens(ctx, ref, request)
}

// SumMembers sums a lens of the captured view. A scope resource that is not
// in that view is dangling_reference.
func (in *Input) SumMembers(ctx context.Context, ref graph.CutRef, request graph.LensRequest, fact v1.DefinitionRef, scope v1.ResourceID) (graph.MemberSum, error) {
	if frozen, ok, err := in.ownCapture(ctx, ref); ok {
		if err != nil {
			return graph.MemberSum{}, err
		}
		if !resourceInView(frozen, scope) {
			return graph.MemberSum{}, &v1.Error{ID: v1.DanglingReference, Detail: "scope is outside the captured cut"}
		}
		result, err := in.svc.retrieveLensView(frozen, request)
		if err != nil {
			return graph.MemberSum{}, err
		}
		return graph.SumMembers(result, fact, scope)
	}
	ref, err := in.boundRef(ref)
	if err != nil {
		return graph.MemberSum{}, err
	}
	view, err := in.svc.Lookup(ctx, ref)
	if err != nil {
		return graph.MemberSum{}, err
	}
	if !resourceInView(view, scope) {
		return graph.MemberSum{}, &v1.Error{ID: v1.DanglingReference, Detail: "scope is outside the captured cut"}
	}
	result, err := in.svc.RetrieveLens(ctx, ref, request)
	if err != nil {
		return graph.MemberSum{}, err
	}
	return graph.SumMembers(result, fact, scope)
}

// boundRef keeps a digest-only read on the session's own capture. The graph
// pin's installation-wide unfiltered view is not that capture, including when
// both name one digest. A full reference is unchanged.
func (in *Input) boundRef(ref graph.CutRef) (graph.CutRef, error) {
	return boundSessionRef(in.session, ref)
}

// boundSessionRef resolves a digest-only reference to the capture the session
// pinned. A full reference is unchanged. A digest the session did not capture
// is dangling_reference.
func boundSessionRef(session *Session, ref graph.CutRef) (graph.CutRef, error) {
	if !idOnly(ref) {
		return ref, nil
	}
	if session == nil {
		return graph.CutRef{}, &v1.Error{ID: v1.DanglingReference, Detail: "cut is not captured in this session"}
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.pin == nil || session.pin.CutID != ref.CutID {
		return graph.CutRef{}, &v1.Error{ID: v1.DanglingReference, Detail: "cut is not captured in this session"}
	}
	return *session.pin, nil
}

func resourceInView(view View, id v1.ResourceID) bool {
	for _, snap := range view.Members {
		if !inFilter(view.Filter, snap.AssetID) {
			continue
		}
		for _, resource := range snap.Resources {
			if resource.ResourceID == id {
				return true
			}
		}
	}
	return false
}

// wall reads the capture wall time back. A clock id other than clock.utc, or
// an unparsable instant, contributes the zero time. The lens store only needs
// a frozen instant; the evaluation context itself is what the page token binds.
func evaluationWall(e v1.EvaluationContext) time.Time {
	if e.EvaluatedAt.ClockID != "clock.utc" {
		return time.Unix(0, 0).UTC()
	}
	n, err := strconv.ParseInt(string(e.EvaluatedAt.UnixNanoseconds), 10, 64)
	if err != nil {
		return time.Unix(0, 0).UTC()
	}
	return time.Unix(0, n).UTC()
}

func viewKey(ref graph.CutRef) string {
	ref.NotIncluded = sortOmissions(ref.NotIncluded)
	raw, _ := json.Marshal(ref)
	return string(raw)
}

func inFilter(filter driver.Filter, asset v1.AssetID) bool {
	if len(filter.Assets) == 0 {
		return true
	}
	return containsAsset(filter.Assets, asset)
}

func containsAsset(ids []v1.AssetID, id v1.AssetID) bool {
	for _, candidate := range ids {
		if candidate == id {
			return true
		}
	}
	return false
}

func cloneFilter(filter driver.Filter) driver.Filter {
	return driver.Filter{Assets: append([]v1.AssetID(nil), filter.Assets...)}
}

func cloneSnaps(snaps []v1.Snapshot) []v1.Snapshot {
	out, err := cloneValue(snaps)
	if err != nil || out == nil {
		return append([]v1.Snapshot(nil), snaps...)
	}
	return out
}

func cloneValue[T any](v T) (T, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		var zero T
		return zero, err
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

func evidenceRef(label string) v1.EvidenceRef {
	sum := sha256.Sum256([]byte(label))
	return v1.EvidenceRef{
		Owner: "owner.runtime", Kind: "evidence.runtime",
		Digest:   v1.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "runtime.evidence/v1", Access: v1.EvidenceAccessPublic, Redaction: v1.RedactionNone,
	}
}

func (s *Service) elementStates(declared map[string]driver.Source, evals map[sources.SourceKey]sources.MemberEvaluation) []elementHold {
	seen := map[string]bool{}
	var out []elementHold
	for _, src := range declared {
		key := elementText(src.For)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, elementHold{Element: src.For, State: s.table.Element(src.For, evals)})
	}
	return out
}

func elementText(el driver.Element) string {
	raw, err := v1.CanonicalJSON(el)
	if err != nil {
		raw, _ = json.Marshal(el)
	}
	return string(raw)
}

func sourceKeyOf(src driver.Source) string {
	ref := driver.SourceRef{For: src.For, Producer: src.Producer, PathKey: src.PathKey}
	return string(sources.KeyOf(ref))
}
