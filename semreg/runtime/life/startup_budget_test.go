package life

import (
	"context"
	"testing"
	"time"
)

func TestStartupCancellationKeepsOperationBudget(t *testing.T) {
	for _, typed := range []bool{false, true} {
		name := "process_start"
		if typed {
			name = "requested_start"
		}
		t.Run(name, func(t *testing.T) {
			id := InstanceID("fam.alpha")
			now := time.Now().UTC()
			entered := make(chan struct{}, 1)
			stopping := make(chan struct{}, 1)
			release := make(chan struct{})
			f := newFixture(t, svcOpts{
				drivers: enabled(string(id)),
				opts: func(o *ServiceOptions) {
					o.Now = func() time.Time { return now }
					o.StartupBudget = 75 * time.Second
				},
				setup: func(f *svcFixture) {
					f.execs[id].setStart(func(ctx context.Context, _ LifecycleCorrelation) error {
						entered <- struct{}{}
						<-ctx.Done()
						return ctx.Err()
					})
				},
			})
			defer close(release)
			wait := func(ch <-chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case <-time.After(5 * time.Second):
					t.Fatal("lifecycle did not advance")
				}
			}
			if typed {
				wait(entered)
				f.mustDecide(MethodStop, id)
				f.waitObserved(id, ObservedStopped)
				f.mustDecide(MethodStart, id)
			}
			f.execs[id].setStop(func(ctx context.Context, _ LifecycleCorrelation) StopOutcome {
				stopping <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
				return StopOutcome{NativeClosed: true, SemanticCleaned: true}
			})
			wait(entered)
			f.mustDecide(MethodStop, id)
			wait(stopping)
			current := f.record(id).Current
			if current == nil || !current.DeadlineUTC.Equal(now.Add(DefaultOperationBudget)) {
				t.Fatalf("durable cancellation deadline = %+v, want %v", current, now.Add(DefaultOperationBudget))
			}
		})
	}
}
