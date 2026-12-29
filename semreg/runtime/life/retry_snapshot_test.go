package life

// a lifecycle bridge admits a failed opening start into the
// persistent recovery only when the manager says that the scheduled retry
// belongs to a persistent series. RetrySnapshot.Persistent carries that: it
// is true for every retry of a series under a persistent policy, in the fast
// phase and after it, and false under a bounded policy.

import (
	"context"
	"testing"
	"time"

	contract "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// alwaysFailingRuntime fails every construction with a retryable error.
type alwaysFailingRuntime struct {
	persistentRuntime
	lastRetry     <-chan struct{}
	failLastRetry <-chan struct{}
}

func (r *alwaysFailingRuntime) Start(ctx context.Context) (uint64, error) {
	select {
	case <-r.lastRetry:
		select {
		case <-r.failLastRetry:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	default:
	}
	return 0, errPersistentDial
}

func (r *alwaysFailingRuntime) Replace(ctx context.Context) (uint64, error) {
	return r.Start(ctx)
}

func TestRetrySnapshotReportsThePersistentSeries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		persistent bool
		want       int
	}{
		{"persistent policy, fast and persistent phases", true, 5},
		{"bounded policy", false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "bus.primary"
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			schedules := make(chan Snapshot)
			runRetry := make(chan bool)
			lastRetry, failLastRetry := make(chan struct{}), make(chan struct{})
			var manager *Manager
			wait := func(ctx context.Context, _ time.Duration) bool {
				snapshot, _ := manager.Snapshot(id)
				select {
				case schedules <- snapshot:
				case <-ctx.Done():
					return false
				}
				select {
				case due := <-runRetry:
					return due && ctx.Err() == nil
				case <-ctx.Done():
					return false
				}
			}
			policy := contract.RetryPolicy{Budget: 2, InitialDelay: time.Second, MaxDelay: 2 * time.Second, JitterRatio: -1}
			if tc.persistent {
				policy.Persistent = contract.PersistentRetry{Enabled: true, InitialDelay: time.Second, MaxDelay: 4 * time.Second}
			}
			var err error
			manager, err = NewManager(ManagerConfig{
				Drivers: []ManagedConfig{{
					ID: id, Enabled: true, Runtime: &alwaysFailingRuntime{lastRetry: lastRetry, failLastRetry: failLastRetry},
					Capabilities: []Capability{CapabilityRead},
					ClassifyError: func(error) Failure {
						return Failure{Reason: Reason{Code: ReasonDependencyUnavailable, Retryable: true}}
					},
					Retry: policy,
				}},
				RetryWait: wait,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = manager.Shutdown(context.Background()) })
			if err := manager.Start(ctx, id); err != nil {
				t.Fatal(err)
			}
			for attempt := 1; attempt <= tc.want; attempt++ {
				select {
				case snapshot := <-schedules:
					schedule := snapshot.Retry
					if snapshot.ObservedState != ObservedBackoff || snapshot.Reason.Code != ReasonRetryScheduled ||
						schedule == nil || schedule.Attempt != attempt || schedule.Persistent != tc.persistent {
						t.Fatalf("retry %d = %s/%s %+v; want BACKOFF/RETRY_SCHEDULED, attempt %d with Persistent=%t",
							attempt, snapshot.ObservedState, snapshot.Reason.Code, schedule, attempt, tc.persistent)
					}
				case <-ctx.Done():
					snapshot, _ := manager.Snapshot(id)
					t.Fatalf("retry %d of %d was not scheduled: %s/%s", attempt, tc.want, snapshot.ObservedState, snapshot.Reason.Code)
				}
				if attempt == tc.want && !tc.persistent {
					// The old wait accepted this BACKOFF. Hold the final
					// failure until the next snapshot shows STARTING.
					close(lastRetry)
				}
				select {
				case runRetry <- !tc.persistent || attempt < tc.want:
				case <-ctx.Done():
					t.Fatalf("releasing retry %d: %v", attempt, ctx.Err())
				}
			}
			if tc.persistent {
				return
			}
			waitForState := func(want ObservedState, reason ReasonCode) {
				t.Helper()
				for {
					snapshot, changed, _ := manager.Watch(id)
					if snapshot.ObservedState == want {
						if snapshot.Reason.Code != reason {
							t.Fatalf("bounded series reached %s/%s; want %s/%s", snapshot.ObservedState, snapshot.Reason.Code, want, reason)
						}
						return
					}
					select {
					case extra := <-schedules:
						t.Fatalf("bounded series scheduled more than %d retries: %+v", tc.want, extra.Retry)
					case <-changed:
					case <-ctx.Done():
						t.Fatalf("bounded series reached %s/%s; want %s/%s", snapshot.ObservedState, snapshot.Reason.Code, want, reason)
					}
				}
			}
			waitForState(ObservedStarting, ReasonStartRequested)
			t.Log("final BACKOFF/RETRY_SCHEDULED advanced to STARTING/START_REQUESTED before exhaustion")
			close(failLastRetry)
			waitForState(ObservedFailed, ReasonRetryExhausted)
		})
	}
}
