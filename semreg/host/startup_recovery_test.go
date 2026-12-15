package host

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func startupRecoveryConfig(t *testing.T, keys ...driver.InstanceKey) (Config, *synthFactory) {
	t.Helper()
	clock := newFixedClock(baseTime.Add(time.Second))
	cfg := baseConfig(t, clock)
	cfg.Instances = nil
	for _, key := range keys {
		cfg.Instances = append(cfg.Instances, InstanceConfig{Kind: kindPlain, Instance: key, Enabled: true, Options: options(kindPlain)})
	}
	return cfg, newSynthFactory(clock)
}

func openStartupRecovery(t *testing.T, ctx context.Context, cfg Config, f driver.Factory) *Site {
	t.Helper()
	site, err := Open(ctx, cfg, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := site.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return site
}

type startupEventFactory struct {
	driver.Factory
	events chan string
}

func (f startupEventFactory) Construct(ctx context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	instance, err := f.Factory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	f.events <- "construct " + string(plan.Instance)
	return startupEventInstance{Instance: instance, key: plan.Instance, events: f.events}, nil
}

type startupEventInstance struct {
	driver.Instance
	key    driver.InstanceKey
	events chan string
}

func (i startupEventInstance) Start(ctx context.Context, session driver.Session) error {
	i.events <- "start " + string(i.key)
	return i.Instance.Start(ctx, session)
}

func assertStartupEvents(t *testing.T, events chan string, want ...string) {
	t.Helper()
	for _, event := range want {
		select {
		case got := <-events:
			if got != event {
				t.Fatalf("event = %q, want %q", got, event)
			}
		default:
			t.Fatalf("missing event %q", event)
		}
	}
	select {
	case extra := <-events:
		t.Fatalf("unexpected event %q", extra)
	default:
	}
}

func TestHostRestoresApplicationBeforeFirstNativeStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, f := startupRecoveryConfig(t, "plain.a")
	events := make(chan string, 8)
	cfg.RestoreBeforeStart = func(got context.Context) ([]life.Ref, error) {
		if got != ctx {
			t.Error("callback did not receive the Start context")
		}
		events <- "restore"
		return []life.Ref{{Driver: kindPlain, Instance: "plain.a"}}, nil
	}
	site := openStartupRecovery(t, ctx, cfg, startupEventFactory{Factory: f, events: events})
	assertStartupEvents(t, events)
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	assertStartupEvents(t, events, "restore", "construct plain.a", "start plain.a")
	ref := life.Ref{Driver: kindPlain, Instance: "plain.a"}
	status, err := site.Snapshot(ref)
	if err != nil || status.ObservedState != life.ObservedRunning {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if _, _, err := site.Watch(ref); err != nil {
		t.Fatal(err)
	}
	if err := site.Start(ctx); !errors.Is(err, life.ErrServiceState) {
		t.Fatalf("second Start = %v", err)
	}
	assertStartupEvents(t, events)
}

func TestHostScopesApplicationRecoveryOnRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cfg, f := startupRecoveryConfig(t, "plain.stopped", "plain.running", "plain.peer")
	first := openStartupRecovery(t, ctx, cfg, f)
	if err := first.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	stopped := life.Ref{Driver: kindPlain, Instance: "plain.stopped"}
	running := life.Ref{Driver: kindPlain, Instance: "plain.running"}
	peer := life.Ref{Driver: kindPlain, Instance: "plain.peer"}
	old := make(map[life.Ref]life.DesiredView)
	for _, ref := range []life.Ref{stopped, running, peer} {
		st, err := first.Snapshot(ref)
		if err != nil || st.ObservedState != life.ObservedRunning {
			t.Fatalf("%s initial status = %+v, %v", ref, st, err)
		}
		old[ref] = life.DesiredView{DesiredState: st.DesiredState, DesiredRevision: st.DesiredRevision}
	}
	stop, err := first.SetDesired(ctx, stopped, life.MethodStop, old[stopped].DesiredRevision)
	if err != nil || stop.DesiredState != life.DesiredStopped || stop.DesiredRevision <= old[stopped].DesiredRevision {
		t.Fatalf("STOP = %+v, %v", stop, err)
	}
	old[stopped] = stop
	for {
		st, changed, err := first.Watch(stopped)
		if err != nil {
			t.Fatal(err)
		}
		if st.ObservedState == life.ObservedStopped {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}

	cause := errors.New("synthetic application state unreadable")
	events := make(chan string, 12)
	cfg.RestoreBeforeStart = func(context.Context) ([]life.Ref, error) {
		events <- "restore"
		return []life.Ref{stopped, running, stopped}, cause
	}
	second := openStartupRecovery(t, ctx, cfg, startupEventFactory{Factory: newSynthFactory(f.clock), events: events})
	err = second.Start(ctx)
	var semantic *life.SemanticError
	var scope *life.RestoreError
	if !ownerScoped(err) || !errors.Is(err, cause) || !errors.As(err, &semantic) || !errors.As(err, &scope) {
		t.Fatalf("Start = %v, want scoped semantic recovery with original cause", err)
	}
	if len(scope.Drivers) != 2 || scope.Drivers[0] != running.ID() || scope.Drivers[1] != stopped.ID() {
		t.Fatalf("restore scope = %v", scope.Drivers)
	}
	if err := second.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		ref    life.Ref
		method life.Method
	}{{stopped, life.MethodStart}, {running, life.MethodRestart}, {peer, ""}} {
		before := old[tc.ref]
		if tc.method != "" {
			_, err := second.SetDesired(ctx, tc.ref, tc.method, before.DesiredRevision)
			var refusal *life.Refusal
			if !errors.As(err, &refusal) || refusal.Row != 7 || refusal.Code != life.RefusalFailedPrecondition {
				t.Fatalf("%s %s = %v, want row 7", tc.method, tc.ref, err)
			}
		}
		got, err := second.Snapshot(tc.ref)
		if err != nil || got.DesiredState != before.DesiredState || got.DesiredRevision != before.DesiredRevision {
			t.Fatalf("%s status = %+v, %v; want desired %+v", tc.ref, got, err, before)
		}
		if tc.ref == peer {
			if got.ObservedState != life.ObservedRunning {
				t.Fatalf("peer status = %+v", got)
			}
		} else if got.ObservedState != life.ObservedFailed || got.Reason != life.ReasonDependencyUnavailable || got.Generation != 0 {
			t.Fatalf("affected status = %+v", got)
		}
	}
	assertStartupEvents(t, events, "restore", "construct plain.peer", "start plain.peer")
}

func TestHostStartupRecoveryCancellationIsFatal(t *testing.T) {
	cfg, f := startupRecoveryConfig(t, "plain.a")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls int
	cfg.RestoreBeforeStart = func(ctx context.Context) ([]life.Ref, error) {
		calls++
		cancel()
		// Even a callback that finishes successfully cannot admit after cancellation.
		return nil, nil
	}
	site := openStartupRecovery(t, ctx, cfg, f)
	if err := site.Start(ctx); !errors.Is(err, context.Canceled) || ownerScoped(err) {
		t.Fatalf("Start = %v, want fatal cancellation", err)
	}
	ref := life.Ref{Driver: kindPlain, Instance: "plain.a"}
	_, err := site.SetDesired(context.Background(), ref, life.MethodStart, 1)
	var refusal *life.Refusal
	if !errors.As(err, &refusal) || refusal.Row != 3 {
		t.Fatalf("admission after cancellation = %v", err)
	}
	if calls != 1 || len(f.constructedNames()) != 0 {
		t.Fatalf("restore calls = %d, constructed = %v", calls, f.constructedNames())
	}
}

func TestHostStartupRecoveryWithoutUsableScope(t *testing.T) {
	cause := errors.New("synthetic application failure with no matching scope")
	for _, tc := range []struct {
		name string
		keys []driver.InstanceKey
		refs []life.Ref
	}{
		{name: "empty scope", keys: []driver.InstanceKey{"plain.a", "plain.b"}},
		{name: "no matching scope", keys: []driver.InstanceKey{"plain.a", "plain.b"}, refs: []life.Ref{{Driver: kindPlain, Instance: "plain.unknown"}}},
		{name: "empty plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cfg, f := startupRecoveryConfig(t, tc.keys...)
			cfg.RestoreBeforeStart = func(context.Context) ([]life.Ref, error) { return tc.refs, cause }
			site := openStartupRecovery(t, ctx, cfg, f)
			if err := site.Start(ctx); !errors.Is(err, cause) || ownerScoped(err) != (len(tc.keys) > 0) {
				t.Fatalf("Start = %v, want the original cause and the applicable scope", err)
			}
			for _, key := range tc.keys {
				st, err := site.Snapshot(life.Ref{Driver: kindPlain, Instance: key})
				if err != nil || st.ObservedState != life.ObservedFailed || st.Reason != life.ReasonDependencyUnavailable {
					t.Fatalf("%s status = %+v, %v", key, st, err)
				}
			}
			if got := f.constructedNames(); len(got) > 0 {
				t.Fatalf("constructed %v after unresolved recovery", got)
			}
		})
	}
}

func TestHostStartupRecoveryDoesNotRunWhenControlStateIsLocked(t *testing.T) {
	ctx := context.Background()
	cfg, f := startupRecoveryConfig(t, "plain.a")
	openStartupRecovery(t, ctx, cfg, f)
	cfg.RestoreBeforeStart = func(context.Context) ([]life.Ref, error) {
		t.Error("callback ran for a host without control of the installation")
		return nil, nil
	}
	secondFactory := newSynthFactory(f.clock)
	second := openStartupRecovery(t, ctx, cfg, secondFactory)
	err := second.Start(ctx)
	var refusal *life.Refusal
	if ownerScoped(err) || !errors.As(err, &refusal) || refusal.Row != 3 || refusal.Code != life.RefusalFailedPrecondition {
		t.Fatalf("Start = %v, want fatal control-store refusal", err)
	}
	if got := secondFactory.constructedNames(); len(got) > 0 {
		t.Fatalf("constructed %v with locked control state", got)
	}
}

func TestHostStartupRecoveryHasNoJSONForm(t *testing.T) {
	cfg := Config{RestoreBeforeStart: func(context.Context) ([]life.Ref, error) { return nil, nil }}
	data, err := json.Marshal(cfg)
	if err != nil || strings.Contains(string(data), "RestoreBeforeStart") {
		t.Fatalf("marshal = %s, %v", data, err)
	}
	var decoded Config
	if err := json.Unmarshal([]byte(`{"RestoreBeforeStart":"untrusted","restore_before_start":"untrusted"}`), &decoded); err != nil || decoded.RestoreBeforeStart != nil {
		t.Fatalf("decode = %v, callback set = %v", err, decoded.RestoreBeforeStart != nil)
	}
}
