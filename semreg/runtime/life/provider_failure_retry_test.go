package life

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const providerRetryDelay = time.Second

func newProviderRetryRig(t *testing.T, policy driver.RetryPolicy, startErrs []error, signals ...chan struct{}) (*rig, chan struct{}) {
	t.Helper()
	r := single(t, policy, &startScript{startErrs: startErrs}, failureInstance)
	r.set.Instances[0].factory = failureFactory{testFactory: r.factory, signals: signals}
	r.build("inc1", false)
	t.Cleanup(r.close)
	r.sup.manager.drivers[string(ref(failureInstance).ID())].cfg.Capabilities = []Capability{CapabilityRead}
	retry := make(chan struct{})
	r.sup.manager.wait = func(ctx context.Context, _ time.Duration) bool {
		select {
		case <-retry:
			return true
		case <-ctx.Done():
			return false
		}
	}
	return r, retry
}

func releaseProviderRetry(t *testing.T, retry chan<- struct{}) {
	t.Helper()
	select {
	case retry <- struct{}{}:
	case <-deadlineCtx(t).Done():
		t.Fatal("no provider retry was waiting")
	}
}

func assertProviderBackoff(t *testing.T, r *rig, attempt int, delay time.Duration) {
	t.Helper()
	var status Status
	waitFor(t, "provider backoff", func() bool {
		status = r.status(failureInstance)
		return status.ObservedState == ObservedFailed ||
			(status.ObservedState == ObservedBackoff && status.NextAttempt >= attempt)
	})
	due := r.clock.Now().Add(delay)
	if status.ObservedState != ObservedBackoff || status.Reason != ReasonRetryScheduled ||
		status.NextAttempt != attempt || !status.NextAttemptUTC.Equal(due) {
		t.Fatalf("provider retry = %+v, want BACKOFF/RETRY_SCHEDULED attempt %d due %v", status, attempt, due)
	}
}

func TestProviderFailureRetriesEachAdmittedGeneration(t *testing.T) {
	first, second := make(chan struct{}), make(chan struct{})
	r, retry := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}, nil, first, second, nil)
	r.start()
	id := string(ref(failureInstance).ID())
	for i, signal := range []chan struct{}{first, second} {
		before, _ := r.sup.manager.Snapshot(id)
		if before.ObservedState != ObservedRunning || len(before.EffectiveCapabilities) != 1 || before.EffectiveCapabilities[0] != CapabilityRead {
			t.Fatalf("before provider failure = %+v", before)
		}
		monitor := waitProviderMonitor(t, r, before.Generation)
		close(signal)
		assertProviderBackoff(t, r, 1, providerRetryDelay)
		<-monitor.done
		if !monitor.reported {
			t.Fatalf("provider failure for native generation %d was refused", before.Generation)
		}
		waiting, _ := r.sup.manager.Snapshot(id)
		if len(waiting.EffectiveCapabilities) != 0 || r.factory.constructed() != i+1 {
			t.Fatalf("waiting = %+v, constructions = %d", waiting, r.factory.constructed())
		}
		instance := r.factory.instance(i)
		instance.mu.Lock()
		fenced := instance.fenced
		instance.mu.Unlock()
		if !fenced {
			t.Fatal("failed provider was not fenced")
		}
		if _, err := instance.session.Publisher().Begin(context.Background()); !errors.Is(err, fencedRefusal(instance.session)) {
			t.Fatalf("begin on failed provider = %v", err)
		}
		opened, withdrawn := r.pub.openedSessions(), r.pub.withdrawals()
		if len(opened) != i+1 || len(withdrawn) != i+1 || withdrawn[i] != opened[i] {
			t.Fatalf("parked retry: opened = %+v, withdrawn = %+v", opened, withdrawn)
		}
		releaseProviderRetry(t, retry)
		r.waitState(failureInstance, ObservedRunning)
		after, _ := r.sup.manager.Snapshot(id)
		if after.Generation <= before.Generation || r.factory.constructed() != i+2 ||
			len(after.EffectiveCapabilities) != 1 || after.EffectiveCapabilities[0] != CapabilityRead {
			t.Fatalf("replacement = %+v, constructions = %d", after, r.factory.constructed())
		}
		opened, withdrawn = r.pub.openedSessions(), r.pub.withdrawals()
		if len(opened) != i+2 || len(withdrawn) != i+1 || withdrawn[i] != opened[i] || instance.stopCount() != 1 {
			t.Fatalf("opened = %+v, withdrawn = %+v, teardown calls = %d", opened, withdrawn, instance.stopCount())
		}
	}
}

func TestProviderFailurePersistentRetrySeries(t *testing.T) {
	retryable := &retryableError{"replacement dependency unavailable"}
	for _, tc := range []struct {
		name      string
		startErrs []error
		attempts  int
		state     ObservedState
		reason    ReasonCode
	}{
		{"retryable starts", []error{nil, retryable, retryable}, 3, ObservedRunning, ReasonNone},
		{"terminal start", []error{nil, executorFailure(ReasonConfigInvalid, errors.New("replacement rejected"))}, 1, ObservedFailed, ReasonConfigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signal := make(chan struct{})
			policy := driver.RetryPolicy{JitterRatio: -1, Persistent: driver.PersistentRetry{
				Enabled: true, InitialDelay: providerRetryDelay, MaxDelay: 4 * providerRetryDelay,
			}}
			signals := make([]chan struct{}, tc.attempts+1)
			signals[0] = signal
			r, retry := newProviderRetryRig(t, policy, tc.startErrs, signals...)
			r.start()
			close(signal)
			for attempt := 1; attempt <= tc.attempts; attempt++ {
				assertProviderBackoff(t, r, attempt, providerRetryDelay<<uint(attempt-1))
				releaseProviderRetry(t, retry)
			}
			status := r.waitState(failureInstance, tc.state)
			if status.Reason != tc.reason || status.NextAttempt != 0 || !status.NextAttemptUTC.IsZero() || r.factory.constructed() != tc.attempts+1 {
				t.Fatalf("provider retry series ended at %+v with %d constructions", status, r.factory.constructed())
			}
		})
	}
}

func TestProviderFailureRetryStopsDuringBackoff(t *testing.T) {
	signal := make(chan struct{})
	r, _ := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}, nil, signal)
	r.start()
	close(signal)
	assertProviderBackoff(t, r, 1, providerRetryDelay)
	r.decide(failureInstance, MethodStop)
	status := r.waitState(failureInstance, ObservedStopped)
	if status.Reason != ReasonOperatorStopped || status.NextAttempt != 0 || !status.NextAttemptUTC.IsZero() {
		t.Fatalf("stopped during retry = %+v", status)
	}
	if err := r.sup.Close(deadlineCtx(t)); err != nil {
		t.Fatal(err)
	}
	opened, withdrawn := r.pub.openedSessions(), r.pub.withdrawals()
	if r.factory.constructed() != 1 || r.factory.instance(0).stopCount() != 1 ||
		len(opened) != 1 || len(withdrawn) != 1 || withdrawn[0].InstanceID != opened[0].InstanceID ||
		withdrawn[0].Epoch != opened[0].Epoch || withdrawn[0].Generation != opened[0].Generation {
		t.Fatalf("stopped retry: constructions = %d, opened = %+v, withdrawn = %+v", r.factory.constructed(), opened, withdrawn)
	}
}

func TestProviderFailureRetrySignalBeforeAdmission(t *testing.T) {
	signal := make(chan struct{})
	r, retry := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}, nil, signal, nil)
	id := string(ref(failureInstance).ID())
	managed := r.sup.manager.drivers[id]
	hold := managed.hooks.HoldAdmission
	managed.hooks.HoldAdmission = func(ctx context.Context, admission AdmissionHold) error {
		if !admission.Replacement {
			close(signal)
		}
		return hold(ctx, admission)
	}
	ctx := deadlineCtx(t)
	if err := r.sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	var snapshot Snapshot
	waitFor(t, "manager resolution of provider signal before admission", func() bool {
		snapshot, _ = r.sup.manager.Snapshot(id)
		return snapshot.ObservedState == ObservedBackoff || snapshot.ObservedState == ObservedFailed
	})
	if snapshot.ObservedState != ObservedBackoff || snapshot.Reason.Code != ReasonRetryScheduled {
		t.Fatalf("early provider signal = %+v", snapshot)
	}
	assertProviderBackoff(t, r, 1, providerRetryDelay)
	opened, withdrawn := r.pub.openedSessions(), r.pub.withdrawals()
	if len(opened) != 1 || len(withdrawn) != 1 || withdrawn[0] != opened[0] {
		t.Fatalf("early signal during backoff: opened = %+v, withdrawn = %+v", opened, withdrawn)
	}
	releaseProviderRetry(t, retry)
	if err := r.sup.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	r.waitState(failureInstance, ObservedRunning)
	opened, withdrawn = r.pub.openedSessions(), r.pub.withdrawals()
	if len(opened) != 2 || len(withdrawn) != 1 || withdrawn[0] != opened[0] {
		t.Fatalf("early signal: opened = %+v, withdrawn = %+v", opened, withdrawn)
	}
}
