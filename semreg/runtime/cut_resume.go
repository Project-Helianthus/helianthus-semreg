package runtime

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

var errResumedCutExpired = errors.New("runtime: resumed cut expired")

// ResumeViews returns the history represented by Resume together with the
// exact scoped graph bodies that the caller may retain for session reads.
func (h *hostCuts) ResumeViews(ctx context.Context, cursor driver.Cursor, filter driver.Filter) (driver.Changes, []tree.CutView, error) {
	filter = cloneFilter(filter)
	var views []tree.CutView
	changes, err := h.svc.resume(ctx, cursor, filter, func(rec histRec, filter driver.Filter) (driver.SemanticCut, error) {
		if expiry := h.svc.replayExpiryLocked(rec.Position, filter); !expiry.IsZero() && !h.svc.clock.Now().Before(expiry) {
			return driver.SemanticCut{}, errResumedCutExpired
		}
		view, err := h.svc.replayView(rec, filter)
		if err != nil {
			return driver.SemanticCut{}, err
		}
		views = append(views, tree.CutView{
			Ref: view.Ref, Cut: view.Cut, Members: view.graphMembers, Catalog: view.Catalog,
			Evaluation: view.Evaluation, Cursor: view.Cursor, SettingRoutes: view.Routes,
			CheckRetention: func() error { return h.svc.checkReplayRetention(view.Ref.CutID, rec.Position, filter) },
		})
		return semanticOf(view), nil
	})
	return changes, views, err
}

func (s *Service) replayView(rec histRec, filter driver.Filter) (View, error) {
	snaps := filterSnaps(rec.Snapshots, filter)
	var omissions []graph.NotIncludedAsset
	for _, row := range rec.Omissions {
		if inFilter(filter, row.AssetID) {
			omissions = append(omissions, row)
		}
	}
	cut, omissions, err := assembleScopedCut(snaps, s.catalog, omissions)
	if err != nil {
		return View{}, err
	}
	visible := visibleSnaps(snaps, cut)
	routes, err := routeViews(rec.Routes, visible, cut)
	if err != nil {
		return View{}, err
	}
	return View{
		Ref: graph.CutRef{CutID: cut.ID(), Completeness: cut.Completeness(), Members: cut.Members(), NotIncluded: omissions},
		Cut: cut, Members: visible, graphMembers: snaps, Catalog: s.catalog, Evaluation: rec.Evaluation,
		Cursor: s.cursorAt(rec.Position), Routes: routes, Omissions: omissions,
	}, nil
}

func assembleScopedCut(snaps []v1.Snapshot, catalog *graph.Catalog, omissions []graph.NotIncludedAsset) (*graph.Cut, []graph.NotIncludedAsset, error) {
	completeness := graph.CutComplete
	if len(omissions) != 0 {
		completeness = graph.CutPartial
	}
	cut, err := graph.AssembleCut(snaps, catalog, completeness)
	if err != nil {
		return nil, nil, err
	}
	omissions = mergeFindings(cut, snaps, append([]graph.NotIncludedAsset(nil), omissions...))
	if len(omissions) != 0 && cut.Completeness() == graph.CutComplete {
		cut, err = graph.AssembleCut(snaps, catalog, graph.CutPartial)
	}
	return cut, omissions, err
}

func (s *Service) replayExpiryLocked(position uint64, filter driver.Filter) time.Time {
	next := sort.Search(len(s.history), func(i int) bool { return s.history[i].Position > position })
	for _, rec := range s.history[next:] {
		if historyMatches(rec, filter) {
			return rec.CommittedAt.Add(graph.CutRetention)
		}
	}
	return time.Time{}
}

func (s *Service) checkReplayRetention(id v1.Digest, position uint64, filter driver.Filter) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expiry := s.replayExpiryLocked(position, filter); !expiry.IsZero() && !s.clock.Now().Before(expiry) {
		return &tree.ExpiredError{CutID: id, ExpiredAt: expiry}
	}
	return nil
}
