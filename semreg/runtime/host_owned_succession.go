package runtime

import (
	"reflect"
	"slices"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// resourceHome is the asset in which an accepted publication most recently made
// a resource current, and who published it.
type resourceHome struct {
	Asset     v1.AssetID      `json:"asset"`
	Publisher life.InstanceID `json:"publisher"`
	Position  uint64          `json:"position"`
}

type resourceHomes map[v1.ResourceID]resourceHome

// note keeps the last home of each resource the accepted record made current.
func (h *resourceHomes) note(record journalRecord) {
	for _, resource := range record.Batch.ResourceUpserts {
		if resource.State != v1.ResourceCurrent || record.Position < (*h)[resource.ResourceID].Position {
			continue
		}
		if *h == nil {
			*h = resourceHomes{}
		}
		(*h)[resource.ResourceID] = resourceHome{Asset: record.Asset, Publisher: record.Instance, Position: record.Position}
	}
}

func (r *Recovery) lastHome(id v1.ResourceID) resourceHome {
	if r == nil {
		return resourceHome{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.homes[id]
}

// succeededResources are the withdrawn resources of the home that the batch
// restores although another host-owned source is their recorded owner. The
// accepted state alone decides whether that owner released them and whether
// they are the same subject. Any other upsert of a foreign resource is refused.
// The caller holds the service lock.
func (s *Service) succeededResources(batch v1.PublicationBatch, before v1.Snapshot) (map[string]v1.Resource, error) {
	restored := map[string]v1.Resource{}
	for _, next := range batch.ResourceUpserts {
		key := "resource:" + string(next.ResourceID)
		owner := s.ownedRecords[batch.AssetID][key]
		at := slices.IndexFunc(before.Resources, func(r v1.Resource) bool { return r.ResourceID == next.ResourceID })
		if owner == "" || owner == batch.SourceID || at < 0 {
			continue
		}
		previous := before.Resources[at]
		if next.State != v1.ResourceCurrent || previous.State != v1.ResourceWithdrawn || !s.releasedResource(next.ResourceID, before, owner) {
			return nil, ownedCollision()
		}
		if previous.Kind != next.Kind || !sameAnchorBesideEvidence(previous.Anchor, next.Anchor) || !reflect.DeepEqual(previous.Supersedes, next.Supersedes) {
			return nil, &v1.Error{ID: v1.IdentityDrift, Detail: "host publication successor changed resource identity"}
		}
		restored[key] = next
	}
	return restored, nil
}

// releasedResource reports that the recorded owner has withdrawn from the home,
// and that the home is the last one of the resource. An owner whose recovery
// failed has accepted publications this service does not hold. The placement
// checks refuse a resource that another home has current or retired.
func (s *Service) releasedResource(id v1.ResourceID, before v1.Snapshot, owner v1.SourceID) bool {
	publisher := life.InstanceID(ownedPublisherPrefix + string(owner))
	last := s.recovery.lastHome(id)
	if last.Asset != before.AssetID || last.Publisher != publisher || s.failed[publisher] {
		return false
	}
	return !slices.ContainsFunc(before.Sources, func(source v1.SourceDescriptor) bool {
		return source.SourceID == owner && source.State == v1.SourceCurrent
	})
}

func sameAnchorBesideEvidence(a, b v1.ResourceAnchor) bool {
	a.Evidence, b.Evidence = nil, nil
	return reflect.DeepEqual(a, b)
}

// checkSuccessorIdentity requires the successor's own identity basis for each
// restored resource in the prospective snapshot. The kernel has checked there
// that an operator slot has an operator origin with evidence.
func checkSuccessorIdentity(restored map[string]v1.Resource, after v1.Snapshot, successor v1.SourceID) error {
	for _, resource := range restored {
		if resource.Anchor.Basis != v1.AnchorOperatorSlot && !observedBySuccessor(resource, after, successor) {
			return &v1.Error{ID: v1.IdentityNotQualified, Detail: "host publication successor does not identify the resource"}
		}
	}
	return nil
}

func observedBySuccessor(resource v1.Resource, after v1.Snapshot, successor v1.SourceID) bool {
	binding := resource.Origin.BindingID
	if binding == nil || !slices.ContainsFunc(after.Bindings, func(b v1.NativeBinding) bool {
		return b.BindingID == *binding && b.SourceID == successor && b.State == v1.BindingCurrent
	}) {
		return false
	}
	return slices.ContainsFunc(after.IdentityLinks, func(link v1.IdentityLink) bool {
		return link.BindingID == *binding && link.State == v1.LinkQualified && link.Resource != nil &&
			linkIdentifies(link, resource.ResourceID, after.Resources)
	})
}

// linkIdentifies follows the anchor parents from the resource to the nearest
// native identity, or to the equipment or function that ends the chain. The
// link names a member of that chain and has the key of the native identity it
// reaches. A native identity is never identified through its parent. A parent
// the snapshot does not have leaves the enclosing unit unknown.
func linkIdentifies(link v1.IdentityLink, id v1.ResourceID, resources []v1.Resource) bool {
	named := false
	for range resources {
		at := slices.IndexFunc(resources, func(r v1.Resource) bool { return r.ResourceID == id })
		if at < 0 {
			return false
		}
		named = named || *link.Resource == id
		anchor := resources[at].Anchor
		if anchor.Basis == v1.AnchorNativeIdentity {
			return named && link.Key != nil && anchor.Key != nil && *link.Key == *anchor.Key
		}
		if anchor.Class == v1.AnchorEquipment || anchor.Class == v1.AnchorFunction || anchor.Parent == nil {
			return named
		}
		id = *anchor.Parent
	}
	return false
}
