package life

import "testing"

func assertCatalogSignal(t *testing.T, signal <-chan struct{}, wantClosed bool) {
	t.Helper()
	if signal == nil {
		t.Fatal("missing signal")
	}
	select {
	case <-signal:
		if !wantClosed {
			t.Fatal("signal closed early")
		}
	default:
		if wantClosed {
			t.Fatal("publication did not close the signal")
		}
	}
}

func TestInstanceWatchSurvivesUnrelatedPublications(t *testing.T) {
	target, otherKey, otherKind := ref("bus.one"), ref("bus.two"), ref("bus.one")
	otherKind.Driver = "synthetic.peer"
	f := newFixture(t, svcOpts{drivers: []ControlInstance{
		{InstanceID: target.ID()}, {InstanceID: otherKey.ID()}, {InstanceID: otherKind.ID()},
	}})
	sup := &Supervisor{service: f.svc}
	baseline, changed, err := sup.Watch(target)
	if err != nil {
		t.Fatal(err)
	}
	before, catalogChanged := sup.WatchLifecycleCatalog()
	obs := observation{state: ObservedFailed, reason: ReasonInternalError, epoch: "synthetic.epoch.one", generation: 1}
	for _, peer := range []Ref{otherKey, otherKind} {
		if !f.svc.stageObservation(peer.ID(), obs) {
			t.Fatal("peer observation did not change")
		}
		f.svc.commitObserved(f.svc.drivers[peer.ID()], obs)
		status, rearmed, err := sup.Watch(target)
		if err != nil || !sameState(status, baseline) || rearmed != changed {
			t.Fatalf("peer %s replaced the target's subscription: %+v, %v", peer, status, err)
		}
		assertCatalogSignal(t, changed, false)
	}
	assertCatalogSignal(t, catalogChanged, true)
	coalesced, next := sup.WatchLifecycleCatalog()
	if coalesced.EventCursor != before.EventCursor+2 || coalesced.Revision != before.Revision+2 {
		t.Fatalf("coalesced view = %+v, before = %+v", coalesced, before)
	}
	for _, peer := range []Ref{otherKey, otherKind} {
		status, err := sup.Snapshot(peer)
		if err != nil || status.InstanceID != peer.ID() || status.ObservedState != ObservedFailed || status.Revision != coalesced.Revision {
			t.Fatalf("peer %s after its publication: %+v, %v", peer, status, err)
		}
	}

	// Publish the target after it was rechecked following the peer publications,
	// with no event to give the reader a second chance to see the change.
	for _, update := range []observation{
		obs,
		{state: obs.state, reason: obs.reason, epoch: "synthetic.epoch.two", generation: obs.generation},
		{state: obs.state, reason: obs.reason, epoch: "synthetic.epoch.two", generation: 2},
	} {
		if !f.svc.stageObservation(target.ID(), update) || !f.svc.commitView(deadlineCtx(t), nil, true) {
			t.Fatal("target publication failed")
		}
		assertCatalogSignal(t, changed, true)
		assertCatalogSignal(t, next, true)
		view, signal := sup.WatchLifecycleCatalog()
		status, instanceSignal, err := sup.Watch(target)
		if err != nil || status.InstanceID != target.ID() || status.ObservedState != update.state || status.Epoch != update.epoch ||
			status.Generation != update.generation || status.Revision != view.Revision || view.EventCursor != coalesced.EventCursor {
			t.Fatalf("target publication = %+v, %v, catalog = %+v", status, err, view)
		}
		assertCatalogSignal(t, signal, false)
		assertCatalogSignal(t, instanceSignal, false)
		changed, next = instanceSignal, signal
	}
}

func TestCatalogWatchWakesOnReexposedView(t *testing.T) {
	id := ref("bus.one").ID()
	f := newFixture(t, svcOpts{drivers: []ControlInstance{{InstanceID: id}}})
	before, changed := f.svc.WatchLifecycleCatalog()
	_, instanceChanged, err := f.svc.watchInstance(id)
	if err != nil {
		t.Fatal(err)
	}
	if !f.svc.publish(nil) {
		t.Fatal("unchanged view could not be re-exposed")
	}
	assertCatalogSignal(t, changed, true)
	assertCatalogSignal(t, instanceChanged, false)
	after, signal := f.svc.WatchLifecycleCatalog()
	assertCatalogSignal(t, signal, false)
	if after.Revision != before.Revision || after.EventCursor != before.EventCursor {
		t.Fatalf("re-exposure allocated a revision or cursor: before %+v, after %+v", before, after)
	}
}

func TestCatalogWatchWakesOnUnreadableStartup(t *testing.T) {
	id := ref("bus.one").ID()
	var failing *catalogFailStore
	f := newFixture(t, svcOpts{drivers: []ControlInstance{{InstanceID: id, Enabled: true}}, noStart: true,
		wrap: func(s Store) Store { failing = &catalogFailStore{Store: s}; return failing },
	})
	record := f.record(id)
	if record.DesiredRevision == 0 || record.DesiredState != DesiredRunning {
		t.Fatalf("expected committed intent, got %+v", record)
	}
	_, changed := f.svc.WatchLifecycleCatalog()
	failing.fail.Store(true)
	if err := f.svc.Start(deadlineCtx(t)); err == nil {
		t.Fatal("an unreadable catalog did not fail startup")
	}
	assertCatalogSignal(t, changed, true)
	view, _ := f.svc.WatchLifecycleCatalog()
	if view.Revision != 0 || view.EventCursor != 0 || len(view.Drivers) != 1 {
		t.Fatalf("unreadable startup view = %+v", view)
	}
	driver := view.Drivers[0]
	if driver.InstanceID != id || !driver.Enabled || driver.ObservedState != ObservedFailed ||
		driver.Revision != view.Revision || driver.DesiredRevision != record.DesiredRevision || driver.DesiredState != record.DesiredState {
		t.Fatalf("unreadable startup entry = %+v, stored record = %+v", driver, record)
	}
}
