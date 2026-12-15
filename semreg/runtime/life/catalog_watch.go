package life

import (
	"sync"
	"sync/atomic"
	"time"
)

type catalogPublication struct {
	*Catalog
	changed chan struct{}
	entries map[InstanceID]catalogEntry
}

type catalogEntry struct {
	index   int
	changed chan struct{}
}

func (p *catalogPublication) instance(id InstanceID) (DriverStatus, chan struct{}, bool) {
	if p != nil {
		if entry, ok := p.entries[id]; ok {
			return p.Drivers[entry.index], entry.changed, true
		}
	}
	return DriverStatus{}, nil, false
}

// catalogCache publishes the view and its signals together. The mutex only
// serializes signal replacement with shutdown. Readers load one immutable
// publication without taking a lock.
type catalogCache struct {
	mu      sync.Mutex
	closed  bool
	current atomic.Pointer[catalogPublication]
}

func (c *catalogCache) Load() *catalogPublication { return c.current.Load() }

func (c *catalogCache) Store(view *Catalog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.storeLocked(view)
}

func (c *catalogCache) storeLocked(view *Catalog) {
	prior := c.Load()
	next := &catalogPublication{Catalog: view, entries: make(map[InstanceID]catalogEntry, len(view.Drivers))}
	if !c.closed {
		next.changed = make(chan struct{})
	}
	for i, status := range view.Drivers {
		entry := catalogEntry{index: i}
		if !c.closed {
			// An unrelated publication must leave this instance's watcher
			// subscribed, even when the catalog revision advances.
			if old, signal, ok := prior.instance(status.InstanceID); ok && sameState(old, status) {
				entry.changed = signal
			} else {
				entry.changed = make(chan struct{})
			}
		}
		next.entries[status.InstanceID] = entry
	}
	c.current.Store(next)
	if prior != nil && prior.changed != nil {
		close(prior.changed)
		for id, entry := range prior.entries {
			if entry.changed != next.entries[id].changed {
				close(entry.changed)
			}
		}
	}
}

func (c *catalogCache) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if prior := c.Load(); prior != nil && prior.changed != nil {
		c.storeLocked(prior.Catalog)
	}
}

// sameState compares two statuses of one instance except for the catalog
// revision, which may advance for an unrelated instance.
func sameState(a, b Status) bool {
	sameSchedule := a.NextAttemptUTC.Equal(b.NextAttemptUTC)
	a.NextAttemptUTC, b.NextAttemptUTC = time.Time{}, time.Time{}
	a.Revision, b.Revision = 0, 0
	return sameSchedule && a == b
}

// WatchLifecycleCatalog returns a detached catalog and a signal closed after
// the next publication or at shutdown. Rereading can observe several changes
// together. After shutdown the signal is nil.
func (s *Service) WatchLifecycleCatalog() (Catalog, <-chan struct{}) {
	view := s.view.Load()
	if view == nil {
		return Catalog{}, nil
	}
	out := *view.Catalog
	out.Drivers = append([]DriverStatus(nil), view.Drivers...)
	return out, view.changed
}
