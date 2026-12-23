package life

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

var (
	refused = driver.FailureDetail{Class: driver.FailureDialFailed, Cause: "connection refused"}
	stalled = driver.FailureDetail{Class: driver.FailureTimeout, Cause: "handshake timed out"}
	dropped = driver.FailureDetail{Class: driver.FailureTransportClosed, Cause: "connection lost"}
)

func finalFailure(detail driver.FailureDetail) error { return driverStartFailure{detail: detail} }

func retryFailure(detail driver.FailureDetail) error {
	return driverStartFailure{detail: detail, retryable: true}
}

// terminalRig is a started-on-demand rig whose scheduled retries run at once.
func terminalRig(t *testing.T, policy driver.RetryPolicy, script *startScript) *rig {
	t.Helper()
	r := single(t, policy, script, failureInstance)
	r.build("inc1", false)
	r.sup.manager.wait = func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil }
	t.Cleanup(r.close)
	return r
}

// runningRig is a rig whose instances signal terminal failures; probe, when
// set, is their detail source.
func runningRig(t *testing.T, policy driver.RetryPolicy, script *startScript, probe *terminalDetailProbe, signals ...chan struct{}) *rig {
	t.Helper()
	r := single(t, policy, script, failureInstance)
	r.set.Instances[0].factory = driverTerminalDetailFactory{
		failureFactory: failureFactory{testFactory: r.factory, signals: signals},
		probe:          probe,
	}
	r.build("inc1", false)
	r.sup.manager.wait = func(ctx context.Context, _ time.Duration) bool { return ctx.Err() == nil }
	t.Cleanup(r.close)
	return r
}

func assertFailedWith(t *testing.T, r *rig, reason ReasonCode, detail driver.FailureDetail) Status {
	t.Helper()
	var st Status
	waitFor(t, "FAILED/"+string(reason), func() bool {
		st = r.status(failureInstance)
		return st.ObservedState == ObservedFailed && st.Reason == reason
	})
	if st.LastFailureClass != FailureClass(detail.Class) || st.LastFailureCause != detail.Cause ||
		st.NextAttempt != 0 || !st.NextAttemptUTC.IsZero() {
		t.Fatalf("status = %+v, want FAILED/%s with detail %q/%q and no retry", st, reason, detail.Class, detail.Cause)
	}
	return st
}

func assertNoDetail(t *testing.T, r *rig, state ObservedState) {
	t.Helper()
	st := r.waitState(failureInstance, state)
	if st.LastFailureClass != "" || st.LastFailureCause != "" {
		t.Fatalf("%s status carries a failure detail: %+v", state, st)
	}
}

func TestFailedStartKeepsItsDetail(t *testing.T) {
	t.Parallel()
	legacy := legacyStartFailureDetail{FailureDetail{Class: FailureOther, Cause: "host detail"}}
	for _, tc := range []struct {
		name   string
		err    error
		reason ReasonCode
		want   driver.FailureDetail
	}{
		{"detail", finalFailure(refused), ReasonInternalError, refused},
		{"wrapped", fmt.Errorf("starting: %w", finalFailure(stalled)), ReasonInternalError, stalled},
		{"rejected configuration", errors.Join(finalFailure(refused), driverConfigRejection(true)), ReasonConfigInvalid, refused},
		{"host detail first", errors.Join(finalFailure(refused), legacy), ReasonInternalError,
			driver.FailureDetail{Class: driver.FailureOther, Cause: "host detail"}},
		{"retryable without a retry policy", retryFailure(dropped), ReasonInternalError, dropped},
		{"unknown class", finalFailure(driver.FailureDetail{Class: "UNLISTED", Cause: "synthetic failure"}), ReasonInternalError,
			driver.FailureDetail{Class: driver.FailureOther, Cause: "synthetic failure"}},
		{"cause only", finalFailure(driver.FailureDetail{Cause: "synthetic failure"}), ReasonInternalError,
			driver.FailureDetail{Class: driver.FailureOther, Cause: "synthetic failure"}},
		{"class only", finalFailure(driver.FailureDetail{Class: driver.FailureTimeout}), ReasonInternalError,
			driver.FailureDetail{Class: driver.FailureTimeout}},
		{"empty detail", finalFailure(driver.FailureDetail{}), ReasonInternalError, driver.FailureDetail{}},
		{"error without detail", errors.New("synthetic start failure"), ReasonInternalError, driver.FailureDetail{}},
		{"retryable without detail", &retryableError{"synthetic start failure"}, ReasonInternalError, driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := terminalRig(t, driver.RetryPolicy{}, &startScript{startErrs: []error{tc.err}})
			r.start()
			assertFailedWith(t, r, tc.reason, tc.want)
		})
	}
}

func TestLastRetryDetailIsKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		last error
		want driver.FailureDetail
	}{
		{"budget used", retryFailure(dropped), dropped},
		{"budget used without detail", &retryableError{"synthetic start failure"}, driver.FailureDetail{}},
		{"final error", finalFailure(dropped), dropped},
		{"final error without detail", errors.New("synthetic start failure"), driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			policy := driver.RetryPolicy{Budget: 2, InitialDelay: time.Second, JitterRatio: -1}
			r := terminalRig(t, policy, &startScript{startErrs: []error{retryFailure(refused), retryFailure(stalled), tc.last}})
			r.start()
			assertFailedWith(t, r, ReasonInternalError, tc.want)
			if n := r.factory.constructed(); n != 3 {
				t.Fatalf("constructions = %d, want 3", n)
			}
		})
	}
}

// Under a persistent policy the generation is admitted into the native
// recovery, so the final failure reaches the status as a native observation.
func TestRecoveryThatEndsFailedKeepsTheLastDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		last error
		want driver.FailureDetail
	}{
		{"with detail", finalFailure(stalled), stalled},
		{"without detail", errors.New("synthetic start failure"), driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, retry := newDriverStartFailureRig(t, retryFailure(refused), tc.last)
			r.start()
			assertDriverFailureRetry(t, r, 1, FailureDialFailed, refused.Cause)
			releaseProviderRetry(t, retry)
			assertFailedWith(t, r, ReasonInternalError, tc.want)
		})
	}
}

func TestUnconfirmedCloseAfterAFailedStartKeepsTheDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want driver.FailureDetail
	}{
		{"with detail", finalFailure(refused), refused},
		{"retryable", retryFailure(stalled), stalled},
		{"without detail", errors.New("synthetic start failure"), driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := terminalRig(t, driver.RetryPolicy{Budget: 1}, &startScript{
				startErrs: []error{tc.err}, stopReport: &driver.CloseReport{},
			})
			r.start()
			if st := assertFailedWith(t, r, ReasonCloseUnconfirmed, tc.want); !st.SafetyQuarantined {
				t.Fatalf("status = %+v, want quarantined", st)
			}
		})
	}
}

func TestUnconfirmedCloseAfterARestartKeepsTheNewDetail(t *testing.T) {
	t.Parallel()
	script := &startScript{startErrs: []error{finalFailure(refused), finalFailure(stalled)}}
	r := terminalRig(t, driver.RetryPolicy{}, script)
	r.start()
	assertFailedWith(t, r, ReasonInternalError, refused)
	script.stopReport = &driver.CloseReport{}
	r.decide(failureInstance, MethodRestart)
	assertFailedWith(t, r, ReasonCloseUnconfirmed, stalled)
}

// An unconfirmed withdrawal leaves the failed start's cleanup stalled; the
// status keeps the start's detail.
func TestStalledCleanupKeepsTheDetail(t *testing.T) {
	t.Parallel()
	r := terminalRig(t, driver.RetryPolicy{}, &startScript{startErrs: []error{finalFailure(refused)}})
	r.pub.withdrawErr = errors.New("synthetic withdrawal failure")
	r.start()
	assertFailedWith(t, r, ReasonRetryExhausted, refused)
}

func TestFailureWhileRunningKeepsTheDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		probe *terminalDetailProbe
		want  driver.FailureDetail
	}{
		{"detail source", &terminalDetailProbe{detail: dropped}, dropped},
		{"signal only", nil, driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			signal := make(chan struct{})
			r := runningRig(t, driver.RetryPolicy{}, nil, tc.probe, signal)
			r.start()
			assertNoDetail(t, r, ObservedRunning)
			waitProviderMonitor(t, r, 1)
			close(signal)
			assertFailedWith(t, r, ReasonProviderUnavailable, tc.want)
			if tc.probe != nil && tc.probe.reads.Load() != 1 {
				t.Fatalf("terminal detail reads = %d, want one", tc.probe.reads.Load())
			}
			r.decide(failureInstance, MethodStop)
			assertNoDetail(t, r, ObservedStopped)
		})
	}
}

func TestReplacementOfARunningFailureThatEndsFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		script *startScript
		reason ReasonCode
		want   driver.FailureDetail
	}{
		{"budget used", &startScript{startErrs: []error{nil, retryFailure(stalled)}}, ReasonRetryExhausted, stalled},
		{"budget used without detail", &startScript{startErrs: []error{nil, &retryableError{"synthetic start failure"}}}, ReasonRetryExhausted, driver.FailureDetail{}},
		{"final error", &startScript{startErrs: []error{nil, finalFailure(stalled)}}, ReasonInternalError, stalled},
		// The predecessor cannot be closed, so no start follows the failure.
		{"unconfirmed close", &startScript{stopReport: &driver.CloseReport{}}, ReasonCloseUnconfirmed, dropped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			first, second := make(chan struct{}), make(chan struct{})
			policy := driver.RetryPolicy{Budget: 1, InitialDelay: time.Second, JitterRatio: -1}
			r := runningRig(t, policy, tc.script, &terminalDetailProbe{detail: dropped}, first, second)
			r.start()
			waitProviderMonitor(t, r, 1)
			close(first)
			assertFailedWith(t, r, tc.reason, tc.want)
		})
	}
}

func TestUnconfirmedStopAfterARunningFailureKeepsTheDetail(t *testing.T) {
	t.Parallel()
	signal := make(chan struct{})
	script := &startScript{stopReport: &driver.CloseReport{}}
	r := runningRig(t, driver.RetryPolicy{}, script, &terminalDetailProbe{detail: dropped}, signal)
	r.start()
	waitProviderMonitor(t, r, 1)
	close(signal)
	assertFailedWith(t, r, ReasonProviderUnavailable, dropped)
	r.decide(failureInstance, MethodStop)
	assertFailedWith(t, r, ReasonCloseUnconfirmed, dropped)
}

// A STOP accepted before the reconciler applied the running failure drops the
// queued observation, not the failure's detail.
func TestStopBeforeTheFailureIsPublishedKeepsTheDetail(t *testing.T) {
	t.Parallel()
	f := newFixture(t, svcOpts{drivers: enabled(string(nativeDriver))})
	corr := nativeLive(t, f)
	d := f.svc.drivers[nativeDriver]
	d.mu.Lock()
	d.deciding++ // holds the reconciler off, as an in-flight decision does
	d.mu.Unlock()
	if !f.svc.ObserveNative(corr, NativeObservation{State: ObservedFailed, Reason: ReasonProviderUnavailable,
		FailureClass: FailureTransportClosed, FailureCause: "connection lost"}) {
		t.Fatal("observation refused")
	}
	d.mu.Lock()
	d.native = nil // the accepted slot drops it
	d.deciding--
	d.mu.Unlock()
	f.svc.observe(d, observation{state: ObservedFailed, reason: ReasonCloseUnconfirmed, quarantined: true})
	got := f.status(nativeDriver)
	if got.LastFailureClass != FailureTransportClosed || got.LastFailureCause != "connection lost" {
		t.Fatalf("status = %+v, want the running failure's detail", got)
	}
}

// A loss while the admission hold still waits for a staged publication.
func TestProviderLossDuringAdmissionKeepsTheDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stop   *driver.CloseReport
		reason ReasonCode
	}{
		{"confirmed close", nil, ReasonProviderUnavailable},
		{"unconfirmed close", &driver.CloseReport{}, ReasonCloseUnconfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			signal, stage := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(stage) })
			probe := &terminalDetailProbe{detail: dropped}
			r := runningRig(t, driver.RetryPolicy{}, &startScript{stage: stage, stopReport: tc.stop}, probe, signal)
			close(signal)
			r.start()
			assertFailedWith(t, r, tc.reason, dropped)
			if probe.reads.Load() != 1 {
				t.Fatalf("terminal detail reads = %d, want one", probe.reads.Load())
			}
		})
	}
}

func TestSuccessfulStartClearsTheDetail(t *testing.T) {
	t.Parallel()
	script := &startScript{startErrs: []error{finalFailure(refused)}}
	r := terminalRig(t, driver.RetryPolicy{}, script)
	r.start()
	assertFailedWith(t, r, ReasonInternalError, refused)
	r.decide(failureInstance, MethodRestart)
	assertNoDetail(t, r, ObservedRunning)
	// A later unconfirmed close follows no failure.
	script.stopReport = &driver.CloseReport{}
	r.decide(failureInstance, MethodStop)
	assertFailedWith(t, r, ReasonCloseUnconfirmed, driver.FailureDetail{})
}

func TestNewStartReplacesTheEarlierDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second error
		want   driver.FailureDetail
	}{
		{"other detail", finalFailure(stalled), stalled},
		{"no detail", errors.New("synthetic start failure"), driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := terminalRig(t, driver.RetryPolicy{}, &startScript{startErrs: []error{finalFailure(refused), tc.second}})
			r.start()
			first := assertFailedWith(t, r, ReasonInternalError, refused)
			r.decide(failureInstance, MethodRestart)
			waitFor(t, "the restarted instance to fail", func() bool {
				st := r.status(failureInstance)
				return st.ObservedState == ObservedFailed && st.Epoch != first.Epoch
			})
			assertFailedWith(t, r, ReasonInternalError, tc.want)
		})
	}
}

func TestHostRestartShowsTheNewStartsDetail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		second error
		want   driver.FailureDetail
	}{
		{"other detail", finalFailure(stalled), stalled},
		{"no detail", errors.New("synthetic start failure"), driver.FailureDetail{}},
		{"success", nil, driver.FailureDetail{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			open := func() ControlStore {
				store, err := OpenFileStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				return store
			}
			r := terminalRig(t, driver.RetryPolicy{}, &startScript{startErrs: []error{finalFailure(refused), tc.second}})
			r.store = open()
			r.build("inc1", false)
			r.start()
			assertFailedWith(t, r, ReasonInternalError, refused)
			r.close()
			r.store = open()
			r.build("inc2", false)
			r.start()
			if tc.second == nil {
				assertNoDetail(t, r, ObservedRunning)
				return
			}
			assertFailedWith(t, r, ReasonInternalError, tc.want)
		})
	}
}

func TestFailedDetailIsBoundedAndRedacted(t *testing.T) {
	t.Parallel()
	detail := driver.FailureDetail{Class: driver.FailureTimeout, Cause: "dial peer.invalid\n" + strings.Repeat("x", 200)}
	want := driver.FailureDetail{Class: driver.FailureTimeout, Cause: "dial <redacted> " + strings.Repeat("x", 144)}
	t.Run("start failure", func(t *testing.T) {
		r := terminalRig(t, driver.RetryPolicy{}, &startScript{startErrs: []error{finalFailure(detail)}})
		r.start()
		assertFailedWith(t, r, ReasonInternalError, want)
	})
	t.Run("running failure", func(t *testing.T) {
		signal := make(chan struct{})
		r := runningRig(t, driver.RetryPolicy{}, nil, &terminalDetailProbe{detail: detail}, signal)
		r.start()
		waitProviderMonitor(t, r, 1)
		close(signal)
		assertFailedWith(t, r, ReasonProviderUnavailable, want)
	})
}

// The outer budget can end while the native owner is still retrying: the
// executor's error then carries the last failure.
func TestExecutorStartCutDuringRetriesKeepsTheDetail(t *testing.T) {
	t.Parallel()
	policy := driver.RetryPolicy{Budget: 1, InitialDelay: time.Second, JitterRatio: -1}
	r := single(t, policy, &startScript{startErrs: []error{retryFailure(refused)}}, failureInstance)
	buildDriverFailureRig(t, r)
	id := ref(failureInstance).ID()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- r.sup.byID[id].executor.Start(ctx, LifecycleCorrelation{InstanceID: id, Epoch: makeEpoch("inc1", id, 1), Generation: 1})
	}()
	waitFor(t, "the native retry to be scheduled", func() bool {
		snapshot, _ := r.sup.manager.Snapshot(string(id))
		return snapshot.ObservedState == ObservedBackoff
	})
	cancel()
	select {
	case err := <-result:
		want := FailureDetail{Class: FailureDialFailed, Cause: refused.Cause}
		if got := errorFailureDetail(err); got != want || !errors.Is(err, context.Canceled) {
			t.Fatalf("Start = %v with detail %+v, want canceled with %+v", err, got, want)
		}
	case <-deadlineCtx(t).Done():
		t.Fatal("Start did not return")
	}
}

func TestNativeFailureDetailStates(t *testing.T) {
	t.Parallel()
	failed := NativeObservation{State: ObservedFailed, Reason: ReasonProviderUnavailable,
		FailureClass: FailureDialFailed, FailureCause: "connection refused"}
	if !nativeObservable(failed) {
		t.Fatalf("FAILED with a detail refused: %+v", failed)
	}
	causeOnly := failed
	causeOnly.FailureClass = ""
	if nativeObservable(causeOnly) {
		t.Fatalf("a cause without a class accepted: %+v", causeOnly)
	}
	for _, obs := range []NativeObservation{
		{State: ObservedRunning, Reason: ReasonNone},
		{State: ObservedDegraded, Reason: ReasonCapabilityDegraded},
		{State: ObservedStarting, Reason: ReasonStartRequested},
	} {
		obs.FailureClass, obs.FailureCause = failed.FailureClass, failed.FailureCause
		if nativeObservable(obs) {
			t.Fatalf("%s with a detail accepted", obs.State)
		}
	}
}
