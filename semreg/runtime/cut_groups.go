package runtime

import (
	"context"
	"slices"
	"time"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

type groupedView struct {
	view  View
	order uint64
	until time.Time
}

// captureGroupViews assembles already authorized selections independently.
// Each assembly starts from committed inputs before graph exclusion.
func (s *Service) captureGroupViews(ctx context.Context, filters []driver.Filter) ([]View, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(filters) == 0 {
		return nil, nil
	}
	for _, filter := range filters {
		if err := filter.Validate(); err != nil {
			return nil, err
		}
	}
	inputs, err := s.freezeCapture()
	if err != nil {
		return nil, err
	}

	views := make([]View, len(filters))
	for i, filter := range filters {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		view, err := inputs.assemble(filter)
		if cancelled := ctx.Err(); cancelled != nil {
			return nil, cancelled
		}
		if err != nil {
			return nil, err
		}
		if i == 0 {
			views[i], err = s.remember(view)
			if err != nil {
				return nil, err
			}
		} else {
			views[i] = *view
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.retainGroupedViews(views); err != nil {
		return nil, err
	}
	return views, nil
}

// retainGroupedViews gives the other selections the first cut's retention
// slot. Full references still name individual cuts, even when two selections
// have the same digest and different omissions. Selections superseded under
// the same anchor age independently of the anchor.
func (s *Service) retainGroupedViews(views []View) error {
	first := views[0]
	anchor := first.Ref.CutID
	s.mu.Lock()
	defer s.mu.Unlock()
	if stored := s.views[viewKey(first.Ref)]; stored == nil || stored.seq != first.seq || !s.retained(anchor) {
		return s.conflict(anchor)
	}
	held := s.groupedViews[anchor]
	if len(views) == 1 && len(held) == 0 {
		return nil
	}
	if s.groupedViews == nil {
		s.groupedViews = make(map[v1.Digest]map[string]groupedView)
	}
	if held == nil {
		held = make(map[string]groupedView)
		s.groupedViews[anchor] = held
	}
	now := s.clock.Now()
	order := s.takeSeq()
	for i := 1; i < len(views); i++ {
		view := &views[i]
		view.evalFiltered = len(view.Filter.Assets) != 0
		key := viewKey(view.Ref)
		if stored := s.views[key]; stored != nil && s.retained(view.Ref.CutID) {
			view.seq = stored.seq
		} else if prior, ok := s.groupedViewLocked(key, now); ok {
			view.seq = prior.seq
		} else {
			view.seq = order
		}
		held[key] = groupedView{view: *view, order: order}
	}
	pruneSupersededGroups(held, order, now)
	return nil
}

// Each capture order occupies one slot, regardless of how many selections it
// holds. Evict every selection still held by an order when its slot is evicted.
func pruneSupersededGroups(held map[string]groupedView, order uint64, now time.Time) {
	superseded := make(map[uint64]struct{})
	for key, candidate := range held {
		if candidate.order == order {
			continue
		}
		if candidate.until.IsZero() {
			candidate.until = now.Add(graph.CutRetention)
			held[key] = candidate
		}
		if !now.Before(candidate.until) {
			delete(held, key)
			continue
		}
		superseded[candidate.order] = struct{}{}
	}
	if excess := len(superseded) - (graph.MaxRetainedCuts - 1); excess > 0 {
		orders := make([]uint64, 0, len(superseded))
		for past := range superseded {
			orders = append(orders, past)
		}
		slices.Sort(orders)
		for key, candidate := range held {
			if candidate.order < orders[excess] {
				delete(held, key)
			}
		}
	}
}

func (s *Service) groupedViewLocked(key string, now time.Time) (View, bool) {
	var newest groupedView
	for anchor, views := range s.groupedViews {
		candidate := views[key]
		if !candidate.until.IsZero() && !now.Before(candidate.until) {
			delete(views, key)
			continue
		}
		if candidate.order > newest.order && s.retained(anchor) {
			newest = candidate
		}
	}
	return newest.view, newest.order != 0
}

func (s *Service) pruneGroupedViewsLocked() {
	for anchor := range s.groupedViews {
		if !s.retained(anchor) {
			delete(s.groupedViews, anchor)
		}
	}
}
