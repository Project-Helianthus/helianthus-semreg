package host

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const admissionKind = "synthetic.admission"

type admissionAttempt struct {
	callback int
	hold     bool
	startErr error
	seen     chan life.NativeStart
	release  chan struct{}
	returned chan struct{}
	loss     chan struct{}
	stopped  atomic.Int32
	mu       sync.Mutex
	tx       driver.PublicationTransaction
}

func (a *admissionAttempt) Start(ctx context.Context, session driver.Session) error {
	start, _ := life.NativeStartFromContext(ctx)
	a.seen <- start
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-a.release:
	}
	if a.hold {
		tx, err := session.Publisher().Begin(ctx)
		if err != nil {
			return err
		}
		a.mu.Lock()
		a.tx = tx
		a.mu.Unlock()
	}
	return a.startErr
}

func (a *admissionAttempt) TerminalFailure() <-chan struct{} {
	close(a.returned)
	return a.loss
}

func (*admissionAttempt) FenceWithdrawal() {}

func (a *admissionAttempt) Stop(ctx context.Context) driver.CloseReport {
	a.stopped.Add(1)
	a.mu.Lock()
	tx := a.tx
	a.mu.Unlock()
	var err error
	if tx != nil {
		err = tx.Abort(ctx)
	}
	return driver.CloseReport{Confirmed: err == nil, Err: err}
}

type admissionFactory struct {
	attempts   chan *admissionAttempt
	retryDelay time.Duration
}

func (*admissionFactory) Descriptor() driver.Descriptor {
	return driver.Descriptor{Kinds: []driver.DriverKind{admissionKind}}
}

func (f *admissionFactory) Plan(cfg driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{
		Driver: admissionKind, Instance: driver.InstanceKey(cfg.Instance),
		RetryPolicy: driver.RetryPolicy{JitterRatio: -1, Persistent: driver.PersistentRetry{
			Enabled: true, InitialDelay: f.retryDelay, MaxDelay: 2 * f.retryDelay,
		}},
	}}, nil
}

func (f *admissionFactory) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	select {
	case attempt := <-f.attempts:
		return attempt, nil
	default:
		return nil, errors.New("unexpected synthetic attempt")
	}
}

type admissionRetryError struct{}

func (admissionRetryError) Error() string   { return "synthetic retryable start failure" }
func (admissionRetryError) Retryable() bool { return true }

func openAdmissionHost(t *testing.T, ctx context.Context, callbacks ...int) (*Site, []*admissionAttempt, life.Ref) {
	t.Helper()
	return openAdmissionHostWithRetry(t, ctx, 10*time.Millisecond, callbacks...)
}

func openAdmissionHostWithRetry(t *testing.T, ctx context.Context, delay time.Duration, callbacks ...int) (*Site, []*admissionAttempt, life.Ref) {
	t.Helper()
	factory := &admissionFactory{attempts: make(chan *admissionAttempt, len(callbacks)), retryDelay: delay}
	attempts := make([]*admissionAttempt, 0, len(callbacks))
	for _, callback := range callbacks {
		attempt := &admissionAttempt{
			callback: callback, seen: make(chan life.NativeStart, 1), release: make(chan struct{}),
			returned: make(chan struct{}), loss: make(chan struct{}),
		}
		factory.attempts <- attempt
		attempts = append(attempts, attempt)
	}
	ref := life.Ref{Driver: admissionKind, Instance: "fixture"}
	site, err := Open(ctx, Config{
		StateDir: t.TempDir(), Instances: []InstanceConfig{{Kind: ref.Driver, Instance: ref.Instance, Enabled: true}},
	}, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return site, attempts, ref
}

func readAdmissionWitness(t *testing.T, ctx context.Context, attempt *admissionAttempt) life.NativeStart {
	t.Helper()
	select {
	case start := <-attempt.seen:
		return start
	case <-ctx.Done():
		t.Fatalf("waiting for synthetic callback %d: %v", attempt.callback, ctx.Err())
		return life.NativeStart{}
	}
}

func waitAdmissionHostState(t *testing.T, ctx context.Context, site *Site, ref life.Ref, state life.ObservedState) life.Status {
	t.Helper()
	for {
		status, changed, err := site.Watch(ref)
		if err != nil {
			t.Fatal(err)
		}
		if status.ObservedState == state {
			return status
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("waiting for %s: last status %+v", state, status)
		}
	}
}

func TestHostNativeAdmissionCorrelatesExactStartAcrossRecoveries(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHost(t, ctx, 101, 401, 807, 1299, 2003, 3801)
	attempts[2].hold = true
	attempts[3].startErr = admissionRetryError{}
	var observation life.AdmissionObservation
	if err := site.Start(life.WithAdmissionObservation(ctx, &observation)); err != nil {
		t.Fatal(err)
	}

	byCallback := make(map[int]life.NativeStart, len(attempts))
	collectStart := func(index int) life.NativeStart {
		attempt := attempts[index]
		start := readAdmissionWitness(t, ctx, attempt)
		if start.InstanceID != ref.ID() || start.Epoch == "" || start.HostGeneration == 0 {
			t.Fatalf("native callback %d identity = %+v", attempt.callback, start)
		}
		for callback, other := range byCallback {
			if start == other {
				t.Fatalf("callbacks %d and %d share an identity", callback, attempt.callback)
			}
		}
		byCallback[attempt.callback] = start
		waitAdmissionHostState(t, ctx, site, ref, life.ObservedStarting)
		close(attempt.release)
		return start
	}
	first := collectStart(0)
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	initial := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	close(attempts[0].loss)
	collectStart(1)
	waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	close(attempts[1].loss)
	collectStart(2)
	select {
	case <-attempts[2].returned:
	case <-ctx.Done():
		t.Fatal("held Start did not return successfully")
	}
	close(attempts[2].loss)
	collectStart(3)
	latest := collectStart(4)
	running := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	for callback, start := range byCallback {
		if start.Epoch != initial.Epoch || start.HostGeneration != initial.Generation {
			t.Fatalf("callback %d escaped original host lifetime %+v: %+v", callback, initial, start)
		}
	}
	if running.Epoch != first.Epoch || running.Generation != first.HostGeneration || latest == first {
		t.Fatalf("running replacement = %+v, initial start = %+v, replacement = %+v", running, first, latest)
	}

	// No consumer reads occurred while the first five starts ran.
	initialPage := observation.Read(0)
	want := []life.AdmissionEvent{}
	appendEvents := func(index int, kinds ...life.AdmissionEventKind) {
		for _, kind := range kinds {
			want = append(want, life.AdmissionEvent{Kind: kind, Start: byCallback[attempts[index].callback]})
		}
	}
	appendSchedule := func(index, ordinal int) {
		t.Helper()
		if len(initialPage.Events) <= len(want) || initialPage.Events[len(want)].NextAttemptUTC.IsZero() {
			t.Fatalf("start %d did not retain its schedule: %+v", index, initialPage)
		}
		want = append(want, life.AdmissionEvent{Kind: life.NativeRetryScheduled, Start: byCallback[attempts[index].callback],
			NextAttempt: ordinal, NextAttemptUTC: initialPage.Events[len(want)].NextAttemptUTC})
	}
	appendEvents(0, life.NativeStarted, life.NativeAdmitted, life.NativeLost, life.NativeRetired)
	appendSchedule(0, 1)
	appendEvents(1, life.NativeStarted, life.NativeAdmitted, life.NativeLost, life.NativeRetired)
	appendSchedule(1, 1)
	appendEvents(2, life.NativeStarted, life.NativeLost, life.NativeRetired)
	appendSchedule(2, 2)
	appendSchedule(3, 3)
	appendEvents(4, life.NativeStarted, life.NativeAdmitted)
	if initialPage.Gap || !reflect.DeepEqual(initialPage.Events, want) {
		t.Fatalf("initial evidence = %s, want %s", admissionEventSummary(initialPage.Events, byCallback), admissionEventSummary(want, byCallback))
	}

	waitForNativeObservationDecision(t, ctx, site, ref, life.MethodRestart, running.DesiredRevision, life.DesiredRunning)
	restarted := collectStart(5)
	running = waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	if restarted.Epoch == latest.Epoch || restarted.Epoch != running.Epoch || restarted.HostGeneration != running.Generation {
		t.Fatalf("restart identity = %+v, status = %+v, predecessor = %+v", restarted, running, latest)
	}
	close(attempts[4].loss)
	close(attempts[3].loss)
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}

	want = nil
	appendEvents(4, life.NativeRetired)
	appendEvents(5, life.NativeStarted, life.NativeAdmitted, life.NativeRetired)
	later := observation.Read(initialPage.Next)
	if later.Gap || !reflect.DeepEqual(later.Events, want) {
		t.Fatalf("later evidence = %s, want %s", admissionEventSummary(later.Events, byCallback), admissionEventSummary(want, byCallback))
	}
	for _, attempt := range attempts {
		if stops := attempt.stopped.Load(); stops != 1 {
			t.Fatalf("callback %d stopped %d times, want one", attempt.callback, stops)
		}
	}
}

func TestHostNativeAdmissionStopFencesLateLoss(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHost(t, ctx, 101)
	var observation life.AdmissionObservation
	if err := site.Start(life.WithAdmissionObservation(ctx, &observation)); err != nil {
		t.Fatal(err)
	}
	start := readAdmissionWitness(t, ctx, attempts[0])
	close(attempts[0].release)
	running := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	if _, err := site.SetDesired(ctx, ref, life.MethodStop, running.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	waitAdmissionHostState(t, ctx, site, ref, life.ObservedStopped)
	close(attempts[0].loss)
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	want := []life.AdmissionEvent{
		{Kind: life.NativeStarted, Start: start}, {Kind: life.NativeAdmitted, Start: start}, {Kind: life.NativeRetired, Start: start},
	}
	if got := observation.Read(0); got.Gap || !reflect.DeepEqual(got.Events, want) {
		t.Fatalf("evidence after STOP and late loss = %+v, want %+v", got, want)
	}
}

func admissionEventSummary(events []life.AdmissionEvent, starts map[int]life.NativeStart) string {
	var summary []string
	for _, event := range events {
		callback := 0
		for number, start := range starts {
			if start == event.Start {
				callback = number
				break
			}
		}
		summary = append(summary, fmt.Sprintf("%d:%s", callback, event.Kind))
	}
	return fmt.Sprint(summary)
}

func TestHostStartWithoutNativeAdmissionObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHost(t, ctx, 101)
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if start := readAdmissionWitness(t, ctx, attempts[0]); start != (life.NativeStart{}) {
		t.Fatalf("ordinary Start supplied native admission identity: %+v", start)
	}
	close(attempts[0].release)
	waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
}
