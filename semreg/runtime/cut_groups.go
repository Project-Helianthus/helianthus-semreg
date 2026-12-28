package runtime

import (
	"context"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type groupedView struct {
	view  View
	order uint64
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
// have the same digest and different omissions.
func (s *Service) retainGroupedViews(views []View) error {
	first := views[0]
	anchor := first.Ref.CutID
	s.mu.Lock()
	defer s.mu.Unlock()
	if stored := s.views[viewKey(first.Ref)]; stored == nil || stored.seq != first.seq || !s.retained(anchor) {
		return s.conflict(anchor)
	}
	if len(views) == 1 {
		return nil
	}
	if s.groupedViews == nil {
		s.groupedViews = make(map[v1.Digest]map[string]groupedView)
	}
	held := s.groupedViews[anchor]
	if held == nil {
		held = make(map[string]groupedView)
		s.groupedViews[anchor] = held
	}
	order := s.takeSeq()
	for i := 1; i < len(views); i++ {
		view := &views[i]
		view.evalFiltered = len(view.Filter.Assets) != 0
		key := viewKey(view.Ref)
		if stored := s.views[key]; stored != nil && s.retained(view.Ref.CutID) {
			view.seq = stored.seq
		} else if prior, ok := s.groupedViewLocked(key); ok {
			view.seq = prior.seq
		} else {
			view.seq = order
		}
		held[key] = groupedView{view: *view, order: order}
	}
	return nil
}

func (s *Service) groupedViewLocked(key string) (View, bool) {
	var newest groupedView
	for anchor, views := range s.groupedViews {
		if candidate := views[key]; candidate.order > newest.order && s.retained(anchor) {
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
