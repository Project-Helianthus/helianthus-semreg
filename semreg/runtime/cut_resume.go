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

// maxReplayHistory is the number of commits kept for replay. Each holds the
// current snapshots of the installation, so the number is finite; it is the
// figure the operation kernel uses for its replay history by default. A cursor
// older than the kept commits is answered with a resync.
const maxReplayHistory = 1024

// commitMark dates the change to one asset whose commit left the replay history.
type commitMark struct {
	position uint64
	changed  v1.AssetID
	at       time.Time
}

// trimHistoryLocked holds history to its budget. A replayed cut a session still
// reads expires from the commit that superseded it, so the date of a dropped
// commit is kept for the cut retention, and after that only the newest of each
// asset.
func (s *Service) trimHistoryLocked() {
	if len(s.history) == 0 {
		return
	}
	now := s.history[len(s.history)-1].CommittedAt
	for len(s.history) > s.historyBudget {
		rec := s.history[0]
		for _, asset := range rec.ChangedAssets {
			s.trimmed = append(s.trimmed, commitMark{position: rec.Position, changed: asset, at: rec.CommittedAt})
		}
		s.history[0] = histRec{}
		s.history = s.history[1:]
	}
	for len(s.trimmed) > 0 && !now.Before(s.trimmed[0].at.Add(graph.CutRetention)) {
		s.trimmedExpired[s.trimmed[0].changed] = s.trimmed[0]
		s.trimmed = s.trimmed[1:]
	}
}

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
	var committed []v1.Snapshot
	for _, held := range rec.Snapshots {
		committed = append(committed, held.snapshot())
	}
	snaps := filterSnaps(committed, filter)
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
	var expired time.Time
	for asset, mark := range s.trimmedExpired {
		if mark.position > position && inFilter(filter, asset) {
			if expiry := mark.at.Add(graph.CutRetention); expired.IsZero() || expiry.Before(expired) {
				expired = expiry
			}
		}
	}
	if !expired.IsZero() {
		return expired
	}
	for _, mark := range s.trimmed {
		if mark.position > position && inFilter(filter, mark.changed) {
			return mark.at.Add(graph.CutRetention)
		}
	}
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
