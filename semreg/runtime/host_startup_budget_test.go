package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostStartupBudgetPreservesDefaultAndBoundsNewRestarts(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured time.Duration
		want       time.Duration
	}{
		{name: "default", want: life.DefaultOperationBudget},
		{name: "shorter provision", configured: time.Second, want: life.DefaultOperationBudget},
		{name: "caller provision", configured: 75 * time.Second, want: 75 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			factory := deadlineFactory{started: make(chan chan struct{}, 1), stopped: make(chan time.Duration, 2)}
			ref := life.Ref{Driver: binderKind, Instance: "binder.one"}
			clock := newTestClock()
			host, err := OpenHost(ctx, life.Installation{
				Key: "installation.test", Bridge: "bridge.test", StateDir: t.TempDir(), Clock: clock,
				Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
			}, HostOptions{StartupBudget: tc.configured}, factory)
			if err != nil {
				t.Fatal(err)
			}
			defer host.Close(context.Background())
			if err := host.Start(ctx); err != nil {
				t.Fatal(err)
			}
			close(waitStart(t, ctx, factory.started))
			if err := host.WaitInitial(ctx); err != nil {
				t.Fatal(err)
			}
			status, err := host.Snapshot(ref)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := host.SetDesired(ctx, ref, life.MethodRestart, status.DesiredRevision); err != nil {
				t.Fatal(err)
			}
			requireBudget(t, ctx, factory.stopped, life.DefaultOperationBudget)
			release := waitStart(t, ctx, factory.started)
			defer close(release)
			record, err := host.control.Driver(ref.ID())
			if err != nil {
				t.Fatal(err)
			}
			if record.Current == nil || !record.Current.DeadlineUTC.Equal(clock.Now().Add(tc.want)) {
				t.Fatalf("durable restart deadline = %+v, want %v", record.Current, clock.Now().Add(tc.want))
			}
		})
	}
}

func waitStart(t *testing.T, ctx context.Context, starts <-chan chan struct{}) chan struct{} {
	t.Helper()
	select {
	case release := <-starts:
		return release
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return nil
	}
}

func requireBudget(t *testing.T, ctx context.Context, actual <-chan time.Duration, expected time.Duration) {
	t.Helper()
	select {
	case remaining := <-actual:
		if remaining <= expected-time.Second || remaining > expected {
			t.Fatalf("remaining budget %v, want %v", remaining, expected)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type deadlineFactory struct {
	binderFactory
	started chan chan struct{}
	stopped chan time.Duration
}

func (f deadlineFactory) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return deadlineInstance{started: f.started, stopped: f.stopped}, nil
}

type deadlineInstance struct {
	started chan<- chan struct{}
	stopped chan<- time.Duration
}

func (i deadlineInstance) Start(ctx context.Context, _ driver.Session) error {
	release := make(chan struct{})
	i.started <- release
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (deadlineInstance) FenceWithdrawal() {}

func (i deadlineInstance) Stop(ctx context.Context) driver.CloseReport {
	deadline, _ := ctx.Deadline()
	i.stopped <- time.Until(deadline)
	return driver.CloseReport{Confirmed: true}
}
