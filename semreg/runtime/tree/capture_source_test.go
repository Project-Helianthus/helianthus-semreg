package tree_test

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func captureFrom(t *testing.T, w *world, parent context.Context) *tree.TreeCut {
	t.Helper()
	cut, err := w.tree.Capture(parent, tree.CutOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cut.Close(); err != nil {
			t.Error(err)
		}
	})
	return cut
}

func captureMembers(t *testing.T, w *world, instance string, readers ...driver.ObservedReader) []tree.Ref {
	t.Helper()
	return captureMembersAt(t, w, "kind_a", "ns_a", instance, "device.1", 1, readers...)
}

func captureMembersAt(t *testing.T, w *world, kind, namespace, instance, device string, generation uint64, readers ...driver.ObservedReader) []tree.Ref {
	t.Helper()
	w.life.set(tree.InstanceRef{Driver: driver.DriverKind(kind), Instance: driver.InstanceKey(instance)}, "running", generation)
	registry := w.bind(namespace, instance, generation)
	node, err := registry.Node(nodeSpec(device, nil))
	if err != nil {
		t.Fatal(err)
	}
	path := mustPath(t, node)
	refs := make([]tree.Ref, 0, len(readers))
	for i, reader := range readers {
		local := "sample." + strconv.Itoa(i)
		if err := registry.ObserveMember(node, memberSpec(local), reader); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, nativeRef(t, driver.NamespaceID(namespace), path, tree.KeywordAttributes, local))
	}
	return refs
}

func readCaptured(t *testing.T, cut *tree.TreeCut, parent context.Context, ref tree.Ref) tree.Value {
	t.Helper()
	got, err := cut.Read(parent, ref, tree.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func projectCaptureSource(source func(context.Context) (string, error), prefix string, pinned bool) driver.ObservedReader {
	return func(ctx context.Context) (driver.NativeObservation, error) {
		sample, err := source(ctx)
		if err != nil {
			return driver.NativeObservation{}, err
		}
		if sample == "" {
			return driver.NativeObservation{Absent: true}, nil
		}
		obs := driver.NativeObservation{Encoded: []byte(prefix + sample), Raw: []byte(sample)}
		if pinned {
			obs.Revision = revision(sample)
		}
		return obs, nil
	}
}

func TestCaptureSharesNativeSourceAndKeepsBaselineAndPins(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	var calls, plainCalls int
	var readerContext context.Context
	source := driver.OncePerCapture(func(ctx context.Context) (string, error) {
		readerContext = ctx
		calls++
		return strconv.Itoa(calls), nil
	})
	plain := func(context.Context) (driver.NativeObservation, error) {
		plainCalls++
		return driver.NativeObservation{Encoded: []byte(strconv.Itoa(plainCalls))}, nil
	}
	refs := captureMembers(t, w, "inst.1",
		projectCaptureSource(source, "left.", true), projectCaptureSource(source, "right.", true),
		projectCaptureSource(source, "live.", false), plain, plain)
	parent := context.Background()
	first := captureFrom(t, w, parent)
	firstReaderContext := readerContext
	second := captureFrom(t, w, parent)

	if calls != 2 || plainCalls != 4 {
		t.Fatalf("after two captures: source called %d times, ordinary reader %d times", calls, plainCalls)
	}
	for i, cut := range []*tree.TreeCut{first, second} {
		sample := strconv.Itoa(i + 1)
		for j, prefix := range []string{"left.", "right."} {
			value := readCaptured(t, cut, parent, refs[j])
			if value.Status != tree.StatusCurrent || !value.Pinned || string(value.Encoded) != prefix+sample ||
				string(value.Raw) != sample || value.Revision == nil || string(*value.Revision) != sample {
				t.Fatalf("capture %d projection %s: %+v", i+1, prefix, value)
			}
			value.Encoded[0], value.Raw[0], *value.Revision = 'X', 'X', "999"
			again := readCaptured(t, cut, parent, refs[j])
			if string(again.Encoded) != prefix+sample || string(again.Raw) != sample || *again.Revision != *revision(sample) {
				t.Fatalf("consumer mutation reached the pin: %+v", again)
			}
		}
	}
	if calls != 2 {
		t.Fatalf("pinned reads reached source: %d calls", calls)
	}
	live := readCaptured(t, first, firstReaderContext, refs[2])
	if live.Status != tree.StatusChanged || live.Pinned || string(live.Encoded) != "live.3" || calls != 3 {
		t.Fatalf("read against the baseline using an expired capture context: %+v, %d calls", live, calls)
	}
	w.life.fence(tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}, 1, "stopped")
	for _, ref := range refs {
		value := readCaptured(t, first, parent, ref)
		if value.Status != tree.StatusUnavailable || value.Encoded != nil || value.Raw != nil || value.Instance == nil || value.Instance.Name != "stopped" {
			t.Fatalf("withdrawn read: %+v", value)
		}
	}
	if calls != 3 || plainCalls != 4 {
		t.Fatalf("withdrawn reads reached sources: %d shared, %d ordinary calls", calls, plainCalls)
	}
}

func TestCaptureSharesAbsentErrorsAndCancellationOnlyWithinTheCut(t *testing.T) {
	failure := errors.New("retained source failed")
	for _, tt := range []struct {
		name   string
		result error
		cancel bool
		status tree.Status
	}{
		{name: "absent", status: tree.StatusAbsent},
		{name: "error", result: failure, status: tree.StatusUnavailable},
		{name: "canceled during evaluation", result: context.Canceled, cancel: true, status: tree.StatusUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.reserve("kind_a", "ns_a", "inst.1")
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls int
			var seen []error
			source := driver.OncePerCapture(func(ctx context.Context) (string, error) {
				calls++
				if tt.cancel {
					cancel()
					return "", ctx.Err()
				}
				return "", tt.result
			})
			project := func(ctx context.Context) (driver.NativeObservation, error) {
				sample, err := source(ctx)
				seen = append(seen, err)
				return driver.NativeObservation{Absent: sample == ""}, err
			}
			refs := captureMembers(t, w, "inst.1", project, project)
			for i := 1; i <= 2; i++ {
				if tt.cancel && i == 2 {
					parent, cancel = context.WithCancel(context.Background())
					defer cancel()
				}
				cut := captureFrom(t, w, parent)
				if calls != 3*i-2 {
					t.Fatalf("capture %d reached source %d times total", i, calls)
				}
				for _, ref := range refs {
					got := readCaptured(t, cut, parent, ref)
					if got.Status != tt.status || got.Pinned || got.Encoded != nil {
						t.Fatalf("read after %s: %+v", tt.name, got)
					}
				}
				if calls != 3*i {
					t.Fatalf("two unpinned reads reached source %d times total, want %d", calls, 3*i)
				}
			}
			for i, err := range seen {
				if err != tt.result {
					t.Fatalf("projection %d received %v, want %v", i, err, tt.result)
				}
			}
		})
	}
}

func TestCaptureCancellationBeforeEvaluation(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	calls, projections := 0, 0
	source := driver.OncePerCapture(func(context.Context) (string, error) {
		calls++
		return "sample", nil
	})
	project := func(ctx context.Context) (driver.NativeObservation, error) {
		value, err := source(ctx)
		projections++
		if value != "" || !errors.Is(err, context.Canceled) {
			t.Errorf("canceled projection got %q, %v", value, err)
		}
		return driver.NativeObservation{}, err
	}
	captureMembers(t, w, "inst.1", project, project)
	captureFrom(t, w, parent)
	if calls != 0 || projections != 2 {
		t.Fatalf("canceled capture evaluated %d sources for %d projections", calls, projections)
	}
}

func TestCaptureKeepsFinalizedSourceResultAfterCancellation(t *testing.T) {
	for _, result := range []error{nil, errors.New("retained source failed")} {
		name := "value"
		if result != nil {
			name = "error"
		}
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.reserve("kind_a", "ns_a", "inst.1")
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, projections := 0, 0
			source := driver.OncePerCapture(func(context.Context) (string, error) {
				calls++
				return "7", result
			})
			project := func(ctx context.Context) (driver.NativeObservation, error) {
				if projections == 1 && ctx.Err() != context.Canceled {
					t.Errorf("second projection received context error %v", ctx.Err())
				}
				got, err := source(ctx)
				if got != "7" || err != result {
					t.Errorf("projection %d got %q, %v", projections, got, err)
				}
				projections++
				cancel()
				return driver.NativeObservation{Encoded: []byte(got), Revision: revision(got)}, err
			}
			refs := captureMembers(t, w, "inst.1", project, project)
			cut := captureFrom(t, w, parent)
			if calls != 1 || projections != 2 {
				t.Fatalf("capture evaluated %d sources for %d projections", calls, projections)
			}
			if result == nil {
				for _, ref := range refs {
					got := readCaptured(t, cut, parent, ref)
					if !got.Pinned || got.Status != tree.StatusCurrent || string(got.Encoded) != "7" {
						t.Errorf("projection after cancellation: %+v", got)
					}
				}
			}
		})
	}
}

func TestCaptureSeparatesSharedWrapperByDriverInstanceAndGeneration(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1", "inst.2")
	w.reserve("kind_a", "ns_alt", "inst.1")
	w.reserve("kind_b", "ns_b", "inst.1")

	calls := 0
	source := driver.OncePerCapture(func(context.Context) (string, error) {
		calls++
		return strconv.Itoa(calls), nil
	})
	left, right := projectCaptureSource(source, "left.", true), projectCaptureSource(source, "right.", true)
	groups := [][]tree.Ref{
		append(captureMembers(t, w, "inst.1", left, right),
			captureMembersAt(t, w, "kind_a", "ns_alt", "inst.1", "device.3", 1, right)...),
		captureMembers(t, w, "inst.2", left, right),
		captureMembersAt(t, w, "kind_b", "ns_b", "inst.1", "device.1", 1, left, right),
		// Different member paths let the registry expose both generations in one cut.
		captureMembersAt(t, w, "kind_a", "ns_a", "inst.1", "device.2", 2, left, right),
	}
	parent := context.Background()
	seen := map[string]bool{}
	var first *tree.TreeCut
	for cutNumber := 1; cutNumber <= 2; cutNumber++ {
		cut := captureFrom(t, w, parent)
		if cutNumber == 1 {
			first = cut
		}
		if calls != cutNumber*len(groups) {
			t.Fatalf("capture %d evaluated source %d times, want %d", cutNumber, calls, cutNumber*len(groups))
		}
		for i, refs := range groups {
			left := readCaptured(t, cut, parent, refs[0])
			sample := string(left.Raw)
			if !left.Pinned || sample == "" || seen[sample] || string(left.Encoded) != "left."+sample {
				t.Fatalf("capture %d, registration %d: left %+v", cutNumber, i, left)
			}
			for _, ref := range refs[1:] {
				right := readCaptured(t, cut, parent, ref)
				if !right.Pinned || string(right.Encoded) != "right."+sample {
					t.Fatalf("capture %d, registration %d: right %+v, want sample %s", cutNumber, i, right, sample)
				}
			}
			seen[sample] = true
		}
	}

	w.life.fence(tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}, 1, "stopped")
	replacement := captureMembersAt(t, w, "kind_a", "ns_a", "inst.1", "device.1", 2, left, right)
	third := captureFrom(t, w, parent)
	got := readCaptured(t, third, parent, replacement[0])
	sample := string(got.Raw)
	peer := readCaptured(t, third, parent, groups[3][0])
	if calls != 11 || !got.Pinned || sample == "" || seen[sample] || string(peer.Raw) != sample || !peer.Pinned {
		t.Fatalf("after replacement: %d calls, replacement %+v, same generation peer %+v", calls, got, peer)
	}
	old := readCaptured(t, first, parent, groups[0][0])
	if old.Pinned || old.Status != tree.StatusUnavailable || old.Encoded != nil || calls != 11 {
		t.Fatalf("superseded capture: %+v, %d calls", old, calls)
	}
}

func TestLiveReadDuringCaptureEvaluatesSourceOutsideScope(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	var calls int
	source := driver.OncePerCapture(func(context.Context) (string, error) {
		calls++
		return strconv.Itoa(calls), nil
	})
	var old *tree.TreeCut
	var liveRef tree.Ref
	var live tree.Value
	pinned := projectCaptureSource(source, "pin.", true)
	refs := captureMembers(t, w, "inst.1", projectCaptureSource(source, "live.", false),
		func(ctx context.Context) (driver.NativeObservation, error) {
			obs, err := pinned(ctx)
			if old != nil {
				live = readCaptured(t, old, ctx, liveRef)
			}
			return obs, err
		})
	liveRef = refs[0]
	old = captureFrom(t, w, ctx)
	cut := captureFrom(t, w, ctx)
	got := readCaptured(t, cut, ctx, refs[1])
	if calls != 3 || got.Status != tree.StatusCurrent || !got.Pinned || string(got.Encoded) != "pin.2" ||
		live.Status != tree.StatusChanged || live.Pinned || string(live.Encoded) != "live.3" {
		t.Fatalf("pin %+v, live %+v, %d source calls", got, live, calls)
	}
}

func TestCaptureKeepsWrappersAndInstancesIndependent(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1", "inst.2")
	makeSource := func(sample string, calls *int) func(context.Context) (string, error) {
		return func(context.Context) (string, error) {
			(*calls)++
			return sample, nil
		}
	}
	var calls [3]int
	shared := makeSource("1", &calls[0])
	a, b := driver.OncePerCapture(shared), driver.OncePerCapture(shared)
	c := driver.OncePerCapture(makeSource("2", &calls[1]))
	d := driver.OncePerCapture(makeSource("3", &calls[2]))
	first := captureMembers(t, w, "inst.1", projectCaptureSource(a, "a.", true), projectCaptureSource(b, "b.", true), projectCaptureSource(c, "c.", true))
	second := captureMembers(t, w, "inst.2", projectCaptureSource(d, "d.", true), projectCaptureSource(d, "other.", true))
	cut := captureFrom(t, w, ctx)
	if calls != [3]int{2, 1, 1} {
		t.Fatalf("source evaluation counts = %v, want [2 1 1]", calls)
	}
	for i, ref := range append(first, second...) {
		got := readCaptured(t, cut, ctx, ref)
		want := []string{"a.1", "b.1", "c.2", "d.3", "other.3"}[i]
		if string(got.Encoded) != want || !got.Pinned {
			t.Fatalf("projection %d = %+v, want %s", i, got, want)
		}
	}
}

func TestCaptureScopeIsolatedDuringOverlappingCaptures(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	var calls atomic.Int32
	firstEntered, releaseFirst := make(chan struct{}), make(chan struct{})
	source := driver.OncePerCapture(func(context.Context) (string, error) {
		n := calls.Add(1)
		if n == 1 {
			close(firstEntered)
			<-releaseFirst
		}
		return strconv.Itoa(int(n)), nil
	})
	refs := captureMembers(t, w, "inst.1", projectCaptureSource(source, "left.", true), projectCaptureSource(source, "right.", true))
	parent := context.Background()
	type captureResult struct {
		cut *tree.TreeCut
		err error
	}
	done := make(chan captureResult, 1)
	go func() {
		cut, err := w.tree.Capture(parent, tree.CutOptions{})
		done <- captureResult{cut, err}
	}()
	<-firstEntered
	// Bind takes the registry's lock while the first reader is still running.
	_, bindErr := w.tree.Registry.Bind("ns_a", "inst.1", 1)
	second, err := w.tree.Capture(parent, tree.CutOptions{})
	close(releaseFirst)
	first := <-done
	if bindErr != nil || err != nil || first.err != nil {
		t.Fatalf("bind = %v, overlapping captures = %v, %v", bindErr, first.err, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("overlapping captures acquired %d samples", calls.Load())
	}
	for i, cut := range []*tree.TreeCut{first.cut, second} {
		for j, ref := range refs {
			got := readCaptured(t, cut, parent, ref)
			want := []string{"left.", "right."}[j] + strconv.Itoa(i+1)
			if !got.Pinned || string(got.Encoded) != want {
				t.Fatalf("overlapping capture %d = %+v, want %s", i+1, got, want)
			}
		}
		if err := cut.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCaptureScopeIsolatedDuringNestedCapture(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	type nestedKey struct{}
	var calls int
	var inner *tree.TreeCut
	source := driver.OncePerCapture(func(ctx context.Context) (string, error) {
		calls++
		if ctx.Value(nestedKey{}) != nil {
			return "2", nil
		}
		var err error
		inner, err = w.tree.Capture(context.WithValue(ctx, nestedKey{}, true), tree.CutOptions{})
		return "1", err
	})
	refs := captureMembers(t, w, "inst.1", projectCaptureSource(source, "left.", true), projectCaptureSource(source, "right.", true))
	outer := captureFrom(t, w, ctx)
	if inner == nil || inner.ID() == outer.ID() || calls != 2 {
		t.Fatalf("nested capture = %v, source calls = %d", inner != nil, calls)
	}
	for i, cut := range []*tree.TreeCut{outer, inner} {
		for j, ref := range refs {
			got := readCaptured(t, cut, ctx, ref)
			want := []string{"left.", "right."}[j] + strconv.Itoa(i+1)
			if !got.Pinned || string(got.Encoded) != want {
				t.Fatalf("nested capture %d = %+v, want %s", i+1, got, want)
			}
		}
	}
	if err := inner.Close(); err != nil {
		t.Fatal(err)
	}
}
