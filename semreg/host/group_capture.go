package host

import (
	"context"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// CaptureGroups reads asset selections from one frozen site state. It has the
// same installation-wide authority as Cut. Use Tree().SemanticInput(scope)
// for a reader with narrower authority and for follow-up reads of its cuts.
func (s *Site) CaptureGroups(ctx context.Context, groups []driver.Filter) (driver.GroupedCapture, error) {
	return s.Tree().SemanticInput(driver.Filter{}).CaptureGroups(ctx, groups)
}
