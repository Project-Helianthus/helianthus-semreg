package tree

import (
	"encoding/json"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// snapshotCopies belongs to one view. When wire is provided, the caller and
// retained view can bind separate snapshots from the same strictly decoded
// bytes. The bytes are indexed by member position and live only for the handoff.
type snapshotCopies struct {
	members []semreg.Snapshot
	wire    [][]byte
	// Only a detached session view can supply already normalized members.
	normalized bool
}

func cloneSnapshots(in []semreg.Snapshot) ([]semreg.Snapshot, error) {
	return (snapshotCopies{members: in}).clone(nil)
}

func (c snapshotCopies) clone(excluded []semreg.AssetID) ([]semreg.Snapshot, error) {
	out := make([]semreg.Snapshot, 0, len(c.members))
	for i, member := range c.members {
		if _, drop := slices.BinarySearch(excluded, member.AssetID); drop {
			continue
		}
		detached, err := c.cloneMember(i, member)
		if err != nil {
			return nil, err
		}
		out = append(out, detached)
	}
	return slices.Clip(out), nil
}

func (c snapshotCopies) cloneMember(i int, member semreg.Snapshot) (semreg.Snapshot, error) {
	if c.normalized {
		raw, err := json.Marshal(member)
		if err != nil {
			return semreg.Snapshot{}, err
		}
		return bindSnapshotCopy(raw)
	}
	if c.wire != nil && c.wire[i] != nil {
		return bindSnapshotCopy(c.wire[i])
	}

	raw, err := semreg.CanonicalJSON(member)
	if err != nil {
		return semreg.Snapshot{}, err
	}
	detached, err := semreg.Decode[semreg.Snapshot](raw)
	if err == nil && c.wire != nil {
		c.wire[i] = raw
	}
	return detached, err
}

// Bind validated bytes through the snapshot's wire methods, including the
// historical relation representation, and allocate a fresh object graph.
func bindSnapshotCopy(raw []byte) (semreg.Snapshot, error) {
	var snapshot semreg.Snapshot
	err := json.Unmarshal(raw, &snapshot)
	return snapshot, err
}
