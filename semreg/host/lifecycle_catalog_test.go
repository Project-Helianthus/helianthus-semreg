package host

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestSiteWatchLifecycleCatalog(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clock := newFixedClock(baseTime)
	factory := newSynthFactory(clock)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	factory.beforeConstruct = func(driver.InstancePlan) error {
		close(entered)
		<-release
		return nil
	}
	cfg := baseConfig(t, clock)
	cfg.Instances = []InstanceConfig{
		{Kind: kindPlain, Instance: "z", Options: options(kindPlain)},
		{Kind: kindPlain, Instance: "a", Enabled: true, Options: options(kindPlain)},
		{Kind: kindOwner, Instance: "a", Options: options(kindOwner)},
	}
	active := life.Ref{Driver: kindPlain, Instance: "a"}
	site, err := Open(ctx, cfg, factory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(context.Background()) })
	t.Cleanup(unblock)
	initial, first := site.WatchLifecycleCatalog()
	if len(initial.Drivers) != 0 || initial.EventCursor != 0 || first == nil {
		t.Fatalf("before start: %+v, %v", initial, first)
	}
	if status, signal, err := site.Watch(active); status != (life.Status{}) || signal != nil || !errors.Is(err, life.ErrInstanceAbsent) {
		t.Fatalf("watch of absent instance = %+v, %v, %v", status, signal, err)
	}
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("active instance did not start")
	}
	waitForLifecycleSignal(t, first)
	starting, changed := site.WatchLifecycleCatalog()
	// Subscribe while construction is held, then release the concurrent publisher.
	unblock()
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("admission did not wake the catalog reader")
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	view, closing := site.WatchLifecycleCatalog()
	if view.Revision <= starting.Revision || view.EventCursor <= starting.EventCursor || len(view.Drivers) != 3 {
		t.Fatalf("view after startup = %+v, before admission = %+v", view, starting)
	}
	wantIDs := []life.InstanceID{
		(life.Ref{Driver: kindOwner, Instance: "a"}).ID(), active.ID(), (life.Ref{Driver: kindPlain, Instance: "z"}).ID(),
	}
	wantStates := []life.ObservedState{life.ObservedDisabled, life.ObservedRunning, life.ObservedDisabled}
	for i, entry := range view.Drivers {
		if entry.InstanceID != wantIDs[i] || entry.ObservedState != wantStates[i] || entry.Revision != view.Revision {
			t.Fatalf("entry %d in view %d = %+v", i, view.Revision, entry)
		}
	}
	snapshot, instanceClosing, err := site.Watch(active)
	if err != nil || snapshot != view.Drivers[1] || instanceClosing == nil {
		t.Fatalf("watch of admitted instance = %+v, %v, %v", snapshot, instanceClosing, err)
	}
	view.Drivers[1] = life.DriverStatus{}
	detached, sameSignal := site.WatchLifecycleCatalog()
	if detached.Drivers[1] != snapshot || sameSignal != closing {
		t.Fatalf("mutating the returned catalog changed a reread: %+v", detached)
	}
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	waitForLifecycleSignal(t, closing)
	waitForLifecycleSignal(t, instanceClosing)
	final, signal := site.WatchLifecycleCatalog()
	if signal != nil || final.Revision != detached.Revision || final.EventCursor != detached.EventCursor || !slices.Equal(final.Drivers, detached.Drivers) {
		t.Fatalf("watch after shutdown = %+v, %v, before = %+v", final, signal, detached)
	}
}

func waitForLifecycleSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	default:
		t.Fatal("completed publication or shutdown left signal open")
	}
}
