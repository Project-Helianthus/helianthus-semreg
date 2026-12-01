package identity

import (
	"fmt"
	"slices"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// ManagedNode resolves an exact existing key (including an installed transport
// link) or records a new, instance-scoped node. The host supplies its checkpoint
// writer. A new node is visible only after that write succeeds.
func (l *Ledger) ManagedNode(bridge driver.BridgeID, key driver.NodeKey, persist func([]byte) error) (driver.NodeRef, error) {
	if err := bridge.Validate(); err != nil {
		return driver.NodeRef{}, err
	}
	if err := key.Validate(); err != nil {
		return driver.NodeRef{}, fmt.Errorf("%w: %w", ErrIncompleteKey, err)
	}
	if l.allocator.catalog == nil {
		return driver.NodeRef{}, ErrNoCatalog
	}
	if entry, listed := l.allocator.catalog.CoreEntry(key.Kind); listed && entry.ResourceKind != nil && !entry.ResourceKind.InstallationRoot {
		basis := v1.AnchorOperatorSlot
		if key.Anchor.Key != "" {
			basis = v1.AnchorNativeIdentity
		}
		if err := anchorShape(entry.ResourceKind.AnchorClass, basis, AnchorKey{Parent: key.Anchor.Parent, Slot: key.Anchor.Slot}); err != nil {
			return driver.NodeRef{}, err
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if key.Anchor.Parent != "" {
		parent := driver.NodeRef{Bridge: bridge, ID: key.Anchor.Parent}
		if err := ownedInScope(l.nodes[parent], key); err != nil {
			return driver.NodeRef{}, fmt.Errorf("identity: anchor parent: %w", err)
		}
	}
	ref := driver.NodeRef{Bridge: bridge, ID: pathNodeID(key)}
	var held driver.NodeRef
	for existing, keys := range l.nodes {
		if existing.Bridge != bridge || !slices.Contains(keys, key) {
			continue
		}
		if err := ownedInScope(keys, key); err != nil {
			return driver.NodeRef{}, err
		}
		if held != (driver.NodeRef{}) {
			return driver.NodeRef{}, ErrStoreConflict
		}
		held = existing
	}
	if held != (driver.NodeRef{}) {
		if held != ref {
			// A legacy reference remains subject to recorded supersession.
			entry, found, err := l.allocator.store.Lookup(legacyAnchorKey(key))
			if err != nil {
				return driver.NodeRef{}, fmt.Errorf("%w: %w", ErrStore, err)
			}
			if !found || entry.Resource != held.ID {
				return driver.NodeRef{}, ErrStoreConflict
			}
			if entry.Superseded {
				return driver.NodeRef{}, ErrAnchorSuperseded
			}
		}
		l.allocator.know(held.ID, key.Kind)
		return held, nil
	}

	if l.present(ref) {
		return driver.NodeRef{}, ErrStoreConflict
	}
	l.addKey(ref, key)
	data, err := l.exportLocked()
	if err == nil {
		err = persist(data)
	}
	if err != nil {
		delete(l.nodes, ref)
		return driver.NodeRef{}, fmt.Errorf("%w: %w", ErrStore, err)
	}
	l.allocator.know(ref.ID, key.Kind)
	return ref, nil
}

func ownedInScope(keys []driver.NodeKey, key driver.NodeKey) error {
	if len(keys) == 0 {
		return ErrUnknownMember
	}
	for _, owner := range keys {
		if owner.Installation != key.Installation || owner.Driver != key.Driver || owner.Instance != key.Instance {
			return ErrNotOwner
		}
	}
	return nil
}
