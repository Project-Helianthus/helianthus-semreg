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
	registration := &streamRecord{key: key, spec: spec, produce: produce, namespace: b.ns, instance: b.instance, generation: b.generation}
	b.r.streams[key.String()] = registration
	b.r.record(ChangeStream, key.String())
	for sub := range b.r.subscriptions {
		if sub.key == key.String() {
			b.r.continueWith(sub, registration)
		}
	}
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

// streamRun is one driver callback, for one subscription and one generation.
type streamRun struct {
	instance   InstanceRef
	generation uint64
	ctx        context.Context
	cancel     context.CancelFunc
	// err is the callback's error as call reports it, set before the run is done.
	err error

	mu    sync.Mutex
	ended bool
}

// end discards every event the callback emits from now on.
func (run *streamRun) end() {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.ended = true
}

// streamSubscription is one open Subscribe call. The registry's lock guards
// latest and changed, and adding to runs.
type streamSubscription struct {
	key    string
	schema driver.SchemaRef
	ctx    context.Context
	input  []byte
	queue  *eventQueue
	// latest is the callback of the newest generation, nil before the first.
	latest *streamRun
	runs   sync.WaitGroup
	// replaced is closed when a generation registers the key under the schema
	// changed instead of the subscribed one.
	replaced chan struct{}
	changed  driver.SchemaRef
}

// subscribe opens the subscription on the key's registration and starts its
// callback, unless the key names no stream or the stream is withdrawn.
func (r *Registry) subscribe(sub *streamSubscription) (streamRecord, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.streams[sub.key]
	if !ok {
		return streamRecord{}, false
	}
	if !s.withdrawn {
		sub.schema = s.spec.Schema
		r.subscriptions[sub] = struct{}{}
		r.continueWith(sub, s)
	}
	return *s, true
}

// unsubscribe closes the subscription: no further callback starts for it.
func (r *Registry) unsubscribe(sub *streamSubscription) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.subscriptions, sub)
}

// continueWith starts the registration's callback for the subscription, or ends
// the subscription when the schema is not the one it was opened under. The
// caller holds the registry's lock, so each generation gets its one call at its
// registration and a later fence ends it. The previous callback, whose
// generation is fenced, may still be cleaning up; it emits nothing more.
func (r *Registry) continueWith(sub *streamSubscription, s *streamRecord) {
	if sub.ctx.Err() != nil {
		return
	}
	if sub.latest != nil {
		sub.latest.end()
	}
	if s.spec.Schema != sub.schema {
		sub.changed = s.spec.Schema
		close(sub.replaced)
		delete(r.subscriptions, sub)
		return
	}
	run := &streamRun{instance: s.instance, generation: s.generation}
	run.ctx, run.cancel = context.WithCancel(sub.ctx)
	sub.latest = run
	sub.runs.Add(1)
	go r.produce(sub, run, s.produce)
}

// produce runs one callback of a subscription to its return.
func (r *Registry) produce(sub *streamSubscription, run *streamRun, call driver.NativeStream) {
	defer sub.runs.Done()
	run.err = run.call(call, cloneBytes(sub.input), sub.queue)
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
// bytes and in the order the driver emitted them, until ctx ends or the stream's
// schema changes. It calls deliver on the calling goroutine, one event at a time,
// and returns after the driver's callbacks have returned.
//
// The subscription holds no cut. It resolves the key against the current
// registrations, and when the generation is replaced it continues with the new
// generation's callback under the same key, without waiting for the old callback
// to return. A replacement that registers the key under another schema is not
// called: Subscribe delivers the events it already holds and returns
// ErrUnavailable. A key that names no stream is a dangling reference, and a
// stream that is withdrawn when Subscribe is called is refused with
// ErrUnavailable.
//
// The driver never waits for deliver: events the subscriber has not taken are
// kept in memory. A callback that returns before its context ended leaves the
// subscription waiting for the next generation. Subscribe returns the context's
// error or the schema change, joined with the error of the newest generation's
// callback unless that error is the end of the callback's own context. A panic in
// deliver also ends the subscription and its callbacks before it reaches the caller.
func (t *Tree) Subscribe(ctx context.Context, stream StreamRef, input Input, deliver func(event []byte)) (ended error) {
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
	subCtx, cancel := context.WithCancel(capturescope.Outside(ctx))
	defer cancel()
	sub := &streamSubscription{
		key: key.String(), ctx: subCtx, input: cloneBytes(input.Encoded),
		queue: &eventQueue{ready: make(chan struct{}, 1)}, replaced: make(chan struct{}),
	}
	held, ok := t.Registry.subscribe(sub)
	if !ok {
		return treeError(semreg.DanglingReference, "stream")
	}
	if held.withdrawn {
		return fmt.Errorf("%w: stream %s is withdrawn (%s)", ErrUnavailable, stream, t.stateText(held.instance))
	}
	// Deferred, so that a panic in deliver does not leave the callbacks running.
	defer func() {
		cancel()
		t.Registry.unsubscribe(sub)
		sub.runs.Wait()
		if sub.latest != nil && sub.latest.err != nil {
			ended = errors.Join(ended, fmt.Errorf("stream %s: %w", stream, sub.latest.err))
		}
	}()
	take := func() {
		for _, event := range sub.queue.take() {
			if ctx.Err() != nil {
				return
			}
			deliver(event)
		}
	}
	for ended == nil {
		select {
		case <-ctx.Done():
			ended = ctx.Err()
		case <-sub.queue.ready:
			take()
		case <-sub.replaced:
			// The old callback emits nothing more, so this takes every event left.
			take()
			if ended = ctx.Err(); ended == nil {
				ended = fmt.Errorf("%w: stream %s changed its schema from %s to %s", ErrUnavailable, stream, sub.schema, sub.changed)
			}
		}
	}
	return ended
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
	run.end()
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
