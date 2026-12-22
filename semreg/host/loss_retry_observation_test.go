package host

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

func TestHostObservesTwoLossRetriesAfterStop(t *testing.T) {
	// Each BACKOFF must still be the visible status when this goroutine reads
	// it, and STOP must land before the second retry is due. Both windows are
	// one retry delay long, so the delay has to outlast a loaded computer. The
	// deadline covers the first delay, which is waited out, on top of the
	// test's own work.
	const retryDelay = 5 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHostWithRetry(t, ctx, retryDelay, 101, 401, 807)
	var journal life.AdmissionObservation
	if err := site.Start(life.WithAdmissionObservation(ctx, &journal)); err != nil {
		t.Fatal(err)
	}
	var starts []life.NativeStart
	var want []life.AdmissionEvent
	var backoff life.Status
	for _, attempt := range attempts[:2] {
		start := readAdmissionWitness(t, ctx, attempt)
		starts = append(starts, start)
		close(attempt.release)
		running := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
		if start.InstanceID != ref.ID() || start.Epoch == "" || start.Epoch != running.Epoch ||
			start.HostGeneration == 0 || start.HostGeneration != running.Generation {
			t.Fatalf("start %d = %+v, running = %+v", attempt.callback, start, running)
		}
		close(attempt.loss)
		backoff = waitAdmissionHostState(t, ctx, site, ref, life.ObservedBackoff)
		if backoff.Reason != life.ReasonRetryScheduled || backoff.NextAttempt != 1 || backoff.NextAttemptUTC.IsZero() ||
			backoff.Epoch != start.Epoch || backoff.Generation != start.HostGeneration {
			t.Fatalf("start %d backoff = %+v", attempt.callback, backoff)
		}
		want = append(want, hostLossRetryEvents(start, backoff)...)
	}
	a, b := starts[0], starts[1]
	if a == b || a.Epoch != b.Epoch || a.HostGeneration != b.HostGeneration ||
		!want[4].NextAttemptUTC.Before(backoff.NextAttemptUTC) {
		t.Fatalf("unexpected start identities or due times: A=%+v B=%+v, evidence=%+v", a, b, want)
	}
	waitForNativeObservationDecision(t, ctx, site, ref, life.MethodStop, backoff.DesiredRevision, life.DesiredStopped)
	stopped := waitAdmissionHostState(t, ctx, site, ref, life.ObservedStopped)
	if stopped.NextAttempt != 0 || !stopped.NextAttemptUTC.IsZero() {
		t.Fatalf("stopped with pending retry: %+v", stopped)
	}
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(attempts[2].seen) != 0 {
		t.Fatal("canceled retry invoked Start")
	}
	if page := journal.Read(0); page.Gap || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("first read after STOP = %+v, want %+v", page.Events, want)
	}
}

func waitForNativeObservationDecision(t *testing.T, ctx context.Context, site *Site, ref life.Ref, method life.Method, revision life.DesiredRevision, wantState life.DesiredState) {
	t.Helper()
	// Native observations can be visible before the decision guard is released.
	// Only that refusal can advance this fixture to another attempt.
	want := life.DesiredView{DesiredState: wantState, DesiredRevision: revision + 1}
	waitForHost(t, string(method)+" acceptance after native observation", func() bool {
		accepted, err := site.SetDesired(ctx, ref, method, revision)
		if err != nil {
			var refusal *life.Refusal
			if errors.As(err, &refusal) && refusal.Code == life.RefusalTransitionBusy && refusal.Row == 8 &&
				refusal.Reason == "previous decision outcome is being resolved" {
				return false
			}
			t.Fatalf("%s at desired revision %d: %v", method, revision, err)
		}
		if accepted != want {
			t.Fatalf("accepted %s = %+v, want %+v", method, accepted, want)
		}
		return true
	})
}

func hostLossRetryEvents(start life.NativeStart, backoff life.Status) []life.AdmissionEvent {
	return []life.AdmissionEvent{
		{Kind: life.NativeStarted, Start: start},
		{Kind: life.NativeAdmitted, Start: start},
		{Kind: life.NativeLost, Start: start},
		{Kind: life.NativeRetired, Start: start},
		{Kind: life.NativeRetryScheduled, Start: start, NextAttempt: backoff.NextAttempt, NextAttemptUTC: backoff.NextAttemptUTC.UTC()},
	}
}

func TestHostObservesLossRetryCanceledByRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHostWithRetry(t, ctx, time.Hour, 101, 401, 807)
	var journal life.AdmissionObservation
	if err := site.Start(life.WithAdmissionObservation(ctx, &journal)); err != nil {
		t.Fatal(err)
	}
	first := readAdmissionWitness(t, ctx, attempts[0])
	close(attempts[0].release)
	waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	close(attempts[0].loss)
	backoff := waitAdmissionHostState(t, ctx, site, ref, life.ObservedBackoff)
	if backoff.Reason != life.ReasonRetryScheduled || backoff.NextAttempt != 1 || backoff.NextAttemptUTC.IsZero() ||
		first.InstanceID != ref.ID() || first.Epoch != backoff.Epoch || first.HostGeneration != backoff.Generation {
		t.Fatalf("outgoing loss = %+v, backoff = %+v", first, backoff)
	}
	waitForNativeObservationDecision(t, ctx, site, ref, life.MethodRestart, backoff.DesiredRevision, life.DesiredRunning)
	restarted := readAdmissionWitness(t, ctx, attempts[1])
	close(attempts[1].release)
	running := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	if restarted.InstanceID != first.InstanceID || restarted.Epoch == first.Epoch || restarted.Epoch != running.Epoch ||
		restarted.HostGeneration != running.Generation ||
		running.NextAttempt != 0 || !running.NextAttemptUTC.IsZero() {
		t.Fatalf("outgoing = %+v, restarted = %+v, running = %+v", first, restarted, running)
	}
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(attempts[2].seen) != 0 {
		t.Fatal("canceled retry invoked Start")
	}
	want := append(hostLossRetryEvents(first, backoff),
		life.AdmissionEvent{Kind: life.NativeStarted, Start: restarted},
		life.AdmissionEvent{Kind: life.NativeAdmitted, Start: restarted},
		life.AdmissionEvent{Kind: life.NativeRetired, Start: restarted},
	)
	if page := journal.Read(0); page.Gap || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("first read after RESTART = %+v, want %+v", page.Events, want)
	}
}
