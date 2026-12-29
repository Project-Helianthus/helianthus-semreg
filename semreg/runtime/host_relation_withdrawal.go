package runtime

import (
	"reflect"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// relationsUnchanged refuses to give a batch a newer revision than the one it
// names when a relation it withdraws has changed since. A withdrawal names only
// a key, so the revision its batch was prepared at says which relation the
// publisher saw. The replay history holds every later state of the asset; when
// it no longer reaches back to that revision, nothing shows that the relation
// is still the same one.
//
// On an asset with competing publishers an empty revision cannot authorize
// withdrawal of an operator relation. The kernel checks ownership of a native
// relation. For an asset with one publisher stamp uses the current revision
// for a batch without one.
// A relation that is not current is left to the kernel, which refuses its
// withdrawal.
//
// A publication after this check moves the asset's revision, so the kernel
// refuses the batch and the check runs again before the next stamp.
func (s *Service) relationsUnchanged(asset v1.AssetID, prepared v1.Uint64, withdrawals []v1.RelationKey) error {
	if len(withdrawals) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.heldLocked(asset)
	if held == nil || held.rest.Revisions.Semantic == prepared {
		return nil
	}
	conflict := &v1.Error{ID: v1.RevisionConflict, Detail: "relation withdrawal is older than the current relation"}
	current := make(map[v1.RelationKey]v1.RelationInstance, len(withdrawals))
	for _, key := range withdrawals {
		relation, ok := publishedRelation(held, key)
		if !ok {
			continue
		}
		if prepared == "" && relation.BasisClass == v1.RelationConfiguration {
			return conflict
		}
		current[key] = relation
	}
	if len(current) == 0 || prepared == "" {
		return nil
	}
	last := held
	for i := len(s.history) - 1; i >= 0; i-- {
		earlier := s.history[i].snapshotOf(asset)
		if earlier == nil {
			return conflict
		}
		if earlier == last {
			continue
		}
		last = earlier
		for key, relation := range current {
			if was, ok := publishedRelation(earlier, key); !ok || !reflect.DeepEqual(was, relation) {
				return conflict
			}
		}
		if earlier.rest.Revisions.Semantic == prepared {
			return nil
		}
	}
	return conflict
}

func (r histRec) snapshotOf(asset v1.AssetID) *heldSnapshot {
	for _, held := range r.Snapshots {
		if held.rest.AssetID == asset {
			return held
		}
	}
	return nil
}

// publishedRelation is the relation of the key as its publisher stated it. The
// kernel derives a conflict between relations and gives the record a new
// revision for it. Neither is a replacement: the kernel refuses a publication
// that changes nothing but the revision.
func publishedRelation(held *heldSnapshot, key v1.RelationKey) (v1.RelationInstance, bool) {
	for _, relation := range held.rest.Relations {
		if relation.Definition != key.Definition || relation.From != key.From || relation.To != key.To {
			continue
		}
		relation.Revision = ""
		if relation.State == v1.LinkConflict {
			relation.State = v1.LinkQualified
		}
		return relation, true
	}
	return v1.RelationInstance{}, false
}
