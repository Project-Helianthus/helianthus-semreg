package tree_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// receive takes the next value and fails the test on a hang.
func receive[T any](t *testing.T, what string, from <-chan T) T {
	t.Helper()
	select {
	case v := <-from:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// streamCall is one driver callback as the driver sees it.
type streamCall struct {
	ctx   context.Context
	input []byte
	emit  func([]byte)
	// finish makes the callback return the error it receives.
	finish chan error
	// returned is closed when the callback returns.
	returned chan struct{}
}

// streamDriver hands every callback to the test and runs it until its context
// ends or the test finishes it.
func streamDriver() (driver.NativeStream, <-chan *streamCall) {
	calls := make(chan *streamCall, 8)
	return func(ctx context.Context, input []byte, emit func([]byte)) error {
		call := &streamCall{ctx: ctx, input: input, emit: emit, finish: make(chan error, 1), returned: make(chan struct{})}
		defer close(call.returned)
		calls <- call
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-call.finish:
			return err
		}
	}, calls
}

type subscription struct {
	events chan []byte
	done   chan error
	cancel context.CancelFunc
}

func subscribe(t *testing.T, w *world, ref tree.StreamRef, input string) *subscription {
	t.Helper()
	streamCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s := &subscription{events: make(chan []byte, 4096), done: make(chan error, 1), cancel: cancel}
	go func() {
		s.done <- w.tree.Subscribe(streamCtx, ref, tree.Input{Encoded: []byte(input)}, func(event []byte) { s.events <- event })
	}()
	return s
}

// end cancels the subscription and returns what Subscribe returned.
func (s *subscription) end(t *testing.T) error {
	t.Helper()
	s.cancel()
	return receive(t, "Subscribe to return", s.done)
}

func (s *subscription) want(t *testing.T, events ...string) {
	t.Helper()
	for i, want := range events {
		if got := receive(t, "event "+want, s.events); string(got) != want {
			t.Fatalf("event %d = %q, want %q", i, got, want)
		}
	}
}

func (s *subscription) wantNoMore(t *testing.T) {
	t.Helper()
	select {
	case event := <-s.events:
		t.Fatalf("unexpected event %q", event)
	default:
	}
}

// streamWorld is a world with one live instance.
func streamWorld(t *testing.T) (*world, tree.InstanceRef, *tree.InstanceRegistry) {
	t.Helper()
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	instance := tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}
	w.life.set(instance, "running", 1)
	return w, instance, w.bind("ns_a", "inst.1", 1)
}

func TestStreamDeliversEveryEventInOrderWithUnchangedBytes(t *testing.T) {
	w, _, b := streamWorld(t)
	before := w.capture()
	node, err := b.Node(nodeSpec("transport.1", nil))
	if err != nil {
		t.Fatal(err)
	}
	const count = 2000
	event := func(i int) []byte { return append([]byte{0x00, 0xff, '\n', byte(i), byte(i >> 8)}, `{"v": 1.0}`...) }
	var streaming driver.StreamingNativeRegistry = b
	spec := driver.MethodSpec{Local: "events", Schema: "schema.events", Visibility: "diagnostic", Scope: "scope.test"}
	if err := streaming.Stream(node, spec, func(ctx context.Context, input []byte, emit func([]byte)) error {
		emit(input)
		emit(nil)
		buffer := make([]byte, 0, 64)
		for i := 0; i < count; i++ {
			buffer = append(buffer[:0], event(i)...)
			emit(buffer)
		}
		clear(buffer)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	listed, err := cut.List(ctx, node, tree.Page{Size: 10, Filter: tree.Filter{Kind: tree.EntryStream}})
	if err != nil || len(listed.Entries) != 1 {
		t.Fatalf("listed streams = %+v, %v", listed, err)
	}
	ref := listed.Entries[0].Ref
	if want := nativeRef(t, "ns_a", mustPath(t, node), tree.KeywordStreams, "events"); ref != want {
		t.Fatalf("stream key = %s, want %s", ref, want)
	}
	described, err := cut.Describe(ctx, ref)
	if err != nil || described.Kind != tree.EntryStream || described.Domain != tree.KeywordNative || described.Namespace != "ns_a" ||
		described.Instance != (tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}) || described.Local != "events" || described.Schema != "schema.events" ||
		described.Visibility != "diagnostic" || described.Scope != "scope.test" || described.State == nil || described.Withdrawn {
		t.Fatalf("described stream = %+v, %v", described, err)
	}
	changes, err := w.tree.Resume(ctx, before.Cursor(), driver.Filter{})
	if err != nil || len(changes.Native) != 2 || changes.Native[1].Kind != tree.ChangeStream || changes.Native[1].Ref != ref {
		t.Fatalf("stream change = %+v, %v", changes, err)
	}
	for _, open := range []*tree.TreeCut{before, cut} {
		if err := open.Close(); err != nil {
			t.Fatal(err)
		}
	}

	s := subscribe(t, w, ref, "the input")
	s.want(t, "the input", "")
	for i := 0; i < count; i++ {
		if got := receive(t, "event", s.events); !bytes.Equal(got, event(i)) {
			t.Fatalf("event %d = %x, want %x", i, got, event(i))
		}
	}
	if err := s.end(t); err != context.Canceled {
		t.Fatalf("Subscribe = %v, want the context's error", err)
	}
	s.wantNoMore(t)
}

func TestSubscriptionContinuesOnTheReplacementGeneration(t *testing.T) {
	for _, stopsFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("native stop before the fence %t", stopsFirst), func(t *testing.T) {
			w, instance, first := streamWorld(t)
			produce, firstCalls := streamDriver()
			if err := first.Stream(first.Root(), methodSpec("events"), produce); err != nil {
				t.Fatal(err)
			}
			old := w.capture()
			ref := nativeRef(t, "ns_a", mustPath(t, first.Root()), tree.KeywordStreams, "events")
			s := subscribe(t, w, ref, "input")
			one := receive(t, "the first callback", firstCalls)
			one.emit([]byte("one.1"))
			one.emit([]byte("one.2"))
			copy(one.input, "XXXXX")
			if stopsFirst {
				one.finish <- errors.New("the driver is stopping")
				receive(t, "the stopped callback to return", one.returned)
			}
			w.life.fence(instance, 1, "stopped")
			one.emit([]byte("after the fence"))
			receive(t, "the old callback to return", one.returned)
			if one.ctx.Err() == nil {
				t.Fatal("the fence left the old callback's context open")
			}
			if d, err := old.Describe(ctx, ref); err != nil || !d.Withdrawn {
				t.Fatalf("fenced stream = %+v, %v", d, err)
			}
			if err := first.Stream(first.Root(), methodSpec("late"), produce); !errors.Is(err, tree.ErrFenced) {
				t.Fatalf("registration of a fenced generation = %v", err)
			}

			w.life.set(instance, "running", 2)
			second := w.bind("ns_a", "inst.1", 2)
			// Another stream's registration wakes the subscription; it must keep waiting.
			other, otherCalls := streamDriver()
			if err := second.Stream(second.Root(), methodSpec("other"), other); err != nil {
				t.Fatal(err)
			}
			replacement, secondCalls := streamDriver()
			if err := second.Stream(second.Root(), methodSpec("events"), replacement); err != nil {
				t.Fatal(err)
			}
			two := receive(t, "the replacement callback", secondCalls)
			if string(two.input) != "input" {
				t.Fatalf("the replacement received input %q", two.input)
			}
			one.emit([]byte("from the old generation"))
			two.emit([]byte("two.1"))
			s.want(t, "one.1", "one.2", "two.1")
			if len(firstCalls) != 0 || len(otherCalls) != 0 || len(secondCalls) != 0 {
				t.Fatal("the subscription started another callback")
			}
			if err := s.end(t); err != context.Canceled {
				t.Fatalf("Subscribe = %v", err)
			}
			s.wantNoMore(t)
		})
	}
}

// The replacement registers the key under another schema while the subscriber is
// still taking the old generation's events.
func TestSubscriptionEndsWhenTheReplacementChangesTheSchema(t *testing.T) {
	w, instance, first := streamWorld(t)
	produce, firstCalls := streamDriver()
	if err := first.Stream(first.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events, release, done := make(chan string, 8), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- w.tree.Subscribe(streamCtx, nativeRef(t, "ns_a", mustPath(t, first.Root()), tree.KeywordStreams, "events"), tree.Input{}, func(event []byte) {
			events <- string(event)
			<-release
		})
	}()
	one := receive(t, "the first callback", firstCalls)
	for _, event := range []string{"one.1", "one.2", "one.3"} {
		one.emit([]byte(event))
	}
	if got := receive(t, "the first event", events); got != "one.1" {
		t.Fatalf("first event = %q", got)
	}
	source := errors.New("the source failed")
	one.finish <- source
	receive(t, "the first callback to return", one.returned)
	w.life.fence(instance, 1, "stopped")

	w.life.set(instance, "running", 2)
	second := w.bind("ns_a", "inst.1", 2)
	changed := methodSpec("events")
	changed.Schema = "schema.changed"
	replacement, secondCalls := streamDriver()
	if err := second.Stream(second.Root(), changed, replacement); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, tree.ErrUnavailable) || !strings.Contains(err.Error(), "schema.changed") || !errors.Is(err, source) || errors.Is(err, context.Canceled) {
			t.Fatalf("Subscribe = %v, want the schema change and the callback's error", err)
		}
	case <-secondCalls:
		t.Fatal("the subscription reached a callback of another schema")
	case <-time.After(20 * time.Second):
		t.Fatal("the subscription did not report the schema change")
	}
	for _, want := range []string{"one.2", "one.3"} {
		if got := receive(t, "event "+want, events); got != want {
			t.Fatalf("event = %q, want %q", got, want)
		}
	}
	if len(events) != 0 || len(secondCalls) != 0 {
		t.Fatal("the ended subscription continued")
	}
}

// Generation 1 is still cleaning up while generation 2 comes and goes.
func TestReplacementDoesNotWaitForTheOldCallbackToReturn(t *testing.T) {
	for _, fencedAtOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement fenced at once %t", fencedAtOnce), func(t *testing.T) {
			w, instance, first := streamWorld(t)
			started, cleaning, release := make(chan func([]byte), 1), make(chan struct{}), make(chan struct{})
			if err := first.Stream(first.Root(), methodSpec("events"), func(ctx context.Context, _ []byte, emit func([]byte)) error {
				started <- emit
				<-ctx.Done()
				close(cleaning)
				<-release
				return errors.New("the old generation failed in its cleanup")
			}); err != nil {
				t.Fatal(err)
			}
			s := subscribe(t, w, nativeRef(t, "ns_a", mustPath(t, first.Root()), tree.KeywordStreams, "events"), "input")
			emit := receive(t, "the old callback", started)
			w.life.fence(instance, 1, "stopped")
			receive(t, "the old callback to start its cleanup", cleaning)

			w.life.set(instance, "running", 2)
			second := w.bind("ns_a", "inst.1", 2)
			replacement, calls := streamDriver()
			if err := second.Stream(second.Root(), methodSpec("events"), replacement); err != nil {
				t.Fatal(err)
			}
			if fencedAtOnce {
				w.life.fence(instance, 2, "stopped")
			}
			two := receive(t, "the replacement callback", calls)
			if !fencedAtOnce {
				emit([]byte("late"))
				two.emit([]byte("two.1"))
				s.want(t, "two.1")
				w.life.fence(instance, 2, "stopped")
			}
			receive(t, "the replacement callback to return", two.returned)
			s.cancel()
			select {
			case err := <-s.done:
				t.Fatalf("Subscribe returned before the old callback: %v", err)
			case <-time.After(20 * time.Millisecond):
			}
			close(release)
			if err := s.end(t); err != context.Canceled {
				t.Fatalf("Subscribe = %v, want only the context's error", err)
			}
			if len(calls) != 0 {
				t.Fatal("the replacement was called more than once")
			}
			s.wantNoMore(t)
		})
	}
}

func TestCancelledSubscriptionLeavesNoCallbackAndNoGoroutine(t *testing.T) {
	w, instance, b := streamWorld(t)
	produce, calls := streamDriver()
	if err := b.Stream(b.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	ref := nativeRef(t, "ns_a", mustPath(t, b.Root()), tree.KeywordStreams, "events")
	goroutines := func() string {
		buffer := make([]byte, 1<<20)
		return string(buffer[:runtime.Stack(buffer, true)])
	}
	wantNone := func(when string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for strings.Contains(goroutines(), "tree.(*Registry).produce") {
			if time.Now().After(deadline) {
				t.Fatalf("%s: a subscription goroutine remains\n%s", when, goroutines())
			}
			time.Sleep(time.Millisecond)
		}
	}

	s := subscribe(t, w, ref, "")
	call := receive(t, "the callback", calls)
	if !strings.Contains(goroutines(), "tree.(*Registry).produce") {
		t.Fatal("the check does not see a running subscription")
	}
	if err := s.end(t); err != context.Canceled {
		t.Fatalf("Subscribe = %v", err)
	}
	select {
	case <-call.returned:
	default:
		t.Fatal("Subscribe returned before the driver's callback")
	}
	call.emit([]byte("late"))
	s.wantNoMore(t)
	wantNone("while the callback ran")

	// The same holds while a subscription waits between two generations.
	s = subscribe(t, w, ref, "")
	call = receive(t, "the second callback", calls)
	w.life.fence(instance, 1, "stopped")
	receive(t, "the fenced callback to return", call.returned)
	if err := s.end(t); err != context.Canceled {
		t.Fatalf("Subscribe between generations = %v", err)
	}
	wantNone("between generations")
}

// The host recovers a panic of its receiver and keeps the parent context live.
func TestPanickingReceiverEndsTheSubscription(t *testing.T) {
	w, instance, b := streamWorld(t)
	produce, calls := streamDriver()
	if err := b.Stream(b.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		_ = w.tree.Subscribe(streamCtx, nativeRef(t, "ns_a", mustPath(t, b.Root()), tree.KeywordStreams, "events"), tree.Input{}, func(event []byte) {
			panic(string(event))
		})
	}()
	call := receive(t, "the callback", calls)
	call.emit([]byte("first"))
	if got := receive(t, "the host to recover the panic", recovered); got != "first" {
		t.Fatalf("recovered %v, want the receiver's panic", got)
	}
	select {
	case <-call.returned:
	default:
		t.Fatal("the panic left the driver's callback running")
	}
	if streamCtx.Err() != nil {
		t.Fatal("the parent context ended")
	}

	// The driver may still hold emit; the queue behind it keeps nothing more.
	heap := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	const count, size = 64, 1 << 20
	event := make([]byte, size)
	before := heap()
	for i := 0; i < count; i++ {
		call.emit(event)
	}
	if after := heap(); after > before+count*size/2 {
		t.Fatalf("the unread queue grew by %d bytes after the panic", after-before)
	}
	runtime.KeepAlive(call)

	w.life.fence(instance, 1, "stopped")
	w.life.set(instance, "running", 2)
	second := w.bind("ns_a", "inst.1", 2)
	replacement, secondCalls := streamDriver()
	if err := second.Stream(second.Root(), methodSpec("events"), replacement); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondCalls:
		t.Fatal("the ended subscription continued on the replacement")
	case <-time.After(20 * time.Millisecond):
	}
}

// The driver of this test feeds every subscriber from one loop, so an emit that
// waited for the stalled subscriber would hold the other one and the stop.
func TestStalledSubscriberHoldsNeitherTheOtherNorTheDriver(t *testing.T) {
	w, instance, b := streamWorld(t)
	produce, calls := streamDriver()
	if err := b.Stream(b.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	ref := nativeRef(t, "ns_a", mustPath(t, b.Root()), tree.KeywordStreams, "events")
	stalledCtx, cancelStalled := context.WithCancel(context.Background())
	defer cancelStalled()
	entered, release, stalledDone := make(chan struct{}, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		stalledDone <- w.tree.Subscribe(stalledCtx, ref, tree.Input{}, func([]byte) {
			entered <- struct{}{}
			<-release
		})
	}()
	stalled := receive(t, "the stalled subscriber's callback", calls)
	reader := subscribe(t, w, ref, "")
	reading := receive(t, "the reader's callback", calls)

	const count = 500
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		for i := 0; i < count; i++ {
			for _, call := range []*streamCall{stalled, reading} {
				call.emit([]byte(fmt.Sprint(i)))
			}
		}
	}()
	receive(t, "the stalled subscriber to stop reading", entered)
	receive(t, "the driver's loop to finish", sent)
	for i := 0; i < count; i++ {
		reader.want(t, fmt.Sprint(i))
	}
	w.life.fence(instance, 1, "stopped")
	receive(t, "the stalled subscriber's callback to return", stalled.returned)
	receive(t, "the reader's callback to return", reading.returned)

	cancelStalled()
	close(release)
	if err := receive(t, "the stalled Subscribe to return", stalledDone); err != context.Canceled {
		t.Fatalf("stalled Subscribe = %v", err)
	}
	if len(entered) != 0 {
		t.Fatal("an event was delivered after the context ended")
	}
	if err := reader.end(t); err != context.Canceled {
		t.Fatalf("reader Subscribe = %v", err)
	}
}

func TestFenceEndsOnlyItsOwnInstanceAndGeneration(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1", "inst.2")
	w.reserve("kind_b", "ns_b", "inst.1")
	b := w.bind("ns_a", "inst.1", 2)
	produce, calls := streamDriver()
	if err := b.Stream(b.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	s := subscribe(t, w, nativeRef(t, "ns_a", mustPath(t, b.Root()), tree.KeywordStreams, "events"), "")
	call := receive(t, "the callback", calls)
	own := tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}
	for name, fence := range map[string]tree.Fence{
		"driver":     {Instance: tree.InstanceRef{Driver: "kind_b", Instance: "inst.1"}, Generation: 2},
		"instance":   {Instance: tree.InstanceRef{Driver: "kind_a", Instance: "inst.2"}, Generation: 2},
		"generation": {Instance: own, Generation: 1},
	} {
		w.life.fence(fence.Instance, fence.Generation, "stopped")
		if call.ctx.Err() != nil {
			t.Fatalf("a fence of another %s ended the callback", name)
		}
	}
	call.emit([]byte("still live"))
	s.want(t, "still live")
	w.life.fence(own, 2, "stopped")
	receive(t, "the fenced callback to return", call.returned)
	_ = s.end(t)
}

func TestSubscribeReportsAnEarlyCallbackErrorWithTheContextError(t *testing.T) {
	w, _, b := streamWorld(t)
	produce, calls := streamDriver()
	if err := b.Stream(b.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	s := subscribe(t, w, nativeRef(t, "ns_a", mustPath(t, b.Root()), tree.KeywordStreams, "events"), "")
	call := receive(t, "the callback", calls)
	refused := errors.New("the driver refused the input")
	call.emit([]byte("kept"))
	call.finish <- refused
	s.want(t, "kept")
	receive(t, "the callback to return", call.returned)
	call.emit([]byte("after the return"))
	select {
	case err := <-s.done:
		t.Fatalf("the subscription ended before its context: %v", err)
	case <-calls:
		t.Fatal("the callback was started twice for one generation")
	case <-time.After(20 * time.Millisecond):
	}
	if err := s.end(t); !errors.Is(err, context.Canceled) || !errors.Is(err, refused) {
		t.Fatalf("Subscribe = %v, want the context's error and the callback's", err)
	}
}

// The fence lands after the callback has settled on its error and before the
// runtime sees the return. Only the end of the callback's own context is not a
// source error.
func TestSubscribeKeepsACallbackErrorThatRacesTheFence(t *testing.T) {
	source := errors.New("the source failed")
	for name, test := range map[string]struct {
		returned func(context.Context) error
		kept     bool
	}{
		"source error":          {func(context.Context) error { return source }, true},
		"context error":         {func(ctx context.Context) error { return ctx.Err() }, false},
		"wrapped context error": {func(ctx context.Context) error { return fmt.Errorf("receive: %w", ctx.Err()) }, false},
		"source error joined with the context error": {func(ctx context.Context) error { return errors.Join(ctx.Err(), source) }, true},
	} {
		t.Run(name, func(t *testing.T) {
			w, instance, b := streamWorld(t)
			fenced := make(chan struct{})
			if err := b.Stream(b.Root(), methodSpec("events"), func(ctx context.Context, _ []byte, _ func([]byte)) error {
				defer close(fenced)
				w.life.fence(instance, 1, "stopped")
				return test.returned(ctx)
			}); err != nil {
				t.Fatal(err)
			}
			s := subscribe(t, w, nativeRef(t, "ns_a", mustPath(t, b.Root()), tree.KeywordStreams, "events"), "")
			receive(t, "the callback to return", fenced)
			err := s.end(t)
			if !errors.Is(err, context.Canceled) || errors.Is(err, source) != test.kept {
				t.Fatalf("Subscribe = %v, want the source error kept: %t", err, test.kept)
			}
			if !test.kept && err != context.Canceled {
				t.Fatalf("Subscribe = %v, want only the context's error", err)
			}
		})
	}
}

func TestStreamRefusals(t *testing.T) {
	w, instance, b := streamWorld(t)
	w.reserve("kind_a", "ns_a", "inst.2")
	sibling := w.bind("ns_a", "inst.2", 1)
	produce, calls := streamDriver()
	if err := b.Stream(b.Root(), methodSpec("events"), produce); err != nil {
		t.Fatal(err)
	}
	if err := b.Stream(b.Root(), methodSpec("events"), produce); !errors.Is(err, tree.ErrDuplicate) {
		t.Errorf("duplicate stream = %v", err)
	}
	if err := b.Stream(sibling.Root(), methodSpec("other"), produce); !errors.Is(err, tree.ErrOutsideInstance) {
		t.Errorf("stream on a sibling's node = %v", err)
	}
	if err := b.Stream(b.Root(), methodSpec("other"), nil); err == nil {
		t.Error("a stream without a callback was accepted")
	}
	if err := b.Stream(b.Root(), driver.MethodSpec{}, produce); err == nil {
		t.Error("an empty stream spec was accepted")
	}
	// A method, an attribute and a stream may share one local id.
	if err := b.Method(b.Root(), methodSpec("events"), func(context.Context, []byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if err := b.ReadMember(b.Root(), memberSpec("events"), func(context.Context) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	root := mustPath(t, b.Root())
	ref := nativeRef(t, "ns_a", root, tree.KeywordStreams, "events")
	deliver := func([]byte) { t.Error("an event was delivered") }
	for _, facet := range []tree.Facet{tree.KeywordAttributes, tree.KeywordMethods} {
		if err := w.tree.Subscribe(ctx, nativeRef(t, "ns_a", root, facet, "events"), tree.Input{}, deliver); !errors.Is(err, tree.ErrKey) {
			t.Errorf("subscribing to a %s key = %v", facet, err)
		}
	}
	mustCode(t, w.tree.Subscribe(ctx, nativeRef(t, "ns_a", root, tree.KeywordStreams, "unknown"), tree.Input{}, deliver), semreg.DanglingReference)
	if err := w.tree.Subscribe(ctx, ref, tree.Input{}, nil); err == nil {
		t.Error("a subscription without a receiver was accepted")
	}
	cut := w.capture()
	if _, err := cut.Read(ctx, ref, tree.ReadOptions{}); !errors.Is(err, tree.ErrKey) {
		t.Errorf("reading a stream = %v", err)
	}
	if _, err := w.tree.Prepare(ctx, cut.ID(), ref, tree.Input{}); !errors.Is(err, tree.ErrKey) {
		t.Errorf("preparing a stream = %v", err)
	}
	if _, err := cut.Describe(ctx, nativeRef(t, "ns_a", root, tree.KeywordStreams, "unknown")); semreg.ErrorIdentifier(err) != semreg.DanglingReference {
		t.Errorf("describing an unknown stream = %v", err)
	}
	w.life.fence(instance, 1, "stopped")
	if err := w.tree.Subscribe(ctx, ref, tree.Input{}, deliver); !errors.Is(err, tree.ErrUnavailable) || !strings.Contains(err.Error(), "stopped") {
		t.Errorf("subscribing to a withdrawn stream = %v", err)
	}
	if len(calls) != 0 {
		t.Error("a refused subscription reached the driver")
	}
}

func TestStreamKeyScope(t *testing.T) {
	type identity struct {
		installation, owner, instance, node, namespace, local string
		facet                                                 tree.Facet
	}
	base := identity{installation, "kind_a", "inst.1", "transport.1", "ns_a", "events", tree.KeywordStreams}
	render := func(id identity) tree.Ref {
		path := tree.NodePath{Installation: id.installation, Driver: driver.DriverKind(id.owner), Instance: driver.InstanceKey(id.instance), Transport: driver.NodeID(id.node)}
		ref := nativeRef(t, driver.NamespaceID(id.namespace), path, id.facet, id.local)
		if parsed, err := tree.ParseKey(string(ref)); err != nil || parsed.String() != string(ref) || parsed.Facet != id.facet {
			t.Fatalf("round trip of %s = %+v, %v", ref, parsed, err)
		}
		return ref
	}
	w := newWorld(t)
	w.reserve(base.owner, base.namespace, base.instance)
	b := w.bind(base.namespace, base.instance, 1)
	node, err := b.Node(nodeSpec(base.node, nil))
	if err != nil {
		t.Fatal(err)
	}
	produce, calls := streamDriver()
	if err := b.Stream(node, methodSpec(base.local), produce); err != nil {
		t.Fatal(err)
	}
	for field, change := range map[string]func(*identity){
		"installation": func(id *identity) { id.installation = "installation.other" },
		"driver kind":  func(id *identity) { id.owner = "kind_b" },
		"instance":     func(id *identity) { id.instance = "inst.2" },
		"node":         func(id *identity) { id.node = "transport.2" },
		"namespace":    func(id *identity) { id.namespace = "ns_b" },
		"local id":     func(id *identity) { id.local = "other" },
		"facet":        func(id *identity) { id.facet = tree.KeywordMethods },
	} {
		id := base
		change(&id)
		if err := w.tree.Subscribe(ctx, render(id), tree.Input{}, func([]byte) {}); err == nil {
			t.Errorf("a key with another %s reached the stream", field)
		}
	}
	s := subscribe(t, w, render(base), "")
	receive(t, "the callback of the exact key", calls)
	_ = s.end(t)
}

// nativeOnly hides every optional port of the registry it wraps.
type nativeOnly struct{ driver.NativeRegistry }

func TestRegistryWithoutTheStreamPortServesTheOtherFacets(t *testing.T) {
	w, _, b := streamWorld(t)
	var native driver.NativeRegistry = nativeOnly{b}
	if _, ok := native.(driver.StreamingNativeRegistry); ok {
		t.Fatal("the plain registry exposes the optional stream port")
	}
	if err := native.ReadMember(native.Root(), memberSpec("amount"), func(context.Context) ([]byte, error) { return []byte("17"), nil }); err != nil {
		t.Fatal(err)
	}
	if err := native.Method(native.Root(), methodSpec("echo"), func(_ context.Context, in []byte) ([]byte, error) { return in, nil }); err != nil {
		t.Fatal(err)
	}
	if err := native.View(simpleView("Sample", viewMember("ns_a", "inst.1", native.Root(), "amount"))); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	listed, err := cut.List(ctx, native.Root(), tree.Page{Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	refs := map[tree.EntryKind]tree.Ref{}
	for _, entry := range listed.Entries {
		if d, err := cut.Describe(ctx, entry.Ref); err != nil || d.Kind != entry.Kind {
			t.Fatalf("described %s = %+v, %v", entry.Ref, d, err)
		}
		refs[entry.Kind] = entry.Ref
	}
	if len(listed.Entries) != 3 || len(refs) != 3 || refs[tree.EntryView] == "" {
		t.Fatalf("listed = %+v", listed.Entries)
	}
	value, err := cut.Read(ctx, refs[tree.EntryAttribute], tree.ReadOptions{})
	if err != nil || string(value.Encoded) != "17" {
		t.Fatalf("read = %+v, %v", value, err)
	}
	prepared, err := w.tree.Prepare(ctx, cut.ID(), refs[tree.EntryMethod], tree.Input{Encoded: []byte("in")})
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := w.tree.Call(ctx, prepared, tree.CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if outcome, err := w.tree.Outcome(ctx, receipt.ID); err != nil || string(outcome.Native) != "in" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
}
