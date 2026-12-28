package runtime

import (
	"context"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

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
		views[i], err = s.remember(view)
		if err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return views, nil
}
