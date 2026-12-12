package life

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestLossRetryObservationSeparatesAdmittedStarts(t *testing.T) {
	first, second := make(chan struct{}), make(chan struct{})
	policy := driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}
	r, retry := newProviderRetryRig(t, policy, nil, first, second)
	zone := time.FixedZone("fixture", 3600)
	r.sup.manager.now = func() time.Time { return r.clock.Now().In(zone) }
	ctx := deadlineCtx(t)
	var journal AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(ctx, &journal)); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	id := ref(failureInstance).ID()
	runtime := r.sup.byID[id].runtime
	var starts []NativeStart
	var want []AdmissionEvent
	for i, signal := range []chan struct{}{first, second} {
		before, _ := r.sup.manager.Snapshot(string(id))
		runtime.mu.Lock()
		start := runtime.nativeStart
		runtime.mu.Unlock()
		if start.InstanceID != id || start.Epoch == "" || start.HostGeneration == 0 || start.token == nil {
			t.Fatalf("start %d = %+v", i, start)
		}
		starts = append(starts, start)
		close(signal)
		assertProviderBackoff(t, r, 1, providerRetryDelay)
		waiting, _ := r.sup.manager.Snapshot(string(id))
		if waiting.Generation != before.Generation || waiting.Retry == nil ||
			waiting.Retry.Attempt != 1 || r.factory.constructed() != i+1 {
			t.Fatalf("parked retry %d = %+v", i, waiting)
		}
		want = append(want, admittedLossEvents(start, 1, waiting.Retry.NotBeforeUTC.UTC())...)
		if i == 0 {
			r.clock.advance(3 * providerRetryDelay)
			releaseProviderRetry(t, retry)
			r.waitState(failureInstance, ObservedRunning)
		}
	}
	a, b := starts[0], starts[1]
	if a == b || a.Epoch != b.Epoch || a.HostGeneration != b.HostGeneration {
		t.Fatalf("expected distinct native starts in the same lifetime: A=%+v B=%+v", a, b)
	}
	r.decide(failureInstance, MethodStop)
	stopped := r.waitState(failureInstance, ObservedStopped)
	if stopped.NextAttempt != 0 || !stopped.NextAttemptUTC.IsZero() || r.factory.constructed() != 2 {
		t.Fatalf("STOP did not cancel the second retry: %+v", stopped)
	}
	assertLossRetryEvents(t, &journal, want)
}

func admittedLossEvents(start NativeStart, attempt int, due time.Time) []AdmissionEvent {
	return []AdmissionEvent{
		{Kind: NativeStarted, Start: start},
		{Kind: NativeAdmitted, Start: start},
		{Kind: NativeLost, Start: start},
		{Kind: NativeRetired, Start: start},
		{Kind: NativeRetryScheduled, Start: start, NextAttempt: attempt, NextAttemptUTC: due},
	}
}

func assertLossRetryEvents(t *testing.T, journal *AdmissionObservation, want []AdmissionEvent) {
	t.Helper()
	if page := journal.Read(0); page.Gap || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("loss retry evidence = %+v, want %+v", page.Events, want)
	}
}

func TestLossRetryObservationRetainsTerminalLoss(t *testing.T) {
	signal := make(chan struct{})
	r, _ := newProviderRetryRig(t, driver.RetryPolicy{}, nil, signal)
	ctx := deadlineCtx(t)
	var journal AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(ctx, &journal)); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	runtime := r.sup.byID[ref(failureInstance).ID()].runtime
	runtime.mu.Lock()
	start := runtime.nativeStart
	runtime.mu.Unlock()
	close(signal)
	status := r.waitState(failureInstance, ObservedFailed)
	if status.Reason != ReasonProviderUnavailable || status.NextAttempt != 0 || !status.NextAttemptUTC.IsZero() {
		t.Fatalf("terminal loss = %+v", status)
	}
	assertLossRetryEvents(t, &journal, []AdmissionEvent{
		{Kind: NativeStarted, Start: start}, {Kind: NativeAdmitted, Start: start},
		{Kind: NativeLost, Start: start}, {Kind: NativeRetired, Start: start},
	})
}

func TestLossRetryObservationHeldLossWithoutCommitment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		reason    ReasonCode
		wantRetry bool
		rebind    func(*LifecycleCorrelation)
	}{
		{name: "exhausted", reason: ReasonRetryExhausted, wantRetry: true},
		{name: "unconfirmed close", reason: ReasonCloseUnconfirmed},
		{name: "fenced during withdrawal"},
		{name: "changed instance", rebind: func(c *LifecycleCorrelation) { c.InstanceID = ref("peer").ID() }},
		{name: "changed epoch", rebind: func(c *LifecycleCorrelation) { c.Epoch = "another.epoch" }},
		{name: "changed host generation", rebind: func(c *LifecycleCorrelation) { c.Generation++ }},
		{name: "changed sequence", rebind: func(c *LifecycleCorrelation) { c.Sequence++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, second := make(chan struct{}), make(chan struct{})
			close(first)
			close(second)
			policy := driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}
			r, retry := newProviderRetryRig(t, policy, nil, first, second)
			staged := make(chan struct{})
			defer close(staged)
			script := r.factory.script[driver.InstanceKey(failureInstance)]
			script.stage = staged
			if tc.reason == ReasonCloseUnconfirmed {
				script.stopReport = &driver.CloseReport{}
			}

			id := ref(failureInstance).ID()
			executor := r.sup.byID[id].executor
			managed := r.sup.manager.drivers[string(id)]
			witnesses := make(chan NativeStart, 2)
			hold := managed.hooks.HoldAdmission
			managed.hooks.HoldAdmission = func(ctx context.Context, admission AdmissionHold) error {
				executor.runtime.mu.Lock()
				start := executor.runtime.nativeStart
				executor.runtime.mu.Unlock()
				witnesses <- start
				return hold(ctx, admission)
			}
			withdrawing, release := make(chan struct{}), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			if tc.reason == "" {
				var once sync.Once
				r.pub.onWithdraw = func(LifecycleCorrelation) {
					once.Do(func() {
						close(withdrawing)
						<-release
					})
				}
			}

			ctx := deadlineCtx(t)
			var journal AdmissionObservation
			if err := r.sup.Start(WithAdmissionObservation(ctx, &journal)); err != nil {
				t.Fatal(err)
			}
			readStart := func() NativeStart {
				t.Helper()
				select {
				case start := <-witnesses:
					if start.InstanceID != id || start.Epoch == "" || start.HostGeneration == 0 || start.token == nil {
						t.Fatalf("held start = %+v", start)
					}
					return start
				case <-ctx.Done():
					t.Fatal("no held start")
					return NativeStart{}
				}
			}
			loss := func(start NativeStart) []AdmissionEvent {
				return []AdmissionEvent{
					{Kind: NativeStarted, Start: start}, {Kind: NativeLost, Start: start}, {Kind: NativeRetired, Start: start},
				}
			}
			a := readStart()
			want := loss(a)
			constructions := 1
			if tc.wantRetry {
				assertProviderBackoff(t, r, 1, providerRetryDelay)
				snapshot, _ := r.sup.manager.Snapshot(string(id))
				if snapshot.Retry == nil {
					t.Fatalf("first held loss did not schedule: %+v", snapshot)
				}
				want = append(want, AdmissionEvent{Kind: NativeRetryScheduled, Start: a,
					NextAttempt: snapshot.Retry.Attempt, NextAttemptUTC: snapshot.Retry.NotBeforeUTC.UTC()})
				releaseProviderRetry(t, retry)
				b := readStart()
				if a == b || a.Epoch != b.Epoch || a.HostGeneration != b.HostGeneration {
					t.Fatalf("held retries changed the outer lifetime or reused a start: A=%+v B=%+v", a, b)
				}
				want = append(want, loss(b)...)
				constructions++
			}
			if tc.reason == "" {
				select {
				case <-withdrawing:
				case <-ctx.Done():
					t.Fatal("held loss did not reach withdrawal")
				}
				assertLossRetryEvents(t, &journal, want)
				executor.mu.Lock()
				current := executor.current
				if tc.rebind == nil {
					executor.fenceLocked(current)
				} else {
					changed := current.corr
					tc.rebind(&changed)
					executor.runtime.bind(changed, current.fenceCh)
				}
				executor.mu.Unlock()
				if tc.rebind != nil {
					defer executor.runtime.bind(current.corr, current.fenceCh)
				}
				managed.mu.RLock()
				done := managed.activeAttempt.done
				managed.mu.RUnlock()
				unblock()
				select {
				case <-done:
				case <-ctx.Done():
					t.Fatal("fenced held loss did not settle")
				}
			} else {
				waitFor(t, "held loss to settle", func() bool {
					snapshot, _ := r.sup.manager.Snapshot(string(id))
					return snapshot.ObservedState == ObservedFailed && snapshot.Reason.Code == tc.reason &&
						snapshot.SafetyQuarantined == (tc.reason == ReasonCloseUnconfirmed)
				})
			}
			snapshot, _ := r.sup.manager.Snapshot(string(id))
			if snapshot.Retry != nil || r.factory.constructed() != constructions {
				t.Fatalf("unexpected retry after settlement: %+v, constructions=%d", snapshot, r.factory.constructed())
			}
			assertLossRetryEvents(t, &journal, want)
		})
	}
}

func TestLossRetryObservationIsolatesInstances(t *testing.T) {
	const peer = "peer"
	r := newRig(t, NewMemoryStore(), func(factory *testFactory) []InstanceConfig {
		factory.retry = driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}
		return instanceConfigs(factory, true, nil, failureInstance, peer)
	})
	r.build("inc1", false)
	t.Cleanup(r.close)
	r.sup.manager.wait = func(ctx context.Context, _ time.Duration) bool {
		<-ctx.Done()
		return false
	}
	ctx := deadlineCtx(t)
	var journal AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(ctx, &journal)); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}

	startFor := func(key string) NativeStart {
		runtime := r.sup.byID[ref(key).ID()].runtime
		runtime.mu.Lock()
		defer runtime.mu.Unlock()
		return runtime.nativeStart
	}
	lost, unaffected := startFor(failureInstance), startFor(peer)
	if lost.InstanceID != ref(failureInstance).ID() || unaffected.InstanceID != ref(peer).ID() {
		t.Fatalf("start identities of the two instances = %+v and %+v", lost, unaffected)
	}
	id := string(lost.InstanceID)
	before, _ := r.sup.manager.Snapshot(id)
	peerBefore, _ := r.sup.manager.Snapshot(string(unaffected.InstanceID))
	if before.Generation != peerBefore.Generation || before.ActiveOperation != peerBefore.ActiveOperation ||
		before.ObservedState != ObservedRunning || peerBefore.ObservedState != ObservedRunning {
		t.Fatalf("expected two running instances with matching native generations and operations: %+v, %+v", before, peerBefore)
	}
	cursor := journal.Read(0).Next
	if !r.sup.manager.ReportFailure(id, Correlation{Generation: before.Generation, Operation: before.ActiveOperation},
		Failure{Reason: Reason{Code: ReasonDependencyUnavailable, Retryable: true}}) {
		t.Fatal("manager refused the current failure")
	}
	assertProviderBackoff(t, r, 1, providerRetryDelay)
	peerAfter, _ := r.sup.manager.Snapshot(string(unaffected.InstanceID))
	if !reflect.DeepEqual(peerBefore, peerAfter) {
		t.Fatalf("peer changed after another instance lost its provider: %+v -> %+v", peerBefore, peerAfter)
	}
	want := admittedLossEvents(lost, 1, r.clock.Now().Add(providerRetryDelay).UTC())[2:]
	if page := journal.Read(cursor); page.Gap || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("instance-local loss evidence = %+v, want %+v", page.Events, want)
	}
}
