package host

import (
	"context"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// HostPublicationGrant is the embedding application's typed source and asset
// authority for host-owned publication.
type HostPublicationGrant = runtime.HostPublicationGrant

// ErrOwnedCommitUncertain identifies a staged publication awaiting durable
// readback. Query the same commit before deciding how to proceed.
var ErrOwnedCommitUncertain = runtime.ErrOwnedCommitUncertain

// OpenOwnedPublication opens the configured source on a started site.
func (s *Site) OpenOwnedPublication(ctx context.Context, source v1.SourceID) (*runtime.OwnedPublication, error) {
	return s.rt.OpenOwnedPublication(ctx, source)
}
