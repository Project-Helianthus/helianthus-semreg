package tree

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// ListResult is a frozen listing page with the cut's omission vector beside it.
type ListResult struct {
	Page        graph.ResourcePage
	NotIncluded []graph.NotIncludedAsset
}

// TraversalResult is a frozen traversal page with the cut's omission vector
// beside it.
type TraversalResult struct {
	Page        graph.TraversalPage
	NotIncluded []graph.NotIncludedAsset
}

// CatalogResult is the element catalog read with pack-owned field declarations.
type CatalogResult struct {
	Digest        semreg.Digest                `json:"digest"`
	Status        graph.Status                 `json:"status"`
	Planes        []graph.Plane                `json:"planes"`
	Lenses        []graph.Lens                 `json:"lenses"`
	Entries       []graph.Element              `json:"entries"`
	FieldMetadata []graph.CatalogFieldMetadata `json:"field_metadata"`
}

// Validate checks the catalog digest before canonical serialization.
func (r CatalogResult) Validate() error { return r.Digest.Validate() }

func omissions(view CutView) []graph.NotIncludedAsset {
	return append([]graph.NotIncludedAsset(nil), view.Ref.NotIncluded...)
}

// listFromCapture reads one capture's cut and members. The shared store can
// already hold a later body of the same digest, and reading it would return
// that body's completeness beside this capture's omissions. A continuation
// token is recorded on the view's store so capacity eviction still sees it.
// That recording's page is not the one returned.
func listFromCapture(view CutView, digest semreg.Digest, request graph.ListRequest) (graph.ResourcePage, error) {
	request.CutID = &digest
	if view.Cut == nil || view.Catalog == nil {
		return view.Store.ListResources(request)
	}
	page, err := graph.ListResources(view.Cut, view.Members, view.Catalog, request)
	if err != nil {
		return graph.ResourcePage{}, err
	}
	if page.NextPage != "" && view.Store != nil {
		// Capacity eviction can remove the cut after lookup and before this
		// record. The page's continuation would then already fail. Return
		// that conflict instead of the page.
		if _, err := view.Store.ListResources(request); err != nil {
			return graph.ResourcePage{}, err
		}
	}
	return page, nil
}

// traverseFromCapture reads one capture's cut and members, as listFromCapture
// does for a listing.
func traverseFromCapture(view CutView, digest semreg.Digest, request graph.TraversalRequest) (graph.TraversalPage, error) {
	request.CutID = &digest
	if view.Cut == nil || view.Catalog == nil {
		return view.Store.Traverse(request)
	}
	page, err := graph.Traverse(view.Cut, view.Members, view.Catalog, request)
	if err != nil {
		return graph.TraversalPage{}, err
	}
	if page.NextPage != "" && view.Store != nil {
		if _, err := view.Store.Traverse(request); err != nil {
			return graph.TraversalPage{}, err
		}
	}
	return page, nil
}

// conflict names the pinned revision, and its expiry when the cut source says
// when it expired, in a revision_conflict.
func conflict(pinned semreg.Digest, err error) error {
	var expired *ExpiredError
	if errors.As(err, &expired) {
		return &semreg.Error{ID: semreg.RevisionConflict, Detail: fmt.Sprintf("tree: pinned revision %s expired at %s", pinned, expired.ExpiredAt.UTC().Format(time.RFC3339Nano))}
	}
	var graphError *semreg.Error
	if errors.As(err, &graphError) && graphError.ID == semreg.RevisionConflict {
		return &semreg.Error{ID: semreg.RevisionConflict, Detail: fmt.Sprintf("tree: pinned revision %s: %s", pinned, graphError.Detail)}
	}
	return err
}

// serving returns the view a read is served from: the capture's own cut when
// the request names no pin or names that cut, the exact retained cut of another
// pin, or revision_conflict.
func (c *TreeCut) serving(ctx context.Context, pin *semreg.Digest) (CutView, semreg.Digest, error) {
	if pin == nil || *pin == "" || *pin == c.view.Ref.CutID {
		// The capture answers from the body it retained itself, for as long as the
		// cut source still retains the cut; once it does not, the read is a
		// revision_conflict naming the revision.
		if _, err := c.tree.cfg.Cuts.Lookup(ctx, c.view.Ref); err != nil {
			return CutView{}, c.view.Ref.CutID, conflict(c.view.Ref.CutID, err)
		}
		return c.view, c.view.Ref.CutID, nil
	}
	view, err := c.tree.cfg.Cuts.Lookup(ctx, graph.CutRef{CutID: *pin})
	if err != nil {
		return CutView{}, *pin, conflict(*pin, err)
	}
	return view, *pin, nil
}

// ListResources serves the frozen listing from the retained cut of this capture
// (or the cut a pin names), with the cut's omission vector beside the page.
func (c *TreeCut) ListResources(ctx context.Context, request graph.ListRequest) (ListResult, error) {
	view, digest, err := c.serving(ctx, request.CutID)
	if err != nil {
		return ListResult{}, err
	}
	page, err := listFromCapture(view, digest, request)
	if err != nil {
		return ListResult{}, conflict(digest, err)
	}
	return ListResult{Page: page, NotIncluded: omissions(view)}, nil
}

// Traverse serves the frozen traversal the same way.
func (c *TreeCut) Traverse(ctx context.Context, request graph.TraversalRequest) (TraversalResult, error) {
	view, digest, err := c.serving(ctx, request.CutID)
	if err != nil {
		return TraversalResult{}, err
	}
	page, err := traverseFromCapture(view, digest, request)
	if err != nil {
		return TraversalResult{}, conflict(digest, err)
	}
	return TraversalResult{Page: page, NotIncluded: omissions(view)}, nil
}

// RetrieveLens serves the frozen lens retrieval with the members, the omission
// vector and the evaluation context of the view the capture holds, so a later
// page is answered from the first page's cut and context.
func (c *TreeCut) RetrieveLens(ctx context.Context, request graph.LensRequest) (graph.LensResult, error) {
	view, digest, err := c.serving(ctx, request.CutID)
	if err != nil {
		return graph.LensResult{}, err
	}
	return retrieveLens(view, digest, request, false)
}

func retrieveLens(view CutView, digest semreg.Digest, request graph.LensRequest, sessionOwned bool) (graph.LensResult, error) {
	if request.PageToken != "" && view.UnwrapLensToken != nil {
		token, ok := view.UnwrapLensToken(request.PageToken)
		if !ok {
			return graph.LensResult{}, conflict(digest, &semreg.Error{ID: semreg.RevisionConflict, Detail: "graph read: page token is for another capture scope"})
		}
		request.PageToken = token
	}
	members := view.Members
	if !sessionOwned {
		var err error
		members, err = cloneSnapshots(view.Members)
		if err != nil {
			return graph.LensResult{}, err
		}
	}
	type attempt struct {
		ref         graph.CutRef
		store       *graph.CutStore
		members     []semreg.Snapshot
		notIncluded []graph.NotIncludedAsset
		evals       []semreg.EvaluationContext
	}
	attempts := []attempt{{
		ref:         view.Ref,
		store:       view.Store,
		members:     members,
		notIncluded: omissions(view),
		evals:       lensEvals(view, request.PageToken != ""),
	}}
	if request.PageToken != "" && view.LensAttempts != nil {
		for _, extra := range view.LensAttempts() {
			// The shared store holds the newest body of this digest. A token
			// bound to an earlier capture has to read that capture's cut, or
			// the resumed page reports the newer completeness.
			store := view.Store
			body := members
			if extra.Cut != nil {
				var err error
				body, err = cloneSnapshots(extra.Members)
				if err != nil {
					return graph.LensResult{}, err
				}
				store = graph.NewCutStore(nil)
				if err = store.Retain(extra.Cut, body, view.Catalog); err != nil {
					return graph.LensResult{}, err
				}
			}
			attempts = append(attempts, attempt{
				ref: extra.Ref, store: store, members: body,
				notIncluded: append([]graph.NotIncludedAsset(nil), extra.NotIncluded...),
				evals:       extra.Evaluations,
			})
		}
	}
	var last error
	for _, attempt := range attempts {
		req := request
		req.CutID = &digest
		req.Members = attempt.members
		req.NotIncluded = append([]graph.NotIncludedAsset(nil), attempt.notIncluded...)
		if len(attempt.evals) == 0 {
			if last == nil {
				last = &semreg.Error{ID: semreg.RevisionConflict, Detail: "graph read: page token is for another cut or request"}
			}
			continue
		}
		for _, eval := range attempt.evals {
			result, err := graph.RetrieveLens(attempt.store, view.Catalog, req, eval)
			if err == nil {
				if result.NextPage != nil && attempt.store != view.Store && view.Store != nil {
					// The page was read from the earlier capture. Its next
					// token was minted on the temporary store, which is
					// discarded. Replaying the same request on the shared
					// store mints that token again and records it there, so
					// capacity eviction still sees it after the token that
					// opened this page expires. The replay's page is not the
					// one returned: the shared body reports the newer
					// completeness.
					_, _ = graph.RetrieveLens(view.Store, view.Catalog, req, eval)
				}
				if result.NextPage != nil && view.OnToken != nil {
					token := view.OnToken(attempt.ref, eval, *result.NextPage)
					result.NextPage = &token
				}
				if sessionOwned {
					return detachLensPage(result)
				}
				return result, nil
			}
			last = err
			if request.PageToken == "" || semreg.ErrorIdentifier(err) != semreg.RevisionConflict {
				return graph.LensResult{}, conflict(digest, err)
			}
		}
	}
	return graph.LensResult{}, conflict(digest, last)
}

// Session captures already hold private, wire-normalized snapshots. The graph
// reads them without mutation, but the page can share their nested values.
// Round-trip only the returned page to give the caller its own values.
func detachLensPage(page graph.LensResult) (graph.LensResult, error) {
	raw, err := json.Marshal(page)
	if err != nil {
		return graph.LensResult{}, err
	}
	var detached graph.LensResult
	if err := json.Unmarshal(raw, &detached); err != nil {
		return graph.LensResult{}, err
	}
	return detached, nil
}

func lensEvals(view CutView, token bool) []semreg.EvaluationContext {
	if token && view.Evaluations != nil {
		return view.Evaluations
	}
	return []semreg.EvaluationContext{view.Evaluation}
}

// Catalog reads the element catalog held with the cut.
func (c *TreeCut) Catalog(ctx context.Context) (CatalogResult, error) {
	view, _, err := c.serving(ctx, nil)
	if err != nil {
		return CatalogResult{}, err
	}
	return catalogOf(view.Catalog), nil
}

func catalogOf(catalog *graph.Catalog) CatalogResult {
	return CatalogResult{
		Digest: catalog.Digest(), Status: catalog.Status(), Planes: catalog.Planes(),
		Lenses: catalog.Lenses(), Entries: catalog.Elements(), FieldMetadata: catalog.FieldMetadata(),
	}
}

// ListResources is the unpinned (newest cut) or pinned listing without a
// capture in hand.
func (t *Tree) ListResources(ctx context.Context, request graph.ListRequest) (ListResult, error) {
	view, digest, err := t.view(ctx, request.CutID)
	if err != nil {
		return ListResult{}, err
	}
	page, err := listFromCapture(view, digest, request)
	if err != nil {
		return ListResult{}, conflict(digest, err)
	}
	return ListResult{Page: page, NotIncluded: omissions(view)}, nil
}

// Traverse is the traversal without a capture in hand.
func (t *Tree) Traverse(ctx context.Context, request graph.TraversalRequest) (TraversalResult, error) {
	view, digest, err := t.view(ctx, request.CutID)
	if err != nil {
		return TraversalResult{}, err
	}
	page, err := traverseFromCapture(view, digest, request)
	if err != nil {
		return TraversalResult{}, conflict(digest, err)
	}
	return TraversalResult{Page: page, NotIncluded: omissions(view)}, nil
}

// RetrieveLens is the lens retrieval without a capture in hand.
func (t *Tree) RetrieveLens(ctx context.Context, request graph.LensRequest) (graph.LensResult, error) {
	view, digest, err := t.view(ctx, request.CutID)
	if err != nil {
		return graph.LensResult{}, err
	}
	return retrieveLens(view, digest, request, false)
}

// Catalog is the catalog read of the newest cut.
func (t *Tree) Catalog(ctx context.Context) (CatalogResult, error) {
	view, err := t.cfg.Cuts.Capture(ctx, driver.Filter{})
	if err != nil {
		return CatalogResult{}, err
	}
	return catalogOf(view.Catalog), nil
}

func (t *Tree) view(ctx context.Context, pin *semreg.Digest) (CutView, semreg.Digest, error) {
	if pin == nil || *pin == "" {
		view, err := t.cfg.Cuts.Capture(ctx, driver.Filter{})
		if err != nil {
			return CutView{}, "", err
		}
		return view, view.Ref.CutID, nil
	}
	view, err := t.cfg.Cuts.Lookup(ctx, graph.CutRef{CutID: *pin})
	if err != nil {
		return CutView{}, *pin, conflict(*pin, err)
	}
	return view, *pin, nil
}

// ScopedInput is the driver.SemanticInput of one consuming session. Its scope is
// the session's filter; a capture can narrow it and never widen it.
type ScopedInput struct {
	tree  *Tree
	scope driver.Filter
	views map[string]CutView
}

var _ driver.SemanticInput = (*ScopedInput)(nil)
var _ driver.GroupedSemanticInput = (*ScopedInput)(nil)
var _ driver.RelationSemanticInput = (*ScopedInput)(nil)

// SemanticInput returns the scoped semantic input of a session with the scope.
func (t *Tree) SemanticInput(scope driver.Filter) *ScopedInput {
	// The session keeps its own copy of the scope: a later edit of the caller's
	// slice never widens or narrows what the session may read.
	scope.Assets = append([]semreg.AssetID(nil), scope.Assets...)
	return &ScopedInput{tree: t, scope: scope, views: map[string]CutView{}}
}

func (s *ScopedInput) narrow(filter driver.Filter) (driver.Filter, error) {
	if len(s.scope.Assets) == 0 {
		return filter, nil
	}
	if len(filter.Assets) == 0 {
		// The source is handed a copy, never the session's own scope slice.
		return driver.Filter{Assets: append([]semreg.AssetID(nil), s.scope.Assets...)}, nil
	}
	allowed := map[semreg.AssetID]struct{}{}
	for _, asset := range s.scope.Assets {
		allowed[asset] = struct{}{}
	}
	for _, asset := range filter.Assets {
		if _, ok := allowed[asset]; !ok {
			return driver.Filter{}, treeError(semreg.DanglingReference, "asset is outside the session scope")
		}
	}
	return filter, nil
}

// ReadRelations asks the cut source for complete coverage within the input's
// scope. Cut sources without this capability cannot establish coverage.
func (s *ScopedInput) ReadRelations(ctx context.Context, query driver.RelationQuery) (driver.RelationRead, error) {
	if err := ctx.Err(); err != nil {
		return driver.RelationRead{}, err
	}
	source, ok := s.tree.cfg.Cuts.(interface {
		ReadRelationRecords(context.Context, driver.Filter, driver.RelationQuery) (driver.RelationRead, error)
	})
	if !ok {
		return driver.RelationRead{}, errors.New("tree: cut source does not support relation reads")
	}
	return source.ReadRelationRecords(ctx, driver.Filter{Assets: slices.Clone(s.scope.Assets)}, query)
}

func refKey(ref graph.CutRef) (string, error) {
	raw, err := json.Marshal(ref)
	return string(raw), err
}

// Capture captures inside the session scope and keeps the view the CutRef names.
func (s *ScopedInput) Capture(ctx context.Context, filter driver.Filter) (driver.SemanticCut, error) {
	effective, err := s.narrow(filter)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	view, err := s.tree.cfg.Cuts.Capture(ctx, effective)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	s.expire(ctx)
	held, err := s.retainView(view)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	return semanticCutOf(held)
}

// CaptureGroups narrows every group before asking the cut source for one
// shared capture. Cut sources may provide grouped capture independently of
// their ordinary reads.
func (s *ScopedInput) CaptureGroups(ctx context.Context, filters []driver.Filter) (driver.GroupedCapture, error) {
	if err := ctx.Err(); err != nil {
		return driver.GroupedCapture{}, err
	}
	result := driver.GroupedCapture{Groups: make([]driver.CapturedGroup, len(filters))}
	if len(filters) == 0 {
		return result, nil
	}
	effective := make([]driver.Filter, len(filters))
	for i, filter := range filters {
		narrowed, err := s.narrow(filter)
		if err != nil {
			return driver.GroupedCapture{}, err
		}
		effective[i] = narrowed
	}
	source, ok := s.tree.cfg.Cuts.(interface {
		CaptureGroupViews(context.Context, []driver.Filter) ([]CutView, error)
	})
	if !ok {
		return driver.GroupedCapture{}, errors.New("tree: cut source does not support grouped capture")
	}
	views, err := source.CaptureGroupViews(ctx, effective)
	if err != nil {
		return driver.GroupedCapture{}, err
	}
	first := views[0]
	result.Cursor, result.Catalog, result.Evaluation = first.Cursor, first.Catalog.Digest(), first.Evaluation
	s.expire(ctx)
	for i, view := range views {
		if err := ctx.Err(); err != nil {
			return driver.GroupedCapture{}, err
		}
		cut, err := semanticCutOf(view)
		if err != nil {
			return driver.GroupedCapture{}, err
		}
		if _, err := s.retainView(view); err != nil {
			return driver.GroupedCapture{}, err
		}
		result.Groups[i] = driver.CapturedGroup{SemanticCut: cut, Findings: view.Cut.Findings()}
	}
	// Other captures can evict a retained cut while the result is being
	// copied. Check retention before handing these references to the caller.
	for _, view := range views {
		if err := s.checkViewRetention(ctx, view); err != nil {
			return driver.GroupedCapture{}, conflict(view.Ref.CutID, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return driver.GroupedCapture{}, err
	}
	return result, nil
}

func semanticCutOf(view CutView) (driver.SemanticCut, error) {
	visible := view.Members
	if excluded := view.Cut.Excluded(); len(excluded) != 0 {
		visible = make([]semreg.Snapshot, 0, len(view.Members))
		for _, member := range view.Members {
			if _, found := slices.BinarySearch(excluded, member.AssetID); !found {
				visible = append(visible, member)
			}
		}
	}
	handed, err := cloneSnapshots(visible)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	ref := view.Ref
	ref.Members = append([]graph.CutMember(nil), ref.Members...)
	ref.NotIncluded = append([]graph.NotIncludedAsset(nil), ref.NotIncluded...)
	routes, err := cloneRoutes(view.SettingRoutes)
	if err != nil {
		return driver.SemanticCut{}, err
	}
	return driver.SemanticCut{Ref: ref, Snapshots: handed, SettingRoutes: routes}, nil
}

// cloneRoutes copies setting routes so the copy shares no memory with the
// source's slice or the values it points to.
func cloneRoutes(in []driver.SettingRoute) ([]driver.SettingRoute, error) {
	if in == nil {
		return nil, nil
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	out := []driver.SettingRoute{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func cloneSnapshots(in []semreg.Snapshot) ([]semreg.Snapshot, error) {
	out := make([]semreg.Snapshot, len(in))
	for i, snapshot := range in {
		raw, err := semreg.CanonicalJSON(snapshot)
		if err != nil {
			return nil, err
		}
		if out[i], err = semreg.Decode[semreg.Snapshot](raw); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *ScopedInput) retainView(view CutView) (CutView, error) {
	key, err := refKey(view.Ref)
	if err != nil {
		return CutView{}, err
	}
	// The session keeps its own copy of the capture, and its own retention of
	// the captured cut body, so neither a consumer's edit of what it was handed
	// nor a later retain of the same digest changes what a page continuation of
	// this CutRef is answered from. A later capture that yields an equal CutRef
	// keeps the view the first capture issued its tokens on, unless that
	// capture is a new retained slot. The previous slot then expired, and the
	// next page is the new evaluation.
	s.tree.mu.Lock()
	held, kept := s.views[key]
	s.tree.mu.Unlock()
	sameSlot := kept && (view.Seq == 0 || held.Seq == view.Seq)
	if !sameSlot {
		detached, err := detachView(view)
		if err != nil {
			return CutView{}, err
		}
		s.tree.mu.Lock()
		if again, ok := s.views[key]; ok && (view.Seq == 0 || again.Seq == view.Seq) {
			held = again
		} else {
			s.views[key] = detached
			held = detached
		}
		s.tree.mu.Unlock()
	}
	return held, nil
}

// detachView copies the members and the reference vectors of a view and retains
// the captured cut with its members and catalog in a store of its own.
func detachView(view CutView) (CutView, error) {
	// A detached capture starts with its own evaluation. Unpinned tree
	// continuations can use the held evaluations on the source view.
	view.Evaluations = nil
	members, err := cloneSnapshots(view.Members)
	if err != nil {
		return CutView{}, err
	}
	view.Members = members
	if view.SettingRoutes, err = cloneRoutes(view.SettingRoutes); err != nil {
		return CutView{}, err
	}
	return retainOwn(view)
}

// retainOwn copies the reference vectors of a view and retains the captured cut
// with its members and catalog in a store of its own, so a later retain of the
// same cut digest in the source's store cannot change the body, or the
// completeness, this capture is answered from.
func retainOwn(view CutView) (CutView, error) {
	view.Ref.Members = append([]graph.CutMember(nil), view.Ref.Members...)
	view.Ref.NotIncluded = append([]graph.NotIncludedAsset(nil), view.Ref.NotIncluded...)
	store := graph.NewCutStore(nil)
	if err := store.Retain(view.Cut, view.Members, view.Catalog); err != nil {
		return CutView{}, err
	}
	view.Store = store
	return view, nil
}

// gone reports that the cut source no longer retains the cut it was asked for.
func gone(err error) bool {
	var expired *ExpiredError
	if errors.As(err, &expired) {
		return true
	}
	var graphError *semreg.Error
	return errors.As(err, &graphError) && graphError.ID == semreg.RevisionConflict
}

// expire drops the session views whose cut the cut source no longer retains, so
// the session keeps a view only as long as the source's own retention does.
func (s *ScopedInput) expire(ctx context.Context) {
	s.tree.mu.Lock()
	views := make(map[string]CutView, len(s.views))
	for key, view := range s.views {
		views[key] = view
	}
	s.tree.mu.Unlock()
	for key, view := range views {
		if gone(s.checkViewRetention(ctx, view)) {
			s.dropView(key, view)
		}
	}
}

func (s *ScopedInput) dropView(key string, view CutView) {
	s.tree.mu.Lock()
	defer s.tree.mu.Unlock()
	if current, ok := s.views[key]; ok && current.Store == view.Store {
		delete(s.views, key)
	}
}

// Resume returns the commits after the cursor inside the session scope.
func (s *ScopedInput) Resume(ctx context.Context, cursor driver.Cursor, filter driver.Filter) (driver.Changes, error) {
	effective, err := s.narrow(filter)
	if err != nil {
		return driver.Changes{}, err
	}
	if source, ok := s.tree.cfg.Cuts.(interface {
		ResumeViews(context.Context, driver.Cursor, driver.Filter) (driver.Changes, []CutView, error)
	}); ok {
		changes, views, err := source.ResumeViews(ctx, cursor, effective)
		if err != nil || changes.Resync {
			return changes, err
		}
		s.expire(ctx)
		for i, view := range views {
			commit, err := semanticCutOf(view)
			if err != nil {
				return driver.Changes{}, err
			}
			if _, err := s.retainView(view); err != nil {
				return driver.Changes{}, err
			}
			changes.Commits[i] = commit
		}
		return changes, nil
	}
	return s.tree.cfg.Cuts.Resume(ctx, cursor, effective)
}

func (s *ScopedInput) checkViewRetention(ctx context.Context, view CutView) error {
	if view.CheckRetention != nil {
		return view.CheckRetention()
	}
	_, err := s.tree.cfg.Cuts.Lookup(ctx, view.Ref)
	return err
}

// resolve returns the view the session captured for the CutRef while the cut
// source still retains that cut; a continuation that outlives the source's
// retention is a revision_conflict naming the revision.
func (s *ScopedInput) resolve(ctx context.Context, ref graph.CutRef) (CutView, error) {
	key, err := refKey(ref)
	if err != nil {
		return CutView{}, err
	}
	s.tree.mu.Lock()
	view, ok := s.views[key]
	s.tree.mu.Unlock()
	var lookup error
	if ok {
		lookup = s.checkViewRetention(ctx, view)
	} else {
		_, lookup = s.tree.cfg.Cuts.Lookup(ctx, ref)
	}
	if gone(lookup) {
		if ok {
			s.dropView(key, view)
		}
		return CutView{}, conflict(ref.CutID, lookup)
	}
	if !ok {
		return CutView{}, treeError(semreg.DanglingReference, "cut is not captured in this session")
	}
	// Any other lookup failure leaves retention unconfirmed. The caller gets
	// that error, and the view stays for a later read.
	if lookup != nil {
		return CutView{}, lookup
	}
	return view, nil
}

// RetrieveLens runs the frozen lens retrieval on the captured cut. The request
// cannot add a member, override the cut or widen the captured filter.
func (s *ScopedInput) RetrieveLens(ctx context.Context, ref graph.CutRef, request graph.LensRequest) (graph.LensResult, error) {
	view, err := s.resolve(ctx, ref)
	if err != nil {
		return graph.LensResult{}, err
	}
	return retrieveLens(view, view.Ref.CutID, request, true)
}

// SumMembers runs the frozen sum on the scoped lens result. A scope resource
// outside the captured filter is refused with dangling_reference before the
// frozen sum is called.
func (s *ScopedInput) SumMembers(ctx context.Context, ref graph.CutRef, request graph.LensRequest, fact semreg.DefinitionRef, scope semreg.ResourceID) (graph.MemberSum, error) {
	view, err := s.resolve(ctx, ref)
	if err != nil {
		return graph.MemberSum{}, err
	}
	if err := scope.Validate(); err != nil {
		return graph.MemberSum{}, err
	}
	if !currentIn(view, scope) {
		return graph.MemberSum{}, treeError(semreg.DanglingReference, "sum scope is outside the captured filter")
	}
	result, err := retrieveLens(view, view.Ref.CutID, request, true)
	if err != nil {
		return graph.MemberSum{}, err
	}
	return graph.SumMembers(result, fact, scope)
}

func currentIn(view CutView, id semreg.ResourceID) bool {
	excluded := map[semreg.AssetID]struct{}{}
	for _, asset := range view.Cut.Excluded() {
		excluded[asset] = struct{}{}
	}
	for _, member := range view.Members {
		if _, drop := excluded[member.AssetID]; drop {
			continue
		}
		for _, resource := range member.Resources {
			if resource.ResourceID == id && resource.State == semreg.ResourceCurrent {
				return true
			}
		}
	}
	return false
}
