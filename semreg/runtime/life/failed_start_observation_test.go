package life

import (
	"errors"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestFailedStartObservationSkipsTerminalAndUnconfirmedClose(t *testing.T) {
	for _, tt := range []struct {
		name       string
		err        error
		stopReport *driver.CloseReport
		reason     ReasonCode
	}{
		{"terminal", errors.New("terminal start"), nil, ReasonInternalError},
		{"unconfirmed close", &retryableError{"retryable start"}, &driver.CloseReport{}, ReasonCloseUnconfirmed},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1}, []error{tt.err}, nil)
			r.factory.script[driver.InstanceKey(failureInstance)].stopReport = tt.stopReport
			var journal AdmissionObservation
			if err := r.sup.Start(WithAdmissionObservation(deadlineCtx(t), &journal)); err != nil {
				t.Fatal(err)
			}
			status := r.waitState(failureInstance, ObservedFailed)
			if status.Reason != tt.reason || status.NextAttempt != 0 || r.factory.constructed() != 1 {
				t.Fatalf("failed state = %+v, constructions = %d", status, r.factory.constructed())
			}
			if got := journal.Read(0); got.Gap || len(got.Events) != 0 {
				t.Fatalf("no retry was scheduled: %+v", got)
			}
		})
	}
}

func TestFailedStartObservationStopsAtRetryExhaustion(t *testing.T) {
	failure := &retryableError{"retryable start"}
	r, retry := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1},
		[]error{failure, failure}, nil, nil)
	r.sup.manager.now = r.clock.Now
	id := ref(failureInstance).ID()
	var journal AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(deadlineCtx(t), &journal)); err != nil {
		t.Fatal(err)
	}
	releaseProviderRetry(t, retry)
	failed := r.waitState(failureInstance, ObservedFailed)
	if failed.NextAttempt != 0 || !failed.NextAttemptUTC.IsZero() || r.factory.constructed() != 2 {
		t.Fatalf("exhausted = %+v, constructions = %d", failed, r.factory.constructed())
	}
	page := journal.Read(0)
	if page.Gap || len(page.Events) != 1 {
		t.Fatalf("exhaustion recorded more than the original schedule: %+v", page)
	}
	event := page.Events[0]
	if event.Kind != NativeRetryScheduled || event.Start.InstanceID != id || event.Start.token == nil ||
		event.NextAttempt != 1 || !event.NextAttemptUTC.Equal(r.clock.Now().Add(providerRetryDelay)) {
		t.Fatalf("original schedule = %+v", event)
	}
}

func TestFailedStartObservationSkipsFailureBeforeStart(t *testing.T) {
	r, retry := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1}, nil, nil, nil)
	r.pub.openErr = &retryableError{"no publication session"}
	var journal AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(deadlineCtx(t), &journal)); err != nil {
		t.Fatal(err)
	}
	releaseProviderRetry(t, retry)
	r.waitState(failureInstance, ObservedFailed)
	if got := journal.Read(0); got.Gap || len(got.Events) != 0 {
		t.Fatalf("failure before native Start acquired an identity: %+v", got)
	}
}

func TestFailedStartRetryWaitsForCleanupAndHonorsOuterFence(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*LifecycleCorrelation)
	}{
		{"current", nil},
		{"instance", func(c *LifecycleCorrelation) { c.InstanceID = "another" }},
		{"epoch", func(c *LifecycleCorrelation) { c.Epoch = "another" }},
		{"generation", func(c *LifecycleCorrelation) { c.Generation++ }},
		{"operation sequence", func(c *LifecycleCorrelation) { c.Sequence++ }},
		{"fenced", nil},
		{"stopped", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			policy := driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}
			r, _ := newProviderRetryRig(t, policy, []error{&retryableError{"retryable start"}}, nil)
			r.sup.manager.now = r.clock.Now
			id := ref(failureInstance).ID()
			executor := r.sup.byID[id].executor
			managed := r.sup.manager.drivers[string(id)]
			cleaning := make(chan LifecycleCorrelation, 1)
			release := make(chan struct{})
			r.pub.onWithdraw = func(corr LifecycleCorrelation) {
				select {
				case cleaning <- corr:
				default:
				}
				<-release
			}
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			ctx := deadlineCtx(t)
			var journal AdmissionObservation
			if err := r.sup.Start(WithAdmissionObservation(ctx, &journal)); err != nil {
				t.Fatal(err)
			}
			var corr LifecycleCorrelation
			select {
			case corr = <-cleaning:
			case <-ctx.Done():
				t.Fatal("failed start did not begin withdrawal")
			}
			managed.mu.RLock()
			done := managed.activeAttempt.done
			managed.mu.RUnlock()
			if got := journal.Read(0); got.Gap || len(got.Events) != 0 {
				t.Fatalf("decision before failed-start withdrawal settled: %+v", got)
			}
			if tt.change != nil {
				changed := corr
				tt.change(&changed)
				executor.runtime.bind(changed, executor.current.fenceCh)
			} else if tt.name == "fenced" {
				executor.mu.Lock()
				executor.fenceLocked(executor.current)
				executor.mu.Unlock()
			} else if tt.name == "stopped" {
				r.decide(failureInstance, MethodStop)
				waitFor(t, "native manager processed STOP", func() bool {
					snapshot, _ := r.sup.manager.Snapshot(string(id))
					return snapshot.DesiredState == DesiredStopped
				})
			}
			close(release)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("failed start did not settle")
			}
			snapshot, _ := r.sup.manager.Snapshot(string(id))
			page := journal.Read(0)
			if tt.name != "current" {
				if page.Gap || len(page.Events) != 0 || snapshot.Retry != nil {
					t.Fatalf("stale start scheduled a retry: evidence = %+v, status = %+v", page, snapshot)
				}
				if tt.name == "stopped" {
					r.waitState(failureInstance, ObservedStopped)
				}
				return
			}
			if page.Gap || len(page.Events) != 1 || snapshot.Retry == nil {
				t.Fatalf("settled current start: evidence = %+v, status = %+v", page, snapshot)
			}
			event := page.Events[0]
			start := NativeStart{InstanceID: corr.InstanceID, Epoch: corr.Epoch, HostGeneration: corr.Generation, token: event.Start.token}
			want := AdmissionEvent{Kind: NativeRetryScheduled, Start: start, NextAttempt: 1, NextAttemptUTC: r.clock.Now().Add(providerRetryDelay)}
			if event.Start.token == nil || !reflect.DeepEqual(event, want) ||
				!reflect.DeepEqual(r.pub.withdrawals(), []LifecycleCorrelation{corr}) || r.factory.instance(0).stopCount() != 1 {
				t.Fatalf("got %+v after cleanup, want %+v", event, want)
			}
		})
	}
}
