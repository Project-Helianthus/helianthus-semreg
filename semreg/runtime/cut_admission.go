package runtime

import (
	"fmt"
	"sort"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

var _ tree.CutHolder = (*hostCuts)(nil)

// HoldCut holds the lock every commit is applied under, so no publication
// becomes visible between this comparison and release.
func (h *hostCuts) HoldCut(expected tree.CutCondition) (func(), error) {
	h.svc.mu.Lock()
	current, err := h.svc.committedCutLocked(expected.Scope)
	if err == nil && current != expected.CutID {
		err = fmt.Errorf("runtime: cut %s is not the committed cut of its scope", expected.CutID)
	}
	if err != nil {
		h.svc.mu.Unlock()
		return nil, err
	}
	return h.svc.mu.Unlock, nil
}

// committedCutLocked is the identifier a capture of the scope would have now. It
// reads the committed snapshot identifiers only, so it neither copies a snapshot
// nor retains a cut. A scope with more snapshots than one cut reads has no cut,
// so it has no identifier either.
func (s *Service) committedCutLocked(scope driver.Filter) (v1.Digest, error) {
	members := []graph.CutMember{}
	for asset, kernel := range s.kernels {
		if s.hidden[asset] || !inFilter(scope, asset) {
			continue
		}
		if id := kernel.CurrentID(); id != "" {
			members = append(members, graph.CutMember{AssetID: asset, SnapshotID: id})
		}
	}
	if len(members) > graph.MaxCutMembers {
		return "", &v1.Error{ID: v1.BoundsExceeded, Detail: fmt.Sprintf("runtime: the scope has more than %d member snapshots", graph.MaxCutMembers)}
	}
	sort.Slice(members, func(i, j int) bool { return members[i].AssetID < members[j].AssetID })
	return v1.DigestRecord(committedCut{Contract: graph.CutContract, Members: members})
}

// committedCut is the identity object of a graph cut (graph contract, section
// 11.3), as graph.AssembleCut digests it.
type committedCut struct {
	Contract string            `json:"contract"`
	Members  []graph.CutMember `json:"members"`
}

// Validate checks the members the digest covers.
func (c committedCut) Validate() error {
	for _, member := range c.Members {
		if err := member.Validate(); err != nil {
			return err
		}
	}
	return nil
}
