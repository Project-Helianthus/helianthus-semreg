package runtime

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// resourceHome is the asset in which an accepted publication most recently made
// a resource current, and who published it. Retired is set once any home has
// retired the resource, and stays set when the publisher leaves that home.
// Asset and Publisher are empty for a resource that was never current. Holders
// has the latest publisher of the resource in each home, in any state. Left has
// a later publisher in a home whose publication there was not replayed.
type resourceHome struct {
	Asset     v1.AssetID                    `json:"asset"`
	Publisher life.InstanceID               `json:"publisher"`
	Position  uint64                        `json:"position"`
	Retired   bool                          `json:"retired,omitempty"`
	Holders   map[v1.AssetID]resourceHolder `json:"holders,omitempty"`
	Left      map[v1.AssetID]resourceHolder `json:"left,omitempty"`
}

type resourceHolder struct {
	Publisher life.InstanceID `json:"publisher"`
	Position  uint64          `json:"position"`
}

type resourceHomes map[v1.ResourceID]resourceHome

// note keeps the holder of each resource the accepted record wrote, the last
// home of each one it made current, and that it retired one. Records can come in
// any order. A retry of an accepted batch published nothing.
func (h *resourceHomes) note(record journalRecord) {
	if record.Repeated {
		return
	}
	for _, resource := range record.Batch.ResourceUpserts {
		home := (*h)[resource.ResourceID]
		switch {
		case resource.State == v1.ResourceRetired:
			home.Retired = true
		case resource.State == v1.ResourceCurrent && record.Position >= home.Position:
			home.Asset, home.Publisher, home.Position = record.Asset, record.Instance, record.Position
		}
		if record.Position >= home.Holders[record.Asset].Position {
			// Copies of the home share the map.
			holders := maps.Clone(home.Holders)
			if holders == nil {
				holders = map[v1.AssetID]resourceHolder{}
			}
			holders[record.Asset] = resourceHolder{Publisher: record.Instance, Position: record.Position}
			home.Holders = holders
		}
		if left, ok := home.Left[record.Asset]; ok && record.Position >= left.Position {
			home.Left = maps.Clone(home.Left)
			delete(home.Left, record.Asset)
		}
		if *h == nil {
			*h = resourceHomes{}
		}
		(*h)[resource.ResourceID] = home
	}
}

// noteVerified is note for a stored entry. One whose batch does not have its
// digest is not what the host accepted.
func (h *resourceHomes) noteVerified(record journalRecord) {
	if verified(record) {
		h.note(record)
	}
}

// noteLeft is note for an entry that was not replayed. Of one that is not what
// the host accepted, only the resource IDs are taken.
func (h *resourceHomes) noteLeft(record journalRecord) {
	if !verified(record) {
		named := make([]v1.Resource, 0, len(record.Batch.ResourceUpserts))
		for _, resource := range record.Batch.ResourceUpserts {
			named = append(named, v1.Resource{ResourceID: resource.ResourceID})
		}
		record.Batch.ResourceUpserts = named
	}
	h.note(record)
}

func verified(record journalRecord) bool {
	digest, err := record.Batch.ComputedDigest()
	return err == nil && digest == record.Batch.BatchDigest
}

// batchCursor names one accepted batch of a source in its home.
type batchCursor struct {
	publisherSource
	epoch      v1.SourceEpochID
	generation v1.Uint64
	sequence   v1.Uint64
}

// markRepeated marks the retries among the entries. The writer before the
// last-home index stored a retry without a mark, at the position the host had
// reached by then. The batch was published at the lowest position that an entry
// has it at, or before all of them if the cursor of the stored state has passed
// it. The kernel takes only an exact retry at a sequence it has accepted.
func (s *recoveryState) markRepeated(items []replayItem) {
	published := map[batchCursor]uint64{}
	cursorOf := func(record journalRecord) batchCursor {
		return batchCursor{sourceOfRecord(record), record.Batch.SourceEpochID, record.Batch.DriverGeneration, record.Batch.Sequence}
	}
	tail := map[v1.AssetID]bool{}
	for _, item := range items {
		if item.stored {
			continue
		}
		tail[item.record.Batch.AssetID] = true
		if !verified(item.record) {
			continue
		}
		cursor := cursorOf(item.record)
		if first, ok := published[cursor]; !ok || item.record.Position < first {
			published[cursor] = item.record.Position
		}
	}
	folded := map[v1.AssetID]v1.Snapshot{}
	if s != nil {
		for _, asset := range s.Assets {
			if tail[asset.Asset] {
				_, folded[asset.Asset], _ = asset.current()
			}
		}
	}
	for i := range items {
		record := &items[i].record
		if items[i].stored {
			continue
		}
		spec := SessionSpec{Source: record.Batch.SourceID, Epoch: record.Batch.SourceEpochID, Generation: record.Batch.DriverGeneration}
		sequence, err := strconv.ParseUint(string(record.Batch.Sequence), 10, 64)
		first, known := published[cursorOf(*record)]
		if err == nil && sequence <= cursorSequence(folded[record.Batch.AssetID], spec) || known && record.Position > first {
			record.Repeated = true
		}
	}
}

// noteUnreadable keeps who published the resources that the entries of a
// publisher name, when not all of them decode. An entry that decodes and has its
// digest counts as it is. Of another one only the resource IDs are taken: it cannot be verified,
// so it tells neither a last home nor a retirement.
func (h *resourceHomes) noteUnreadable(state *recoveryState, owner ownerBlob) {
	var raws []json.RawMessage
	if json.Unmarshal(owner.Records, &raws) != nil {
		return
	}
	var readable []replayItem
	for _, raw := range raws {
		var record journalRecord
		if json.Unmarshal(raw, &record) == nil {
			if record.Outcome == "accepted" && record.Applied {
				readable = append(readable, replayItem{owner: owner.Instance, record: record})
			}
			continue
		}
		var named struct {
			Asset    v1.AssetID `json:"asset"`
			Outcome  string     `json:"outcome"`
			Applied  bool       `json:"applied"`
			Position uint64     `json:"position"`
			Batch    struct {
				ResourceUpserts []struct {
					ResourceID v1.ResourceID `json:"resource_id"`
				} `json:"resource_upserts"`
			} `json:"batch"`
		}
		// A member of another type is left out, and the others are decoded.
		_ = json.Unmarshal(raw, &named)
		if named.Outcome != "accepted" && !named.Applied {
			continue
		}
		record = journalRecord{Asset: named.Asset, Instance: owner.Instance, Position: named.Position}
		for _, resource := range named.Batch.ResourceUpserts {
			if resource.ResourceID != "" {
				record.Batch.ResourceUpserts = append(record.Batch.ResourceUpserts, v1.Resource{ResourceID: resource.ResourceID})
			}
		}
		h.note(record)
	}
	state.markRepeated(readable)
	for _, item := range readable {
		h.noteLeft(item.record)
	}
}

// reserve adds the resources that only entries a restore refused have. Of a
// resource that the restored entries or the stored state name, such an entry
// tells only that its publisher can hold it in that home. A later publication
// there shows that it no longer did.
func (h *resourceHomes) reserve(refused resourceHomes) {
	for id, home := range refused {
		if known, ok := (*h)[id]; ok {
			for asset, holder := range home.Holders {
				held, published := known.Holders[asset]
				if published && (held.Publisher == holder.Publisher || held.Position >= holder.Position) {
					continue
				}
				known.Left = maps.Clone(known.Left)
				if known.Left == nil {
					known.Left = map[v1.AssetID]resourceHolder{}
				}
				known.Left[asset] = holder
			}
			(*h)[id] = known
			continue
		}
		if *h == nil {
			*h = resourceHomes{}
		}
		(*h)[id] = home
	}
}

func (s *recoveryState) storedHomes() resourceHomes {
	if s == nil {
		return nil
	}
	return s.Homes
}

// reservedHomes are the stored last homes, completed from the assets: a state
// can have resources from before it had the index. The assets tell who holds a
// resource and that it is retired. They do not tell its last home, so such a
// resource has no successor until a source makes it current again.
func (s *recoveryState) reservedHomes() resourceHomes {
	homes := maps.Clone(s.storedHomes())
	if s == nil {
		return homes
	}
	for _, asset := range s.Assets {
		holders, retired := asset.holders()
		for id, holder := range holders {
			home := homes[id]
			if _, known := home.Holders[asset.Asset]; !known && holder.Publisher != "" {
				home.Holders = maps.Clone(home.Holders)
				if home.Holders == nil {
					home.Holders = map[v1.AssetID]resourceHolder{}
				}
				home.Holders[asset.Asset] = holder
			}
			home.Retired = home.Retired || retired[id]
			if homes == nil {
				homes = resourceHomes{}
			}
			homes[id] = home
		}
	}
	return homes
}

// holders names who published each resource of the asset, and those that are
// retired. A host-owned resource has a recorded owner. Any other one has the
// driver that brought it, the latest one of several. Of a state that cannot be
// read, only what each publisher brought is known, and of a publisher without
// that, nothing.
func (a *assetRecovery) holders() (map[v1.ResourceID]resourceHolder, map[v1.ResourceID]bool) {
	brought, drivers := map[v1.ResourceID]resourceHolder{}, map[v1.ResourceID]resourceHolder{}
	for _, owner := range sortedKeys(a.Published) {
		published := a.Published[owner]
		if published == nil {
			continue
		}
		for _, id := range published.Resources {
			holder := resourceHolder{Publisher: owner, Position: published.Position}
			if holder.Position >= brought[id].Position {
				brought[id] = holder
			}
			if !ownedPublisher(owner) && holder.Position >= drivers[id].Position {
				drivers[id] = holder
			}
		}
	}
	stored, current, ok := a.current()
	if !ok {
		return brought, nil
	}
	holders, retired := map[v1.ResourceID]resourceHolder{}, map[v1.ResourceID]bool{}
	for _, resource := range current.Resources {
		id := resource.ResourceID
		holder := drivers[id]
		if source := stored.OwnedRecords["resource:"+string(id)]; source != "" {
			owner := life.InstanceID(ownedPublisherPrefix + string(source))
			holder = resourceHolder{Publisher: owner}
			if published := a.Published[owner]; published != nil {
				holder.Position = published.Position
			}
		}
		holders[id], retired[id] = holder, resource.State == v1.ResourceRetired
	}
	return holders, retired
}

// current decodes the stored state and its current snapshot. It reports false
// when there is none that can be read.
func (a *assetRecovery) current() (stored replayedState, current v1.Snapshot, ok bool) {
	if json.Unmarshal(a.State, &stored) != nil || stored.Current == nil {
		return stored, current, false
	}
	current, err := stored.snapshot(*stored.Current)
	return stored, current, err == nil
}

// lastHome is the zero home while the host has not restored every accepted
// entry. One it left out can have the resource current in another home, and a
// later publication here does not settle that.
func (r *Recovery) lastHome(id v1.ResourceID) resourceHome {
	if r == nil {
		return resourceHome{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.incomplete {
		return resourceHome{}
	}
	return r.homes[id]
}

// recordedHome is what the readable entries tell about the resource, also when
// the restore was incomplete. It can name an earlier home than the last one, but
// a retirement it has is final.
func (r *Recovery) recordedHome(id v1.ResourceID) resourceHome {
	if r == nil {
		return resourceHome{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.homes[id]
}

// commitSuccession takes a direct publication that writes a resource of another
// source through the related commit, which is durable before it is visible. It
// keeps the rules of a direct publication between homes, and prepares the batch
// once, at its publication time. It reports false for any other batch. The
// caller holds seqMu.
func (r *Recovery) commitSuccession(ctx context.Context, session *Session, batch v1.PublicationBatch) (bool, error) {
	s := r.svc
	s.mu.Lock()
	restored, err := s.succeededResources(batch, s.heldLocked(batch.AssetID).snapshot())
	if err == nil && len(restored) == 0 {
		s.mu.Unlock()
		return false, nil
	}
	// prepareOwnedMember refuses again, in its own order, what was refused here.
	mono, err := s.liveMono()
	var member ownedCommitMember
	if err == nil {
		member, err = s.prepareOwnedMember(session, batch, mono, livePublication)
	}
	if err == nil {
		err = s.checkOtherHomes(batch)
	}
	s.mu.Unlock()
	if err != nil {
		return true, err
	}
	return true, r.storeOwned(ctx, &OwnedCommit{}, []ownedCommitMember{member}, mono)
}

// succeededResources are the withdrawn resources of the home that the batch
// restores although another host-owned source is their recorded owner. The
// accepted state alone decides whether that owner released them and whether
// they are the same subject. Any other upsert of a foreign resource is refused,
// and so is a native origin that is not on a binding of the successor, which
// the kernel would report as a dangling reference. A resource with a publisher
// that failed to restore is refused in every home, except to its recorded owner
// there: the snapshot can lack it, and nothing tells that the publisher released
// it. That includes a resource that was never current. A resource that any home
// has retired is current again for no source, its recorded owner included, also
// when no snapshot has the retirement. The caller holds the service lock.
func (s *Service) succeededResources(batch v1.PublicationBatch, before v1.Snapshot) (map[string]v1.Resource, error) {
	restored := map[string]v1.Resource{}
	for _, next := range batch.ResourceUpserts {
		key := "resource:" + string(next.ResourceID)
		owner := s.ownedRecords[batch.AssetID][key]
		recorded := s.recovery.recordedHome(next.ResourceID)
		if next.State == v1.ResourceCurrent && recorded.Retired || owner != batch.SourceID && s.failedPublisher(recorded) {
			return nil, ownedCollision()
		}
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
		if next.Anchor.Basis != v1.AnchorOperatorSlot && !onOwnBinding(next.Origin, batch, before) {
			return nil, unidentifiedSuccessor()
		}
		restored[key] = next
	}
	return restored, nil
}

// failedPublisher reports that the last publisher of the resource, or its holder
// in any home, failed to restore. The caller holds the service lock.
func (s *Service) failedPublisher(home resourceHome) bool {
	if s.failed[home.Publisher] {
		return true
	}
	for _, holders := range []map[v1.AssetID]resourceHolder{home.Holders, home.Left} {
		for _, holder := range holders {
			if s.failed[holder.Publisher] {
				return true
			}
		}
	}
	return false
}

// onOwnBinding reports that the origin names a binding the batch's source has
// current once the batch is applied.
func onOwnBinding(origin v1.OriginRef, batch v1.PublicationBatch, before v1.Snapshot) bool {
	if origin.BindingID == nil {
		return false
	}
	for _, bindings := range [][]v1.NativeBinding{batch.BindingUpserts, before.Bindings} {
		at := slices.IndexFunc(bindings, func(b v1.NativeBinding) bool { return b.BindingID == *origin.BindingID })
		if at >= 0 {
			return bindings[at].SourceID == batch.SourceID && bindings[at].State == v1.BindingCurrent
		}
	}
	return false
}

func unidentifiedSuccessor() error {
	return &v1.Error{ID: v1.IdentityNotQualified, Detail: "host publication successor does not identify the resource"}
}

// releasedResource reports that the recorded owner has withdrawn from the home,
// and that the home is the last one of the resource.
// The placement checks refuse a resource that another home has current.
func (s *Service) releasedResource(id v1.ResourceID, before v1.Snapshot, owner v1.SourceID) bool {
	publisher := life.InstanceID(ownedPublisherPrefix + string(owner))
	last := s.recovery.lastHome(id)
	if last.Asset != before.AssetID || last.Publisher != publisher {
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
			return unidentifiedSuccessor()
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
