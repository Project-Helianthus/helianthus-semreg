// Package capturescope shares retained source results within one native capture.
package capturescope

import (
	"context"
	"sync"
)

type contextKey struct{}

// A nonzero size gives every wrapper a distinct pointer, even for the same source.
type sourceID struct{ _ byte }

type owner struct {
	driver     string
	instance   string
	generation uint64
}

type sourceKey struct {
	owner
	source *sourceID
}

type scope struct {
	mu      sync.Mutex
	entries map[sourceKey]any
}

type readerScope struct {
	*scope
	owner
}

// Open returns a context factory for the capture's member readers and a
// function that ends the scope. A reader context overrides any enclosing scope.
func Open(parent context.Context) (func(driver, instance string, generation uint64) context.Context, func()) {
	s := &scope{entries: make(map[sourceKey]any)}
	return func(driver, instance string, generation uint64) context.Context {
			return context.WithValue(parent, contextKey{}, readerScope{s, owner{driver, instance, generation}})
		}, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.entries = nil
		}
}

// Outside masks a reader scope when a caller enters an operation outside the
// native observation loop, such as a live read.
func Outside(ctx context.Context) context.Context {
	if active, _ := ctx.Value(contextKey{}).(readerScope); active.scope != nil {
		return context.WithValue(ctx, contextKey{}, readerScope{})
	}
	return ctx
}

type entry[T any] struct {
	done     chan struct{}
	returned bool
	value    T
	err      error
}

// Wrap shares the source's returned value and error in the scope carried by ctx.
func Wrap[T any](source func(context.Context) (T, error)) func(context.Context) (T, error) {
	id := new(sourceID)
	return func(ctx context.Context) (T, error) {
		s, _ := ctx.Value(contextKey{}).(readerScope)
		if s.scope == nil {
			return source(ctx)
		}
		key := sourceKey{owner: s.owner, source: id}
		for {
			s.mu.Lock()
			if s.entries == nil {
				s.mu.Unlock()
				return source(ctx)
			}
			if cached, ok := s.entries[key]; ok {
				s.mu.Unlock()
				pending := cached.(*entry[T])
				<-pending.done
				if pending.returned {
					return pending.value, pending.err
				}
				continue
			}
			pending := &entry[T]{done: make(chan struct{})}
			s.entries[key] = pending
			s.mu.Unlock()

			defer func() {
				// A callback that exits without returning leaves no result to share.
				if !pending.returned {
					s.mu.Lock()
					delete(s.entries, key)
					s.mu.Unlock()
				}
				close(pending.done)
			}()
			pending.err = ctx.Err()
			if pending.err == nil {
				pending.value, pending.err = source(ctx)
			}
			pending.returned = true
			return pending.value, pending.err
		}
	}
}
