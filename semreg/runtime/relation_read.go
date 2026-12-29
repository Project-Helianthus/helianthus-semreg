package runtime

import (
	"context"
	"slices"
	"strings"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

var _ driver.RelationSemanticInput = (*Input)(nil)
var _ driver.RelationSemanticInput = (*hostInput)(nil)

func (in *Input) ReadRelations(ctx context.Context, query driver.RelationQuery) (driver.RelationRead, error) {
	return in.svc.readRelations(ctx, in.scope, in.session, query)
}

func (h *hostInput) ReadRelations(ctx context.Context, query driver.RelationQuery) (driver.RelationRead, error) {
	return h.session.svc.readRelations(ctx, h.session.scope, h.session, query)
}

// ReadRelationRecords is the optional tree cut-source port for a scoped read.
func (h *hostCuts) ReadRelationRecords(ctx context.Context, scope driver.Filter, query driver.RelationQuery) (driver.RelationRead, error) {
	return h.svc.readRelations(ctx, scope, nil, query)
}

func (s *Service) readRelations(ctx context.Context, scope driver.Filter, session *Session, query driver.RelationQuery) (driver.RelationRead, error) {
	if err := ctx.Err(); err != nil {
		return driver.RelationRead{}, err
	}
	if err := query.Validate(); err != nil {
		return driver.RelationRead{}, err
	}
	ends := make(map[v1.RelationAbsenceKey]bool, len(query.Ends))
	for _, end := range query.Ends {
		def, ok := s.catalog.RelationDefinition(end.Definition)
		if !ok || def.Membership.Disposition != v1.GraphMember {
			return driver.RelationRead{}, &v1.Error{ID: v1.MembershipMissing, Detail: "relation definition is not a catalog member"}
		}
		ends[end] = true
	}
	allowed := make(map[v1.AssetID]bool, len(scope.Assets))
	for _, asset := range scope.Assets {
		allowed[asset] = true
	}
	read, err := s.relationRowsAt(ctx, allowed, session, ends)
	if err != nil {
		return driver.RelationRead{}, err
	}
	// Each row still refers to immutable committed data. Sort and detach
	// only the matches after releasing the commit lock.
	slices.SortStableFunc(read.Relations, func(a, b driver.HeldRelation) int {
		return strings.Compare(string(a.AssetID), string(b.AssetID))
	})
	slices.SortStableFunc(read.Absences, func(a, b driver.HeldRelationAbsence) int {
		return strings.Compare(string(a.AssetID), string(b.AssetID))
	})
	detached, err := cloneValue(read)
	if err != nil {
		return driver.RelationRead{}, err
	}
	if err := ctx.Err(); err != nil {
		return driver.RelationRead{}, err
	}
	return detached, nil
}

func (s *Service) relationRowsAt(ctx context.Context, allowed map[v1.AssetID]bool, session *Session, ends map[v1.RelationAbsenceKey]bool) (driver.RelationRead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return driver.RelationRead{}, err
	}
	if session != nil {
		if err := s.relationReaderLocked(session); err != nil {
			return driver.RelationRead{}, err
		}
	}
	if len(allowed) != 0 {
		for asset := range s.kernels {
			if !allowed[asset] {
				return driver.RelationRead{}, relationScopeError()
			}
		}
		for asset := range s.hidden {
			if !allowed[asset] {
				return driver.RelationRead{}, relationScopeError()
			}
		}
	}
	if s.relationCoverageUnavailableLocked(session == nil) {
		return driver.RelationRead{}, &v1.Error{ID: v1.RevisionConflict, Detail: "committed relation coverage is unavailable"}
	}
	read := driver.RelationRead{Cursor: s.cursorAt(s.position)}
	for asset := range s.kernels {
		if err := ctx.Err(); err != nil {
			return driver.RelationRead{}, err
		}
		held := s.heldLocked(asset)
		if held == nil {
			// This kernel has never committed.
			continue
		}
		for _, relation := range held.rest.Relations {
			from := v1.RelationAbsenceKey{Definition: relation.Definition, Resource: relation.From, Side: v1.AbsenceFrom}
			to := v1.RelationAbsenceKey{Definition: relation.Definition, Resource: relation.To, Side: v1.AbsenceTo}
			if ends[from] || ends[to] {
				if len(read.Relations)+len(read.Absences) == driver.MaxRelationReadRecords {
					return driver.RelationRead{}, relationRecordBound()
				}
				read.Relations = append(read.Relations, driver.HeldRelation{AssetID: asset, Relation: relation})
			}
		}
		for _, absence := range held.rest.RelationAbsences {
			end := v1.RelationAbsenceKey{Definition: absence.Definition, Resource: absence.Resource, Side: absence.Side}
			if ends[end] {
				if len(read.Relations)+len(read.Absences) == driver.MaxRelationReadRecords {
					return driver.RelationRead{}, relationRecordBound()
				}
				read.Absences = append(read.Absences, driver.HeldRelationAbsence{AssetID: asset, Absence: absence})
			}
		}
	}
	return read, nil
}

func (s *Service) relationCoverageUnavailableLocked(treeRead bool) bool {
	// The tree is exposed before Start. Host startup attempts recovery before
	// publishing the installation, and temporarily detaches recovery while
	// publishing it. Wait for both before trusting the coverage of a tree read.
	if treeRead && (s.installation == "" || s.recovery == nil) {
		return true
	}
	for _, hidden := range s.hidden {
		if hidden {
			return true
		}
	}
	if s.recovery == nil {
		return false
	}
	// An unreadable publisher journal can leave records out before recovery
	// can associate the publisher with a home to hide.
	s.recovery.mu.Lock()
	defer s.recovery.mu.Unlock()
	return s.recovery.incomplete
}

func (s *Service) relationReaderLocked(session *Session) error {
	session.mu.Lock()
	fenced := session.fenced
	session.mu.Unlock()
	spec := session.spec
	if fenced || s.fencedGen[fenceKey(spec.Source, spec.Epoch, spec.Generation)] || s.failed[session.id] || s.hidden[spec.Asset] {
		return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "fenced generation"}
	}
	if session.ended {
		return &v1.Error{ID: v1.StaleSourceEpoch, Detail: "source epoch ended"}
	}
	return nil
}

func relationScopeError() error {
	return &v1.Error{ID: v1.DanglingReference, Detail: "session scope cannot establish complete relation coverage"}
}

func relationRecordBound() error {
	return &v1.Error{ID: v1.BoundsExceeded, Detail: "relation read matches more than 8192 records"}
}
