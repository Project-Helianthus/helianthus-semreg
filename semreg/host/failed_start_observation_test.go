package host

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

func TestHostObservesFailedStartRetryAfterStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHostWithRetry(t, ctx, time.Hour, 101, 401)
	attempts[0].startErr = admissionRetryError{}
	var observation life.AdmissionObservation
	if err := site.Start(life.WithAdmissionObservation(ctx, &observation)); err != nil {
		t.Fatal(err)
	}
	failed := readAdmissionWitness(t, ctx, attempts[0])
	close(attempts[0].release)
	backoff := waitAdmissionHostState(t, ctx, site, ref, life.ObservedBackoff)
	if backoff.Reason != life.ReasonRetryScheduled || backoff.NextAttempt != 1 || backoff.NextAttemptUTC.IsZero() ||
		failed.InstanceID != ref.ID() || failed.Epoch == "" || failed.Epoch != backoff.Epoch ||
		failed.HostGeneration == 0 || failed.HostGeneration != backoff.Generation {
		t.Fatalf("failed start = %+v, backoff = %+v", failed, backoff)
	}
	waitForNativeObservationDecision(t, ctx, site, ref, life.MethodStop, backoff.DesiredRevision, life.DesiredStopped)
	stopped := waitAdmissionHostState(t, ctx, site, ref, life.ObservedStopped)
	if stopped.NextAttempt != 0 || !stopped.NextAttemptUTC.IsZero() {
		t.Fatalf("stopped status retains a pending retry: %+v", stopped)
	}
	if err := site.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if len(attempts[1].seen) != 0 || attempts[0].stopped.Load() != 1 || attempts[1].stopped.Load() != 0 {
		t.Fatal("STOP did not cancel the retry before the second native start")
	}
	want := []life.AdmissionEvent{{Kind: life.NativeRetryScheduled, Start: failed,
		NextAttempt: backoff.NextAttempt, NextAttemptUTC: backoff.NextAttemptUTC}}
	if page := observation.Read(0); page.Gap || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("first read after STOP = %+v, want %+v", page, want)
	}
}

func TestHostObservesFailedStartRetryAndLaterRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	site, attempts, ref := openAdmissionHostWithRetry(t, ctx, time.Millisecond, 101, 401, 807)
	attempts[0].startErr = admissionRetryError{}
	var observation life.AdmissionObservation
	if err := site.Start(life.WithAdmissionObservation(ctx, &observation)); err != nil {
		t.Fatal(err)
	}
	failed := readAdmissionWitness(t, ctx, attempts[0])
	close(attempts[0].release)
	retry := readAdmissionWitness(t, ctx, attempts[1])
	close(attempts[1].release)
	running := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	if retry == failed || failed.InstanceID != ref.ID() || retry.InstanceID != ref.ID() ||
		failed.Epoch == "" || failed.Epoch != retry.Epoch || retry.Epoch != running.Epoch ||
		failed.HostGeneration == 0 || failed.HostGeneration != retry.HostGeneration || retry.HostGeneration != running.Generation {
		t.Fatalf("failed = %+v, retry = %+v, running = %+v", failed, retry, running)
	}
	waitForNativeObservationDecision(t, ctx, site, ref, life.MethodRestart, running.DesiredRevision, life.DesiredRunning)
	restarted := readAdmissionWitness(t, ctx, attempts[2])
	close(attempts[2].release)
	successor := waitAdmissionHostState(t, ctx, site, ref, life.ObservedRunning)
	if restarted.InstanceID != ref.ID() || restarted.Epoch == retry.Epoch || restarted.Epoch != successor.Epoch ||
		restarted.HostGeneration != successor.Generation {
		t.Fatalf("retry = %+v, restart = %+v, running = %+v", retry, restarted, successor)
	}
	page := observation.Read(0)
	if len(page.Events) == 0 || page.Events[0].NextAttemptUTC.IsZero() {
		t.Fatalf("no scheduled time for the failed start: %+v", page)
	}
	want := []life.AdmissionEvent{
		{Kind: life.NativeRetryScheduled, Start: failed,
			NextAttempt: 1, NextAttemptUTC: page.Events[0].NextAttemptUTC},
		{Kind: life.NativeStarted, Start: retry},
		{Kind: life.NativeAdmitted, Start: retry},
		{Kind: life.NativeRetired, Start: retry},
		{Kind: life.NativeStarted, Start: restarted},
		{Kind: life.NativeAdmitted, Start: restarted},
	}
	if page.Gap || !reflect.DeepEqual(page.Events, want) {
		t.Fatalf("first read after RESTART = %+v, want %+v", page, want)
	}
}
