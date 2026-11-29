package life

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const failureInstance = "provider"

type failureFactory struct {
	*testFactory
	signals []chan struct{}
}

func (f failureFactory) Construct(ctx context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	inst, err := f.testFactory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	return &failureInstanceDriver{Instance: inst, signal: f.signals[f.constructed()-1]}, nil
}

type failureInstanceDriver struct {
	driver.Instance
	signal <-chan struct{}
}

func (i *failureInstanceDriver) TerminalFailure() <-chan struct{} { return i.signal }

func newFailureRig(t *testing.T, signals ...chan struct{}) *rig {
	t.Helper()
	r := newRig(t, NewMemoryStore(), func(f *testFactory) []InstanceConfig {
		return instanceConfigs(f, true, nil, failureInstance)
	})
	r.set.Instances[0].factory = failureFactory{testFactory: r.factory, signals: signals}
	r.build("inc1", false)
	// Give the generation an effective manager capability so the test can
	// distinguish withdrawal from the zero value of an empty configuration.
	r.sup.manager.drivers[string(ref(failureInstance).ID())].cfg.Capabilities = []Capability{CapabilityRead}
	t.Cleanup(r.close)
	return r
}

func TestProviderFailureWithdrawsAdmittedGeneration(t *testing.T) {
	for _, early := range []bool{false, true} {
		name := "after-admission"
		if early {
			name = "before-admission"
		}
		t.Run(name, func(t *testing.T) {
			signal := make(chan struct{})
			r := newFailureRig(t, signal)
			id := ref(failureInstance).ID()
			if early {
				managed := r.sup.manager.drivers[string(id)]
				hold := managed.hooks.HoldAdmission
				managed.hooks.HoldAdmission = func(ctx context.Context, admission AdmissionHold) error {
					close(signal)
					return hold(ctx, admission)
				}
			}
			r.start()
			if !early {
				running, _ := r.sup.manager.Snapshot(string(id))
				if !reflect.DeepEqual(running.EffectiveCapabilities, []Capability{CapabilityRead}) {
					t.Fatalf("effective before failure = %v", running.EffectiveCapabilities)
				}
				close(signal)
			}
			st := r.waitState(failureInstance, ObservedFailed)
			opened := r.pub.openedSessions()
			if len(opened) != 1 || st.Epoch != opened[0].Epoch || st.Generation != opened[0].Generation ||
				st.Reason != ReasonProviderUnavailable || st.DesiredState != DesiredRunning {
				t.Fatalf("failure status = %+v, opened = %+v", st, opened)
			}
			failed, _ := r.sup.manager.Snapshot(string(id))
			if failed.ObservedState != ObservedFailed || failed.Generation != 1 || failed.Retry != nil || len(failed.EffectiveCapabilities) != 0 {
				t.Fatalf("manager after failure = %+v", failed)
			}
			first := r.factory.instance(0)
			first.mu.Lock()
			fenced := first.fenced
			first.mu.Unlock()
			if !fenced {
				t.Fatal("the provider did not receive FenceWithdrawal")
			}
			if _, err := first.session.Publisher().Begin(context.Background()); !errors.Is(err, errFencedGeneration) {
				t.Fatalf("begin on failed generation = %v", err)
			}
			if got := r.pub.withdrawals(); !reflect.DeepEqual(got, opened) {
				t.Fatalf("withdrawals = %+v, want %+v", got, opened)
			}

			r.decide(failureInstance, MethodStop)
			r.waitState(failureInstance, ObservedStopped)
			r.close()
			if got := first.stopCount(); got != 1 {
				t.Fatalf("teardown calls = %d, want one", got)
			}
			if got := r.pub.withdrawals(); !reflect.DeepEqual(got, opened) {
				t.Fatalf("withdrawals after stop = %+v, want %+v", got, opened)
			}
		})
	}
}

func TestProviderMonitorEndsOnReplacementAndStop(t *testing.T) {
	oldSignal, newSignal, finalSignal := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r := newFailureRig(t, oldSignal, newSignal, finalSignal)
	r.start()
	old := r.status(failureInstance)
	first := waitProviderMonitor(t, r, 1)

	r.decide(failureInstance, MethodRestart)
	waitFor(t, "replacement running", func() bool {
		st := r.status(failureInstance)
		return st.ObservedState == ObservedRunning && st.Epoch != old.Epoch
	})
	second := waitProviderMonitor(t, r, 2)
	assertProviderMonitorStopped(t, first)
	close(oldSignal)
	replacement := r.status(failureInstance)
	if replacement.ObservedState != ObservedRunning || replacement.Generation != old.Generation || replacement.Reason != ReasonNone {
		t.Fatalf("replacement after retired signal = %+v", replacement)
	}
	ctx := context.Background()
	tx, err := r.factory.instance(1).session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatalf("begin on replacement = %v", err)
	}
	if err := tx.Abort(ctx); err != nil {
		t.Fatal(err)
	}

	// The manager's generation is now two while this source epoch's
	// generation is one. A failure must use the correct identity in each.
	close(newSignal)
	failed := r.waitState(failureInstance, ObservedFailed)
	if failed.Epoch != replacement.Epoch || failed.Generation != replacement.Generation || failed.Reason != ReasonProviderUnavailable {
		t.Fatalf("replacement failure = %+v", failed)
	}
	<-second.done
	if !second.reported {
		t.Fatal("replacement monitor did not report its failure")
	}
	opened, withdrawn := r.pub.openedSessions(), r.pub.withdrawals()
	if len(opened) != 2 || len(withdrawn) != 2 || withdrawn[1] != opened[1] {
		t.Fatalf("failed replacement withdrawal = %+v, opened = %+v", withdrawn, opened)
	}

	r.decide(failureInstance, MethodRestart)
	waitFor(t, "final generation running", func() bool {
		st := r.status(failureInstance)
		return st.ObservedState == ObservedRunning && st.Epoch != replacement.Epoch
	})
	final := waitProviderMonitor(t, r, 3)
	r.decide(failureInstance, MethodStop)
	stopped := r.waitState(failureInstance, ObservedStopped)
	assertProviderMonitorStopped(t, final)
	if stopped.Reason != ReasonOperatorStopped {
		t.Fatalf("normal stop = %+v", stopped)
	}
	r.close()
	for i := 0; i < 3; i++ {
		if got := r.factory.instance(i).stopCount(); got != 1 {
			t.Fatalf("instance %d teardown calls = %d, want one", i, got)
		}
	}
	opened, withdrawn = r.pub.openedSessions(), r.pub.withdrawals()
	if len(opened) != 3 || len(withdrawn) != 3 {
		t.Fatalf("opened = %+v, withdrawn = %+v", opened, withdrawn)
	}
	for i, corr := range opened {
		got := withdrawn[i]
		if got.InstanceID != corr.InstanceID || got.Epoch != corr.Epoch || got.Generation != corr.Generation {
			t.Fatalf("withdrawal = %+v, opened = %+v", got, corr)
		}
	}
}

func TestProviderCancellationBeforeAdmissionClosesOnce(t *testing.T) {
	signal := make(chan struct{})
	r := newFailureRig(t, signal)
	entered, release := make(chan struct{}), make(chan struct{})
	releaseStart := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseStart)
	r.factory.script[failureInstance] = &startScript{entered: entered, block: release}
	manager := r.sup.manager
	id := string(ref(failureInstance).ID())
	if err := manager.StartAsync(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := manager.Stop(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	// A signal buffered as this canceled Start unwinds is never admitted.
	close(signal)
	releaseStart()
	r.close()
	if stops := r.factory.instance(0).stopCount(); stops != 1 {
		t.Fatalf("canceled instance teardown calls = %d, want one", stops)
	}
	managed, _ := manager.Snapshot(id)
	if managed.Generation != 0 || managed.ObservedState != ObservedStopped || managed.Reason.Code != ReasonOperatorStopped {
		t.Fatalf("manager after canceled start = %+v", managed)
	}
}

func waitProviderMonitor(t *testing.T, r *rig, generation uint64) *providerMonitor {
	t.Helper()
	rt := r.sup.byID[ref(failureInstance).ID()].runtime
	var monitor *providerMonitor
	waitFor(t, "provider monitor registered", func() bool {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		monitor = rt.monitor
		return monitor != nil && monitor.generation == generation
	})
	return monitor
}

func assertProviderMonitorStopped(t *testing.T, monitor *providerMonitor) {
	t.Helper()
	select {
	case <-monitor.done:
		if monitor.reported {
			t.Fatalf("retired monitor reported failure for generation %d", monitor.generation)
		}
	default:
		t.Fatalf("monitor for generation %d is still running", monitor.generation)
	}
}
