package driver

import (
	"context"
	"fmt"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

const (
	// MaxRelationReadEnds bounds the number of named ends in one read.
	MaxRelationReadEnds = 256
	// MaxRelationReadRecords bounds the combined relation and absence rows.
	MaxRelationReadRecords = 8192
)

// RelationSemanticInput optionally reads committed relation ownership through
// a session's semantic input. Each end selects an exact relation definition,
// resource ID and direction. A row matching multiple ends is returned once.
// The read covers every asset that can hold committed relations at its cursor.
// Insufficient scope, unavailable committed state, overflow, or cancellation
// returns an error and no result. A successful empty result establishes that
// no matching record was committed at that position. It does not assert a
// graph absence or grant publication authority.
type RelationSemanticInput interface {
	SemanticInput
	ReadRelations(context.Context, RelationQuery) (RelationRead, error)
}

// RelationQuery selects the union of the named ends. Ends must be nonempty and
// unique. A resource ID may be named before the resource is first published.
type RelationQuery struct {
	Ends []v1.RelationAbsenceKey
}

// Validate checks the count and the exact definition, resource ID and side of
// each distinct end.
func (q RelationQuery) Validate() error {
	if len(q.Ends) == 0 || len(q.Ends) > MaxRelationReadEnds {
		return &v1.Error{ID: v1.BoundsExceeded, Detail: "relation read requires one to 256 ends"}
	}
	seen := make(map[v1.RelationAbsenceKey]struct{}, len(q.Ends))
	for i, end := range q.Ends {
		if err := first(end.Definition.Validate(), end.Resource.Validate(), end.Side.Validate()); err != nil {
			return fmt.Errorf("ends[%d]: %w", i, err)
		}
		if _, ok := seen[end]; ok {
			return &v1.Error{ID: v1.DuplicateKey, Detail: "duplicate relation end"}
		}
		seen[end] = struct{}{}
	}
	return nil
}

// RelationRead carries detached snapshot records and the common commit cursor.
// Each collection is ordered by its holding asset, then by snapshot order.
// The records retain their committed state, basis and origin.
type RelationRead struct {
	Cursor    Cursor
	Relations []HeldRelation
	Absences  []HeldRelationAbsence
}

// HeldRelation is a committed relation and the asset whose snapshot holds it.
type HeldRelation struct {
	AssetID  v1.AssetID
	Relation v1.RelationInstance
}

// HeldRelationAbsence is a committed absence statement and its holding asset.
type HeldRelationAbsence struct {
	AssetID v1.AssetID
	Absence v1.RelationAbsence
}
