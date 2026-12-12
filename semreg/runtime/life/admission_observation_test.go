package life

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestAdmissionObservationReadGapAndDetachedEvents(t *testing.T) {
	var observation AdmissionObservation
	start := NativeStart{InstanceID: "one", Epoch: "epoch.one", HostGeneration: 1, token: new(byte)}
	empty := observation.Read(0)
	scheduled := AdmissionEvent{Kind: NativeRetryScheduled, Start: start, NextAttempt: 1, NextAttemptUTC: time.Unix(1, 0).UTC()}
	observation.record(scheduled)
	select {
	case <-empty.Changed:
	default:
		t.Fatal("recording did not wake the reader")
	}
	page := observation.Read(empty.Next)
	want := []AdmissionEvent{scheduled}
	if page.Gap || page.Next != 1 || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("first page = %+v, want %+v", page, want)
	}
	page.Events[0].NextAttempt++
	if got := observation.Read(0).Events; !reflect.DeepEqual(got, want) {
		t.Fatalf("mutated reader page changed evidence: %+v", got)
	}
	for i := 0; i < DefaultEventCapacity; i++ {
		observation.record(AdmissionEvent{Kind: NativeAdmitted, Start: start})
	}
	gap := observation.Read(0)
	if !gap.Gap || len(gap.Events) != 0 || gap.Next != DefaultEventCapacity+1 {
		t.Fatalf("expired cursor did not report a gap: %+v", gap)
	}
	if got := observation.Read(page.Next); got.Gap || len(got.Events) != DefaultEventCapacity {
		t.Fatalf("oldest retained cursor = %+v", got)
	}
	if !observation.Read(gap.Next + 1).Gap {
		t.Fatal("future cursor did not report a gap")
	}
	observation.record(AdmissionEvent{Kind: NativeLost, Start: start})
	resumed := observation.Read(gap.Next)
	want = []AdmissionEvent{{Kind: NativeLost, Start: start}}
	if resumed.Gap || !reflect.DeepEqual(resumed.Events, want) {
		t.Fatalf("resumed = %+v, want %+v", resumed, want)
	}
}

func TestAdmissionObservationFenceMatchesOuterCorrelation(t *testing.T) {
	corr := LifecycleCorrelation{InstanceID: "one", Epoch: "epoch.one", Generation: 1, Sequence: 1}
	for _, tt := range []struct {
		name   string
		change func(*LifecycleCorrelation)
	}{
		{"instance", func(c *LifecycleCorrelation) { c.InstanceID = "two" }},
		{"epoch", func(c *LifecycleCorrelation) { c.Epoch = "epoch.two" }},
		{"host generation", func(c *LifecycleCorrelation) { c.Generation++ }},
		{"work sequence", func(c *LifecycleCorrelation) { c.Sequence++ }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var observation AdmissionObservation
			start := NativeStart{InstanceID: corr.InstanceID, Epoch: corr.Epoch, HostGeneration: corr.Generation, token: new(byte)}
			runtime := &instanceRuntime{admission: &observation, corr: corr, nativeStart: start, startGeneration: 7}
			stale := corr
			tt.change(&stale)
			runtime.fenceEpoch(stale, make(chan struct{}))
			runtime.commitStartAdmission(7, func() {})
			runtime.fenceEpoch(corr, make(chan struct{}))
			runtime.commitStartAdmission(7, func() {})
			runtime.recordStartLoss(7)
			want := []AdmissionEvent{{Kind: NativeAdmitted, Start: start}, {Kind: NativeRetired, Start: start}}
			if got := observation.Read(0).Events; !reflect.DeepEqual(got, want) {
				t.Fatalf("evidence after stale and current fences = %+v, want %+v", got, want)
			}
		})
	}
}

func TestAdmissionObservationRejectsStaleManagerFailure(t *testing.T) {
	signal := make(chan struct{})
	r, retry := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}, nil, signal, nil)
	ctx := deadlineCtx(t)
	var observation AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(ctx, &observation)); err != nil {
		t.Fatal(err)
	}
	if err := r.sup.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	id := string(ref(failureInstance).ID())
	before, _ := r.sup.manager.Snapshot(id)
	close(signal)
	assertProviderBackoff(t, r, 1, providerRetryDelay)
	releaseProviderRetry(t, retry)
	r.waitState(failureInstance, ObservedRunning)
	after, _ := r.sup.manager.Snapshot(id)
	corr := Correlation{Generation: after.Generation}
	cursor := observation.Read(0).Next
	failure := Failure{Reason: Reason{Code: ReasonProviderUnavailable}}
	for _, test := range []struct {
		name string
		id   string
		corr Correlation
	}{
		{"instance", "foreign", corr},
		{"generation", id, Correlation{Generation: before.Generation}},
		{"operation", id, Correlation{Generation: after.Generation, Operation: 1}},
	} {
		if r.sup.manager.ReportFailure(test.id, test.corr, failure) {
			t.Errorf("accepted stale %s: %+v", test.name, test.corr)
		}
	}
	if got := observation.Read(cursor); got.Gap || len(got.Events) != 0 {
		t.Fatalf("stale delivery recorded evidence: %+v", got)
	}
	if err := r.sup.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionObservationHeldLossKeepsFiniteNativeRetry(t *testing.T) {
	signal, staged := make(chan struct{}), make(chan struct{})
	defer close(staged)
	r, retry := newProviderRetryRig(t, driver.RetryPolicy{Budget: 1, InitialDelay: providerRetryDelay, JitterRatio: -1}, nil, signal, nil)
	r.factory.script[driver.InstanceKey(failureInstance)].stage = staged
	id := string(ref(failureInstance).ID())
	managed := r.sup.manager.drivers[id]
	hold := managed.hooks.HoldAdmission
	managed.hooks.HoldAdmission = func(ctx context.Context, admission AdmissionHold) error {
		if admission.Correlation.Generation == 1 {
			close(signal)
		}
		return hold(ctx, admission)
	}
	ctx := deadlineCtx(t)
	var observation AdmissionObservation
	if err := r.sup.Start(WithAdmissionObservation(ctx, &observation)); err != nil {
		t.Fatal(err)
	}
	assertProviderBackoff(t, r, 1, providerRetryDelay)
	waiting, _ := r.sup.manager.Snapshot(id)
	if waiting.Generation != 0 || len(waiting.EffectiveCapabilities) != 0 || waiting.Retry == nil {
		t.Fatalf("held start reached admission: %+v", waiting)
	}
	page := observation.Read(0)
	if page.Gap || len(page.Events) != 4 {
		t.Fatalf("refused admission evidence = %+v", page)
	}
	start := page.Events[0].Start
	want := []AdmissionEvent{
		{Kind: NativeStarted, Start: start}, {Kind: NativeLost, Start: start}, {Kind: NativeRetired, Start: start},
		{Kind: NativeRetryScheduled, Start: start, NextAttempt: waiting.Retry.Attempt, NextAttemptUTC: waiting.Retry.NotBeforeUTC.UTC()},
	}
	if !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("refused admission evidence = %+v, want %+v", page.Events, want)
	}
	opened, withdrawn := r.pub.openedSessions(), r.pub.withdrawals()
	if len(opened) != 1 || !reflect.DeepEqual(withdrawn, opened) || r.factory.instance(0).stopCount() != 1 {
		t.Fatalf("refused start teardown: opened = %+v, withdrawn = %+v, stops = %d", opened, withdrawn, r.factory.instance(0).stopCount())
	}
	r.factory.script[driver.InstanceKey(failureInstance)].stage = nil
	releaseProviderRetry(t, retry)
	status := r.waitState(failureInstance, ObservedRunning)
	if status.Epoch != start.Epoch || status.Generation != start.HostGeneration {
		t.Fatalf("finite retry changed the outer lifetime: %+v, %+v", start, status)
	}
	page = observation.Read(page.Next)
	if page.Gap || len(page.Events) != 2 || page.Events[0].Kind != NativeStarted ||
		page.Events[1].Kind != NativeAdmitted || page.Events[0].Start != page.Events[1].Start || page.Events[0].Start == start {
		t.Fatalf("replacement evidence = %+v", page)
	}
	if got := r.pub.withdrawals(); !reflect.DeepEqual(got, withdrawn) {
		t.Fatalf("replacement withdrew the retired attempt again: %+v", got)
	}
}
