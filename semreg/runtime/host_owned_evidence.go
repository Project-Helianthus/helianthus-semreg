package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// A publisher whose entries cannot be read is unavailable, and so is a host-owned
// one whose entries a restore cannot replay.
// That is no withdrawal: what the file has of it stays there, beside the state
// the host goes on with, and comes back once its entries can be replayed.

// keptCheckpoint is an asset as it was before its Owners were taken out, with
// what the other publishers have published since. Stopped is set once one of
// those publications does not fit beside the owners. The checkpoint then stays
// as it is, and the owners do not come back by themselves.
type keptCheckpoint struct {
	Owners  []life.InstanceID `json:"owners"`
	Asset   *assetRecovery    `json:"asset"`
	Stopped bool              `json:"stopped,omitempty"`
}

// keeping is the kept checkpoint that still follows the asset.
func (a *assetRecovery) keeping() *keptCheckpoint {
	if n := len(a.Kept); n != 0 && !a.Kept[n-1].Stopped {
		return a.Kept[n-1]
	}
	return nil
}

func (s *recoveryState) keeps() bool {
	return s != nil && slices.ContainsFunc(s.Assets, func(a *assetRecovery) bool { return a.keeping() != nil })
}

// entryKey names one accepted entry, also after it was stored again.
type entryKey struct {
	instance life.InstanceID
	asset    v1.AssetID
	position uint64
	digest   v1.Digest
}

func entryOf(record journalRecord) entryKey {
	return entryKey{record.Instance, record.Asset, record.Position, record.Batch.BatchDigest}
}

// holdBack keeps an entry that was not replayed beside the state.
func (a *assetRecovery) holdBack(record journalRecord) {
	if !slices.ContainsFunc(a.LeftOut, func(held journalRecord) bool { return entryOf(held) == entryOf(record) }) {
		a.LeftOut = append(a.LeftOut, record)
	}
}

// noteWaiting stores which publishers are unavailable, or have entries
// held back. It reports whether that changed.
func (env *diskEnv) noteWaiting(unavailable map[life.InstanceID]bool) bool {
	waiting := map[life.InstanceID]bool{}
	for owner := range unavailable {
		waiting[owner] = true
	}
	if env.State != nil {
		for _, asset := range env.State.Assets {
			for _, record := range asset.LeftOut {
				waiting[record.Instance] = true
			}
		}
	}
	if env.State == nil && len(waiting) == 0 || env.State != nil && slices.Equal(env.State.Waiting, sortedKeys(waiting)) {
		return false
	}
	if env.State == nil {
		env.State = &recoveryState{}
	}
	env.State.Waiting = sortedKeys(waiting)
	return true
}

func (a *assetRecovery) holdsBack(owner life.InstanceID) bool {
	return slices.ContainsFunc(a.LeftOut, func(record journalRecord) bool { return record.Instance == owner })
}

// returnLeftOut puts the entries held back into the tail again, except those
// that stay. It reports whether there were any.
func (env *diskEnv) returnLeftOut(stay func(journalRecord) bool) (returned bool, err error) {
	if env.State == nil {
		return returned, nil
	}
	for _, asset := range env.State.Assets {
		var held []journalRecord
		for _, record := range asset.LeftOut {
			if stay(record) {
				held = append(held, record)
				continue
			}
			if err := env.putBack(record); err != nil {
				return false, err
			}
			returned = true
		}
		asset.LeftOut = held
	}
	return returned, nil
}

// putBack adds the entry to those of its publisher, unless they have it. The
// entries of that publisher can be read.
func (env *diskEnv) putBack(record journalRecord) error {
	at, found := slices.BinarySearchFunc(env.Owners, record.Instance, func(owner ownerBlob, id life.InstanceID) int {
		return strings.Compare(string(owner.Instance), string(id))
	})
	var records []journalRecord
	if found {
		var err error
		if records, err = decodeJournal(env.Owners[at].Records); err != nil {
			return err
		}
	} else {
		env.Owners = slices.Insert(env.Owners, at, ownerBlob{Instance: record.Instance})
	}
	if slices.ContainsFunc(records, func(have journalRecord) bool { return entryOf(have) == entryOf(record) }) {
		return nil
	}
	raw, err := json.Marshal(append(records, record))
	env.Owners[at].Records = raw
	return err
}

// takeOut withdraws publishers from the asset. One that is lost has not
// withdrawn, so the asset is kept as it was with it.
func (r *Recovery) takeOut(asset *assetRecovery, moved, lost []life.InstanceID) error {
	if err := r.withdraw(asset, moved); err != nil {
		return err
	}
	if kept := asset.keeping(); kept != nil && r.withdraw(kept.Asset, moved) != nil {
		kept.Stopped = true
	}
	if len(lost) == 0 {
		return nil
	}
	before, err := cloneValue(*asset)
	if err != nil {
		return err
	}
	if err := r.withdraw(asset, lost); err != nil {
		return err
	}
	if kept := asset.keeping(); kept != nil {
		for _, owner := range lost {
			kept.Owners = addOnce(kept.Owners, owner)
		}
		return nil
	}
	before.Kept, before.LeftOut = nil, nil
	asset.Kept = append(asset.Kept, &keptCheckpoint{Owners: lost, Asset: &before})
	return nil
}

// followed is the kept checkpoint with one more entry of another publisher. It
// is nil when the entry does not fit there, although the asset itself took it.
func (r *Recovery) followed(ctx context.Context, kept *assetRecovery, record journalRecord, refused bool) *assetRecovery {
	next, err := cloneValue(*kept)
	if err != nil {
		return nil
	}
	next.Withdrawn = true // The entry was stamped without the owners.
	also, err := r.foldAsset(ctx, &next, record)
	if err != nil || also && !refused {
		return nil
	}
	return &next
}

// followKept tries the healthy entries with the kept publishers present. If
// they conflict, keep the blocked publishers' evidence at the original
// checkpoint and continue following with publishers that fit independently.
func (r *Recovery) followKept(asset *assetRecovery, follow func(*assetRecovery) *assetRecovery) (*keptCheckpoint, *assetRecovery) {
	kept := asset.keeping()
	if kept == nil {
		return nil, nil
	}
	if next := follow(kept.Asset); next != nil {
		return kept, next
	}
	blocked := kept.Owners
	var active *keptCheckpoint
	var next *assetRecovery
	for _, owner := range kept.Owners {
		excluded := slices.DeleteFunc(slices.Clone(blocked), func(id life.InstanceID) bool { return id == owner })
		if len(excluded) == 0 {
			continue // The full checkpoint already failed.
		}
		trial, err := cloneValue(*kept.Asset)
		if err != nil || r.withdraw(&trial, excluded) != nil {
			continue
		}
		if followed := follow(&trial); followed != nil {
			if active == nil {
				active = &keptCheckpoint{}
			}
			active.Owners = append(active.Owners, owner)
			active.Asset, next, blocked = &trial, followed, excluded
		}
	}
	kept.Owners, kept.Stopped = blocked, true
	if active != nil {
		asset.Kept = append(asset.Kept, active)
	}
	return active, next
}

// checkKept checks the checkpoints against the entries still in the tail.
// Those entries are folded later, so only a split of a checkpoint is stored.
func (r *Recovery) checkKept(ctx context.Context, state *recoveryState, live []*tailEntry) {
	for _, asset := range state.Assets {
		r.followKept(asset, func(trial *assetRecovery) *assetRecovery {
			for _, entry := range live {
				if entry.gone || entry.record.Asset != asset.Asset || r.svc.failedInstance(entry.record.Instance) {
					continue
				}
				if trial = r.followed(ctx, trial, entry.record, false); trial == nil {
					return nil
				}
			}
			return trial
		})
	}
}

func (s *Service) failedInstance(id life.InstanceID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed[id]
}

// returnKept puts each asset back to its kept checkpoint as far as the owners
// are available again. It reports whether any asset changed.
func (r *Recovery) returnKept(state *recoveryState, unavailable map[life.InstanceID]bool) bool {
	if state == nil {
		return false
	}
	returned := false
	for _, asset := range state.Assets {
		kept := asset.keeping()
		if kept == nil {
			continue
		}
		var out []life.InstanceID
		for _, owner := range kept.Owners {
			if unavailable[owner] {
				out = append(out, owner)
			}
		}
		if len(out) == len(kept.Owners) {
			continue
		}
		next, err := cloneValue(*kept.Asset)
		if err != nil || r.withdraw(&next, out) != nil {
			continue
		}
		next.Withdrawn, next.LeftOut = true, asset.LeftOut
		next.Kept = asset.Kept[:len(asset.Kept)-1]
		if len(out) != 0 {
			next.Kept = append(slices.Clone(next.Kept), &keptCheckpoint{Owners: out, Asset: kept.Asset})
		}
		*asset, returned = next, true
	}
	return returned
}

var errStaysOut = errors.New("runtime: other publications took the place of a publisher that was unavailable")

// waitingOwners sorts the publishers that were unavailable and whose entries can
// be read now. One stays out if a later publication does not fit beside its
// checkpoint, or if another home has taken a resource of it since. The others
// come back. What the plan has a publisher no longer publish on decides nothing.
func (r *Recovery) waitingOwners(ctx context.Context, env *diskEnv, unreadable map[life.InstanceID]bool) (back, out map[life.InstanceID]bool) {
	out, waiting := map[life.InstanceID]bool{}, map[life.InstanceID]bool{}
	if env.State == nil {
		return waiting, out
	}
	for _, owner := range env.State.Waiting {
		waiting[owner] = true
	}
	for _, asset := range env.State.Assets {
		for _, kept := range asset.Kept {
			for _, owner := range kept.Owners {
				if r.plannedElsewhere(owner, asset.Asset) {
					continue
				}
				if _, _, ok := kept.Asset.current(); kept.Stopped || !ok && len(kept.Asset.State) != 0 {
					out[owner] = true
				}
			}
		}
	}
	maps.DeleteFunc(out, func(owner life.InstanceID, _ bool) bool { return unreadable[owner] })
	maps.DeleteFunc(waiting, func(owner life.InstanceID, _ bool) bool { return unreadable[owner] || out[owner] })
	if len(waiting) == 0 {
		return waiting, out
	}
	taken := r.placed(env, func(owner life.InstanceID) bool { return !waiting[owner] && !unreadable[owner] && !out[owner] })
	for _, owner := range sortedKeys(waiting) {
		own := r.placed(env, func(id life.InstanceID) bool { return id == owner })
		if own.conflicts(taken) {
			out[owner] = true
			continue
		}
		maps.Copy(taken, own)
	}
	for {
		maps.DeleteFunc(waiting, func(owner life.InstanceID, _ bool) bool { return out[owner] })
		refused := r.refusedDrivers(ctx, env, waiting, unreadable, out)
		if len(refused) == 0 {
			return waiting, out
		}
		maps.Copy(out, refused)
	}
}

// refusedDrivers are the managed drivers among those that come back with an
// entry that does not fit beside what the others have published. A driver that
// fails in the replay itself hides its asset, with what the others have there.
func (r *Recovery) refusedDrivers(ctx context.Context, env *diskEnv, back, unreadable, out map[life.InstanceID]bool) map[life.InstanceID]bool {
	drivers := map[life.InstanceID]bool{}
	for owner := range back {
		if !ownedPublisher(owner) {
			drivers[owner] = true
		}
	}
	if len(drivers) == 0 {
		return nil
	}
	trial, err := cloneValue(*env)
	if err == nil {
		_, err = trial.returnLeftOut(func(record journalRecord) bool { return !back[record.Instance] })
	}
	if err != nil {
		return drivers
	}
	stay := maps.Clone(unreadable)
	maps.Copy(stay, out)
	r.returnKept(trial.State, stay)
	var items []replayItem
	touched := map[v1.AssetID]bool{}
	entries, _ := readTail(trial)
	for _, entry := range entries {
		record, owner := entry.record, trial.Owners[entry.owner].Instance
		if record.Outcome != "accepted" || !record.Applied || stay[owner] || !record.Delegated && r.plannedElsewhere(owner, record.Asset) {
			continue
		}
		items = append(items, replayItem{owner: owner, record: record})
		touched[record.Asset] = touched[record.Asset] || drivers[owner]
	}
	orderReplay(items, back)
	r.seqMu.Lock()
	defer r.seqMu.Unlock()
	refused := map[life.InstanceID]bool{}
	for _, item := range items {
		if !touched[item.record.Asset] {
			continue
		}
		asset := trial.State.asset(item.record)
		asset.Withdrawn = true
		if failed, err := r.foldAsset(ctx, asset, item.record); drivers[item.owner] && !item.record.Delegated && (failed || err != nil) {
			refused[item.owner] = true
		}
	}
	return refused
}

// plannedElsewhere reports that the plan has the publisher on another asset.
func (r *Recovery) plannedElsewhere(owner life.InstanceID, asset v1.AssetID) bool {
	current, planned := r.assets[owner]
	return planned && current != asset
}

// dropMoved ends the claim of publishers that have moved on the checkpoints
// that no longer follow the asset. It reports whether there was one.
func (a *assetRecovery) dropMoved(moved func(life.InstanceID) bool) bool {
	dropped := false
	for _, kept := range a.Kept {
		if kept.Stopped {
			before := len(kept.Owners)
			kept.Owners = slices.DeleteFunc(kept.Owners, moved)
			dropped = dropped || len(kept.Owners) != before
		}
	}
	a.Kept = slices.DeleteFunc(a.Kept, func(kept *keptCheckpoint) bool { return len(kept.Owners) == 0 })
	return dropped
}

// orderReplay sorts the entries as they are replayed: by position, with those of
// the publishers that come back after the others. An observation that followed
// such an entry on its asset can be of what that entry brought, and follows it.
func orderReplay(items []replayItem, back map[life.InstanceID]bool) {
	first := map[v1.AssetID]uint64{}
	for _, item := range items {
		if at, ok := first[item.record.Asset]; back[item.owner] && !item.record.Delegated && (!ok || item.record.Position < at) {
			first[item.record.Asset] = item.record.Position
		}
	}
	late := func(item replayItem) bool {
		at, ok := first[item.record.Asset]
		return back[item.owner] || item.record.Delegated && ok && item.record.Position > at
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if late(a) != late(b) {
			return late(b)
		}
		return journalBefore(a.record, b.record)
	})
}

func journalBefore(a, b journalRecord) bool {
	if a.ReplayOrder != b.ReplayOrder {
		return b.ReplayOrder == 0 || a.ReplayOrder != 0 && a.ReplayOrder < b.ReplayOrder
	}
	if a.Position != b.Position {
		return a.Position < b.Position
	}
	return a.Seq < b.Seq
}

// highWater is the highest commit position the file tells of an accepted entry.
// A file from before it was stored tells those of the entries that have one,
// also of an entry that cannot be read otherwise.
func (env *diskEnv) highWater() uint64 {
	position := env.Position
	for _, owner := range env.Owners {
		var entries []struct {
			Position uint64 `json:"position"`
		}
		// A member of another type is left out, and the others are decoded.
		_ = json.Unmarshal(owner.Records, &entries)
		for _, entry := range entries {
			position = max(position, entry.Position)
		}
	}
	return position
}

type resourcePlace struct {
	resource v1.ResourceID
	asset    v1.AssetID
}

type resourcePlaces map[resourcePlace]bool

func (p resourcePlaces) conflicts(taken resourcePlaces) bool {
	for own := range p {
		for other := range taken {
			if own.resource == other.resource && own.asset != other.asset {
				return true
			}
		}
	}
	return false
}

// placed are the resources that the stored state and the readable entries of
// some publishers leave in a home, other than withdrawn. A resource whose
// publisher is not known has the empty one. The entries count in the order of
// the replay, and as there, a retry of an accepted batch places nothing.
func (r *Recovery) placed(env *diskEnv, by func(life.InstanceID) bool) resourcePlaces {
	places := resourcePlaces{}
	var items []replayItem
	// The cursors of an unavailable publisher are in the kept checkpoint.
	var checkpoints recoveryState
	for _, asset := range env.State.Assets {
		for _, record := range asset.LeftOut {
			items = append(items, replayItem{owner: record.Instance, record: record})
		}
		add := func(from *assetRecovery, has func(life.InstanceID) bool) {
			_, current, ok := from.current()
			if !ok {
				return
			}
			holders, _ := from.holders()
			for _, resource := range current.Resources {
				owner := holders[resource.ResourceID].Publisher
				if resource.State != v1.ResourceWithdrawn && has(owner) && !r.plannedElsewhere(owner, asset.Asset) {
					places[resourcePlace{resource.ResourceID, asset.Asset}] = true
				}
			}
		}
		add(asset, by)
		if kept := asset.keeping(); kept != nil {
			checkpoints.Assets = append(checkpoints.Assets, kept.Asset)
			add(kept.Asset, func(owner life.InstanceID) bool { return by(owner) && slices.Contains(kept.Owners, owner) })
		}
	}
	entries, _ := readTail(*env)
	for _, entry := range entries {
		if entry.record.Outcome == "accepted" && entry.record.Applied {
			items = append(items, replayItem{owner: env.Owners[entry.owner].Instance, record: entry.record})
		}
	}
	env.State.markRepeated(items)
	checkpoints.markRepeated(items)
	orderReplay(items, nil)
	for _, item := range items {
		record := item.record
		if record.Repeated || !by(item.owner) || r.plannedElsewhere(record.Instance, record.Asset) {
			continue
		}
		if record.Outcome != "accepted" || !record.Applied || record.Asset != record.Batch.AssetID || !verified(record) {
			continue
		}
		for _, resource := range record.Batch.ResourceUpserts {
			place := resourcePlace{resource.ResourceID, record.Asset}
			if delete(places, place); resource.State != v1.ResourceWithdrawn {
				places[place] = true
			}
		}
	}
	return places
}
