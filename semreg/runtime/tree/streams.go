package tree

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/internal/capturescope"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// StreamRef is the key of an event stream.
type StreamRef = Ref

type streamRecord struct {
	key        Key
	spec       driver.MethodSpec
	produce    driver.NativeStream
	namespace  driver.NamespaceID
	instance   InstanceRef
	generation uint64
	withdrawn  bool
}

// Stream registers a native event stream on a node.
func (b *InstanceRegistry) Stream(ref driver.NodeRef, spec driver.MethodSpec, produce driver.NativeStream) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	if produce == nil {
		return errors.New("stream is required")
	}
	b.r.mu.Lock()
	defer b.r.mu.Unlock()
	if err := b.live(); err != nil {
		return err
	}
	node, err := b.resolve(ref)
	if err != nil {
		return err
	}
	segment, err := NativeSegment(b.ns, spec.Local)
	if err != nil {
		return err
	}
	key := Key{Node: node, Facet: KeywordStreams, Domain: KeywordNative, Segment: segment}
	if held, ok := b.r.streams[key.String()]; ok && !(held.withdrawn && held.generation < b.generation) {
		return fmt.Errorf("%w: %s", ErrDuplicate, key.String())
	}
	b.r.streams[key.String()] = &streamRecord{key: key, spec: spec, produce: produce, namespace: b.ns, instance: b.instance, generation: b.generation}
	b.r.record(ChangeStream, key.String())
	close(b.r.streamed)
	b.r.streamed = make(chan struct{})
	return nil
}

func (r *Registry) stream(key string) (streamRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.streams[key]
	if !ok {
		return streamRecord{}, false
	}
	return *s, true
}

// streamRun is one driver callback in progress, for one subscription and one
// generation. The registry sets its instance and generation when it admits it.
type streamRun struct {
	instance   InstanceRef
	generation uint64
	ctx        context.Context
	cancel     context.CancelFunc

	mu    sync.Mutex
	ended bool
}

// startStream admits the run for the key's live registration, unless that is the
// generation the subscription already ran. Admission and Fence share the
// registry's lock, so a fence either precedes the run or ends it. With nothing
// to run, the returned channel closes at the next stream registration.
func (r *Registry) startStream(key string, run *streamRun, previous *uint64) (driver.NativeStream, <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.streams[key]
	if !ok || s.withdrawn || previous != nil && s.generation == *previous {
		return nil, r.streamed
	}
	run.instance, run.generation = s.instance, s.generation
	r.running[run] = struct{}{}
	return s.produce, nil
}

func (r *Registry) endStream(run *streamRun) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, run)
}

// eventQueue holds the events the subscriber has not taken yet. It keeps every
// event and has no size of its own.
type eventQueue struct {
	mu     sync.Mutex
	events [][]byte
	ready  chan struct{}
}

func (q *eventQueue) push(event []byte) {
	q.mu.Lock()
	q.events = append(q.events, event)
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

func (q *eventQueue) take() [][]byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	events := q.events
	q.events = nil
	return events
}

// Subscribe delivers the events of a native stream, each with its unchanged
// bytes and in the order the driver emitted them, until ctx ends. It calls
// deliver on the calling goroutine, one event at a time, and returns after the
// driver's callback has returned.
//
// The subscription holds no cut. It resolves the key against the current
// registrations, and when the generation is replaced it continues with the new
// generation's callback under the same key. A key that names no stream is a
// dangling reference, and a stream that is withdrawn when Subscribe is called is
// refused with ErrUnavailable.
//
// The driver never waits for deliver: events the subscriber has not taken are
// kept in memory. A callback that returns before its context ended leaves the
// subscription waiting for the next generation. Subscribe returns the context's
// error, joined with the error of the last callback unless that error is the end
// of the callback's own context.
func (t *Tree) Subscribe(ctx context.Context, stream StreamRef, input Input, deliver func(event []byte)) error {
	key, err := ParseKey(string(stream))
	if err != nil {
		return err
	}
	if key.Facet != KeywordStreams {
		return keyError("%s is not a stream", stream)
	}
	if deliver == nil {
		return errors.New("deliver is required")
	}
	held, ok := t.Registry.stream(key.String())
	if !ok {
		return treeError(semreg.DanglingReference, "stream")
	}
	if held.withdrawn {
		return fmt.Errorf("%w: stream %s is withdrawn (%s)", ErrUnavailable, stream, t.stateText(held.instance))
	}
	encoded := cloneBytes(input.Encoded)
	queue := &eventQueue{ready: make(chan struct{}, 1)}
	produced := make(chan error, 1)
	go func() { produced <- t.Registry.produce(ctx, key.String(), encoded, queue) }()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case <-queue.ready:
			for _, event := range queue.take() {
				if ctx.Err() != nil {
					break
				}
				deliver(event)
			}
		}
	}
	if err := <-produced; err != nil {
		return errors.Join(ctx.Err(), fmt.Errorf("stream %s: %w", stream, err))
	}
	return ctx.Err()
}

// produce runs the callback of each successive generation until ctx ends. It
// returns the error of the last callback as call reports it.
func (r *Registry) produce(ctx context.Context, key string, input []byte, queue *eventQueue) error {
	var previous *uint64
	var last error
	for ctx.Err() == nil {
		run := &streamRun{}
		run.ctx, run.cancel = context.WithCancel(capturescope.Outside(ctx))
		call, registered := r.startStream(key, run, previous)
		if call == nil {
			run.cancel()
			select {
			case <-registered:
			case <-ctx.Done():
			}
			continue
		}
		last = run.call(call, cloneBytes(input), queue)
		r.endStream(run)
		previous = &run.generation
	}
	return last
}

// call runs the callback. It returns the callback's error unless that error is
// the end of the callback's context, plain or wrapped. A fence can land after the
// callback chose its error, so an ended context alone does not discard one, and
// neither does a context error joined to it.
func (run *streamRun) call(produce driver.NativeStream, input []byte, queue *eventQueue) error {
	defer run.cancel()
	err := produce(run.ctx, input, func(event []byte) {
		// The driver may reuse its buffer; the queue keeps its own copy.
		event = append([]byte{}, event...)
		run.mu.Lock()
		defer run.mu.Unlock()
		if !run.ended && run.ctx.Err() == nil {
			queue.push(event)
		}
	})
	run.mu.Lock()
	run.ended = true
	run.mu.Unlock()
	if ended := run.ctx.Err(); ended != nil {
		// Unwrap, unlike errors.Is, does not look inside joined errors.
		for cause := err; cause != nil; cause = errors.Unwrap(cause) {
			if cause == ended {
				return nil
			}
		}
	}
	return err
}

func (c *TreeCut) streamDescriptor(s streamRecord) Descriptor {
	d := Descriptor{
		Ref: Ref(s.key.String()), Kind: EntryStream, Domain: KeywordNative, Namespace: s.namespace, Instance: s.instance,
		Local: string(s.spec.Local), Schema: s.spec.Schema, Visibility: s.spec.Visibility, Scope: s.spec.Scope, State: c.tree.state(s.instance),
	}
	if live, ok := c.tree.Registry.stream(s.key.String()); !ok || live.withdrawn || live.generation != s.generation {
		d.Withdrawn = true
	}
	return d
}
