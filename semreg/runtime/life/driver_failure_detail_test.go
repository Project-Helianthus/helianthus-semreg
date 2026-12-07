package life

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type driverConfigRejection bool

func (driverConfigRejection) Error() string          { return "synthetic configuration rejection" }
func (e driverConfigRejection) ConfigRejected() bool { return bool(e) }

type driverStartFailure struct {
	detail    driver.FailureDetail
	retryable bool
}

func (driverStartFailure) Error() string                         { return "synthetic start failure" }
func (e driverStartFailure) Retryable() bool                     { return e.retryable }
func (e driverStartFailure) FailureDetail() driver.FailureDetail { return e.detail }

type legacyStartFailureDetail struct{ detail FailureDetail }

func (legacyStartFailureDetail) Error() string                  { return "synthetic legacy detail" }
func (e legacyStartFailureDetail) FailureDetail() FailureDetail { return e.detail }

type terminalDetailProbe struct {
	detail driver.FailureDetail
	reads  atomic.Int32
}

type driverTerminalDetailInstance struct {
	*failureInstanceDriver
	probe *terminalDetailProbe
}

func (i *driverTerminalDetailInstance) TerminalFailureDetail() driver.FailureDetail {
	i.probe.reads.Add(1)
	return i.probe.detail
}

type driverTerminalDetailFactory struct {
	failureFactory
	probe *terminalDetailProbe
}

func (f driverTerminalDetailFactory) Construct(ctx context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	inst, err := f.failureFactory.Construct(ctx, plan)
	if err != nil || f.probe == nil {
		return inst, err
	}
	return &driverTerminalDetailInstance{failureInstanceDriver: inst.(*failureInstanceDriver), probe: f.probe}, nil
}

func buildDriverFailureRig(t *testing.T, r *rig) chan struct{} {
	t.Helper()
	r.build("inc1", false)
	t.Cleanup(r.close)
	retry := make(chan struct{})
	r.sup.manager.wait = func(ctx context.Context, _ time.Duration) bool {
		select {
		case <-retry:
			return true
		case <-ctx.Done():
			return false
		}
	}
	return retry
}

func newDriverStartFailureRig(t *testing.T, errs ...error) (*rig, chan struct{}) {
	t.Helper()
	policy := driver.RetryPolicy{JitterRatio: -1, Persistent: driver.PersistentRetry{
		Enabled: true, InitialDelay: time.Second, MaxDelay: 4 * time.Second,
	}}
	r := single(t, policy, &startScript{startErrs: errs}, failureInstance)
	return r, buildDriverFailureRig(t, r)
}

func newDriverTerminalFailureRig(t *testing.T, policy driver.RetryPolicy, probe *terminalDetailProbe) (*rig, chan struct{}) {
	t.Helper()
	r := single(t, policy, nil, failureInstance)
	signal := make(chan struct{})
	r.set.Instances[0].factory = driverTerminalDetailFactory{
		failureFactory: failureFactory{testFactory: r.factory, signals: []chan struct{}{signal}},
		probe:          probe,
	}
	buildDriverFailureRig(t, r)
	return r, signal
}

func driverFailureFromList(t *testing.T, r *rig) DriverStatus {
	t.Helper()
	list := r.sup.service.List()
	if len(list.Drivers) != 1 || list.Drivers[0].InstanceID != ref(failureInstance).ID() {
		t.Fatalf("list drivers = %+v, want the synthetic driver", list.Drivers)
	}
	return list.Drivers[0]
}

func assertDriverFailureRetry(t *testing.T, r *rig, attempt int, class FailureClass, cause string) {
	t.Helper()
	assertProviderBackoff(t, r, attempt, time.Second<<uint(attempt-1))
	status := driverFailureFromList(t, r)
	if status.ObservedState != ObservedBackoff || status.NextAttempt != attempt ||
		status.LastFailureClass != class || status.LastFailureCause != cause {
		t.Fatalf("list retry %d = %+v, want BACKOFF with detail %q/%q", attempt, status, class, cause)
	}
}

func assertDriverFailureFinal(t *testing.T, r *rig, reason ReasonCode) {
	t.Helper()
	r.waitState(failureInstance, ObservedFailed)
	status := driverFailureFromList(t, r)
	if status.ObservedState != ObservedFailed || status.Reason != reason || status.NextAttempt != 0 ||
		!status.NextAttemptUTC.IsZero() || status.LastFailureClass != "" || status.LastFailureCause != "" {
		t.Fatalf("list status = %+v, want FAILED/%s with no retry or detail", status, reason)
	}
	for _, event := range r.sup.service.EventsSince(0).Events {
		if event.ObservedState == ObservedBackoff {
			t.Fatalf("final failure published BACKOFF: %+v", event)
		}
	}
	manager, _ := r.sup.manager.Snapshot(string(status.InstanceID))
	if manager.Retry != nil || manager.Reason.Retryable || r.factory.constructed() != 1 {
		t.Fatalf("manager = %+v, constructions = %d, want final failure after a single start", manager, r.factory.constructed())
	}
}

func TestStartFailureConfigRejectedIsConfigInvalid(t *testing.T) {
	t.Parallel()
	err := fmt.Errorf("starting: %w", errors.Join(&retryableError{"synthetic dependency failure"}, driverConfigRejection(true)))
	r, _ := newDriverStartFailureRig(t, err)
	r.start()
	assertDriverFailureFinal(t, r, ReasonConfigInvalid)
}

func TestStartFailureDetailReachesTheRetrySnapshot(t *testing.T) {
	t.Parallel()
	opening := driverStartFailure{driver.FailureDetail{Class: driver.FailureDialFailed, Cause: "connection refused"}, true}
	later := driverStartFailure{driver.FailureDetail{Class: driver.FailureTimeout, Cause: "handshake timed out"}, true}
	legacy := legacyStartFailureDetail{FailureDetail{Class: FailureOther, Cause: "legacy detail"}}
	r, retry := newDriverStartFailureRig(t,
		fmt.Errorf("starting: %w", errors.Join(opening, driverConfigRejection(false))),
		fmt.Errorf("retrying: %w", later),
		errors.Join(later, legacy),
	)
	r.start()
	assertDriverFailureRetry(t, r, 1, FailureDialFailed, "connection refused")
	releaseProviderRetry(t, retry)
	assertDriverFailureRetry(t, r, 2, FailureTimeout, "handshake timed out")
	releaseProviderRetry(t, retry)
	assertDriverFailureRetry(t, r, 3, FailureOther, "legacy detail")
	releaseProviderRetry(t, retry)
	status := r.waitState(failureInstance, ObservedRunning)
	if status.LastFailureClass != "" || status.LastFailureCause != "" {
		t.Fatalf("running status retained retry detail: %+v", status)
	}
}

func TestTerminalFailureDetailReachesTheRetrySnapshot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		probe *terminalDetailProbe
		class FailureClass
		cause string
	}{
		{"detail source", &terminalDetailProbe{detail: driver.FailureDetail{Class: driver.FailureTransportClosed, Cause: "connection lost"}}, FailureTransportClosed, "connection lost"},
		{"signal only", nil, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := driver.RetryPolicy{Budget: 1, InitialDelay: time.Second, JitterRatio: -1}
			r, signal := newDriverTerminalFailureRig(t, policy, tc.probe)
			r.start()
			monitor := waitProviderMonitor(t, r, 1)
			if tc.probe != nil && tc.probe.reads.Load() != 0 {
				t.Fatal("terminal detail was read before the signal closed")
			}
			close(signal)
			assertDriverFailureRetry(t, r, 1, tc.class, tc.cause)
			if tc.probe != nil && tc.probe.reads.Load() != 1 {
				t.Fatalf("terminal detail reads = %d, want one", tc.probe.reads.Load())
			}
			select {
			case <-monitor.done:
				if !monitor.reported {
					t.Fatal("admitted generation's failure was not reported")
				}
			case <-deadlineCtx(t).Done():
				t.Fatal("provider monitor did not settle")
			}
		})
	}
}

func TestDetailIsCarriedOnlyWithARetryableFailure(t *testing.T) {
	t.Parallel()
	detail := driver.FailureDetail{Class: driver.FailureOther, Cause: "synthetic failure detail"}
	t.Run("non-retryable start", func(t *testing.T) {
		r, _ := newDriverStartFailureRig(t, driverStartFailure{detail: detail})
		r.start()
		assertDriverFailureFinal(t, r, ReasonInternalError)
	})
	t.Run("terminal failure without retry policy", func(t *testing.T) {
		r, signal := newDriverTerminalFailureRig(t, driver.RetryPolicy{}, &terminalDetailProbe{detail: detail})
		r.start()
		close(signal)
		assertDriverFailureFinal(t, r, ReasonProviderUnavailable)
	})
}

func TestUnknownClassBecomesOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		class driver.FailureClass
		cause string
		want  FailureClass
	}{
		{"unknown class", "UNLISTED", "synthetic failure", FailureOther},
		{"cause only", "", "synthetic failure", FailureOther},
		{"class only", driver.FailureTimeout, "", FailureTimeout},
		{"empty detail", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := newDriverStartFailureRig(t, driverStartFailure{driver.FailureDetail{Class: tc.class, Cause: tc.cause}, true})
			r.start()
			assertDriverFailureRetry(t, r, 1, tc.want, tc.cause)
		})
	}
}

func TestCauseIsBoundedAndRedacted(t *testing.T) {
	t.Parallel()
	detail := driver.FailureDetail{Class: driver.FailureTimeout, Cause: "dial peer.invalid\n" + strings.Repeat("x", 200)}
	want := "dial <redacted> " + strings.Repeat("x", 144)
	t.Run("start failure", func(t *testing.T) {
		r, _ := newDriverStartFailureRig(t, driverStartFailure{detail, true})
		r.start()
		assertDriverFailureRetry(t, r, 1, FailureTimeout, want)
	})
	t.Run("terminal failure", func(t *testing.T) {
		policy := driver.RetryPolicy{Budget: 1, InitialDelay: time.Second, JitterRatio: -1}
		r, signal := newDriverTerminalFailureRig(t, policy, &terminalDetailProbe{detail: detail})
		r.start()
		close(signal)
		assertDriverFailureRetry(t, r, 1, FailureTimeout, want)
	})
}
