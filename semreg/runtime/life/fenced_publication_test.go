package life

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	contract "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// The optional ports of a session, over the publisher of the same generation.
type (
	identityTestSession            struct{ *testSession }
	observationTestSession         struct{ *testSession }
	identityObservationTestSession struct{ *testSession }
	testObservation                struct {
		contract.ObservationPublication
		pub *testPublisher
	}
	testResourceIdentity struct{ contract.ResourceIdentity }
)

func (identityTestSession) ResourceIdentity() contract.ResourceIdentity {
	return testResourceIdentity{}
}
func (identityObservationTestSession) ResourceIdentity() contract.ResourceIdentity {
	return testResourceIdentity{}
}
func (testResourceIdentity) Allocate(contract.NodeKey) (v1.ResourceID, error) {
	return "resource:allocated", nil
}

func (s observationTestSession) OpenObservation(v1.ResourceID) (contract.ObservationPublication, error) {
	return testObservation{pub: s.pub}, nil
}
func (s identityObservationTestSession) OpenObservation(v1.ResourceID) (contract.ObservationPublication, error) {
	return testObservation{pub: s.pub}, nil
}
func (o testObservation) Begin(ctx context.Context) (contract.PublicationTransaction, error) {
	return o.pub.Begin(ctx)
}

// isFencedRefusal reports whether err is, or wraps, an unchanged refusal of a
// fenced generation. Each refusal is a value of its own, so its content
// identifies it and not its address.
func isFencedRefusal(err error) bool {
	switch e := err.(type) {
	case *v1.Error:
		return *e == *newRefusal()
	case interface{ Unwrap() error }:
		return isFencedRefusal(e.Unwrap())
	case interface{ Unwrap() []error }:
		return slices.ContainsFunc(e.Unwrap(), isFencedRefusal)
	}
	return false
}

// publishers are the ways a session offers to begin a publication.
func publishers(s contract.Session) (map[string]contract.Publisher, error) {
	out := map[string]contract.Publisher{"publisher": s.Publisher()}
	if observing, ok := s.(contract.ObservationSession); ok {
		observation, err := observing.OpenObservation("resource:observed")
		if err != nil {
			return nil, err
		}
		out["observation"] = observation
	}
	return out, nil
}

// lastWithdrawal is the outcome of one publication begun while a driver stops.
type lastWithdrawal struct {
	path string
	tx   contract.PublicationTransaction
	err  error
}

// A driver withdraws its last publication while it stops. The host has fenced
// the generation before, so the begin is refused with the stale generation
// identifier, the driver confirms its close, and the host withdraws the
// generation.
func TestManagedStopIdentifiesTheFencedPublication(t *testing.T) {
	t.Parallel()
	sessions := map[string]struct {
		open  func(*testSession) contract.Session
		paths int
	}{
		"plain":                    {nil, 1},
		"identity":                 {func(s *testSession) contract.Session { return identityTestSession{s} }, 1},
		"observation":              {func(s *testSession) contract.Session { return observationTestSession{s} }, 2},
		"identity and observation": {func(s *testSession) contract.Session { return identityObservationTestSession{s} }, 2},
	}
	for name, session := range sessions {
		for _, method := range []string{"stop", "restart", "shutdown"} {
			t.Run(name+"/"+method, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				attempts := map[*testInstance][]lastWithdrawal{}
				r := single(t, contract.RetryPolicy{}, &startScript{onStop: func(ctx context.Context, i *testInstance) contract.CloseReport {
					i.mu.Lock()
					live := i.session
					i.mu.Unlock()
					paths, err := publishers(live)
					if err != nil {
						return contract.CloseReport{Err: err}
					}
					report := contract.CloseReport{Confirmed: true}
					for path, publisher := range paths {
						tx, err := publisher.Begin(ctx)
						mu.Lock()
						attempts[i] = append(attempts[i], lastWithdrawal{path, tx, err})
						mu.Unlock()
						if v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
							report = contract.CloseReport{Err: err}
						}
					}
					return report
				}}, "bus.one")
				r.pub.session = session.open
				defer r.close()
				r.build("inc1", false)
				r.start()
				r.waitState("bus.one", ObservedRunning)
				opened := r.pub.openedSessions()
				switch method {
				case "stop":
					r.decide("bus.one", MethodStop)
					r.waitState("bus.one", ObservedStopped)
				case "restart":
					r.decide("bus.one", MethodRestart)
					waitFor(t, "the replacement", func() bool {
						return r.factory.constructed() == 2 && r.status("bus.one").ObservedState == ObservedRunning
					})
				case "shutdown":
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					if err := r.sup.Close(ctx); err != nil {
						t.Fatalf("close: %v", err)
					}
				}
				if st := r.status("bus.one"); st.SafetyQuarantined {
					t.Fatalf("a confirmed close is quarantined: %+v", st)
				}

				retired := r.factory.instance(0)
				mu.Lock()
				got := append([]lastWithdrawal(nil), attempts[retired]...)
				mu.Unlock()
				if len(got) != session.paths || retired.stopCount() != 1 {
					t.Fatalf("%d attempts in %d stops, want %d in one", len(got), retired.stopCount(), session.paths)
				}
				for _, attempt := range got {
					if attempt.tx != nil || v1.ErrorIdentifier(attempt.err) != v1.StaleDriverGeneration {
						t.Fatalf("%s: begin = %v, %v; want no transaction and %s", attempt.path, attempt.tx, attempt.err, v1.StaleDriverGeneration)
					}
					if !isFencedRefusal(attempt.err) {
						t.Fatalf("%s: %v is not the refusal of a fenced generation", attempt.path, attempt.err)
					}
				}
				r.pub.mu.Lock()
				first := r.pub.sessions[0]
				r.pub.mu.Unlock()
				first.mu.Lock()
				begins, commits := first.begins, first.commits
				first.mu.Unlock()
				if begins != 1 || commits != 1 {
					t.Fatalf("the retired generation reached the publication layer with %d begins, %d commits; want its start alone", begins, commits)
				}
				withdrawn := 0
				for _, corr := range r.pub.withdrawals() {
					// The sequence of a stop names its control operation.
					corr.Sequence = opened[0].Sequence
					if reflect.DeepEqual(corr, opened[0]) {
						withdrawn++
					}
				}
				if withdrawn != 1 {
					t.Fatalf("the host withdrew the retired generation %d times: %+v", withdrawn, r.pub.withdrawals())
				}

				if method != "restart" {
					return
				}
				replacement := r.factory.instance(1)
				replacement.mu.Lock()
				live := replacement.session
				replacement.mu.Unlock()
				tx, err := live.Publisher().Begin(context.Background())
				if err != nil {
					t.Fatalf("the replacement generation: %v", err)
				}
				if tx, err := retired.session.Publisher().Begin(context.Background()); tx != nil || v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
					t.Fatalf("the retired generation beside its replacement = %v, %v", tx, err)
				}
				if err := tx.Commit(context.Background()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A close the driver does not confirm keeps the safety hold, also when its last
// publication was refused for the fence alone.
func TestFencedPublicationKeepsTheHoldOfAnUnconfirmedClose(t *testing.T) {
	t.Parallel()
	refused := make(chan error, 1)
	r, store := fileRig(t, contract.RetryPolicy{}, &startScript{onStop: func(ctx context.Context, i *testInstance) contract.CloseReport {
		_, err := i.session.Publisher().Begin(ctx)
		select {
		case refused <- err:
		default:
		}
		return contract.CloseReport{Err: errors.New("the native owner did not close")}
	}}, "bus.one")
	r.build("inc1", false)
	r.start()
	r.waitState("bus.one", ObservedRunning)
	r.decide("bus.one", MethodStop)
	waitFor(t, "the safety hold", func() bool { return r.status("bus.one").SafetyQuarantined })
	if err := <-refused; v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
		t.Fatalf("begin during the stop = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = r.sup.Close(ctx)
	if !store.Exclusive() {
		t.Fatal("an unconfirmed close released the store lock")
	}
}

type latePublisher struct {
	*testPublisher
	cause    error
	beginErr error
}

func (p latePublisher) LateRefusal() error { return p.cause }
func (p latePublisher) Begin(ctx context.Context) (contract.PublicationTransaction, error) {
	if p.beginErr != nil {
		return nil, p.beginErr
	}
	return p.testPublisher.Begin(ctx)
}

// A fenced begin keeps the more specific cause the publication handoff names,
// and a begin of the active generation keeps the handoff's own error.
func TestFencedBeginKeepsTheMoreSpecificCause(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	late := &v1.Error{ID: v1.StaleSourceEpoch, Detail: "source epoch left the snapshot"}
	unavailable := errors.New("publication layer unavailable")
	for _, tc := range []struct {
		name   string
		fenced bool
		inner  latePublisher
		want   error
	}{
		{"late epoch", true, latePublisher{cause: late}, late},
		{"no specific cause", true, latePublisher{}, nil},
		{"active", false, latePublisher{beginErr: unavailable}, unavailable},
		{"active with its own stale identifier", false, latePublisher{beginErr: late}, late},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.inner.testPublisher = &testPublisher{}
			track := newTracker()
			if tc.fenced {
				track.fence()
			}
			tx, err := (trackedPublisher{inner: tc.inner, track: track}).Begin(ctx)
			if tx != nil || err == nil {
				t.Fatalf("begin = %v, %v", tx, err)
			}
			if isFencedRefusal(err) != tc.fenced {
				t.Fatalf("%v: fenced = %v", err, !tc.fenced)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("%v lost its cause %v", err, tc.want)
			}
			if ordinary := v1.ErrorIdentifier(err) == v1.StaleDriverGeneration; ordinary != (tc.fenced && tc.want == nil) {
				t.Fatalf("%v: ordinary fence = %v", err, ordinary)
			}
			if tc.fenced && tc.want != nil {
				var first *v1.Error
				if !errors.As(err, &first) || first.ID != v1.StaleSourceEpoch {
					t.Fatalf("%v names %+v first, want the cause", err, first)
				}
			}
			if track.open != 0 || tc.inner.begins != 0 {
				t.Fatalf("open = %d, begins = %d after a refusal", track.open, tc.inner.begins)
			}
		})
	}
}

// The identity port of a retired generation refuses with the same identifier.
func TestFencedResourceIdentityIsStale(t *testing.T) {
	t.Parallel()
	track := newTracker()
	port := trackedResourceIdentity{ResourceIdentity: testResourceIdentity{}, track: track}
	if id, err := port.Allocate(contract.NodeKey{}); err != nil || id != "resource:allocated" {
		t.Fatalf("active allocation = %q, %v", id, err)
	}
	track.fence()
	if id, err := port.Allocate(contract.NodeKey{}); id != "" || v1.ErrorIdentifier(err) != v1.StaleDriverGeneration || !isFencedRefusal(err) {
		t.Fatalf("fenced allocation = %q, %v", id, err)
	}
}

// A driver can write to the error it receives. What it writes stays in its own
// generation: another one that stops afterwards still gets the stale generation
// identifier, and its normal stop stays a confirmed close.
func TestFencedPublicationIsolatesTheRefusalOfEachGeneration(t *testing.T) {
	t.Parallel()
	stop := &startScript{onStop: func(ctx context.Context, i *testInstance) contract.CloseReport {
		_, err := i.session.Publisher().Begin(ctx)
		if v1.ErrorIdentifier(err) != v1.StaleDriverGeneration {
			return contract.CloseReport{Err: err}
		}
		refusal := err.(*v1.Error)
		refusal.ID, refusal.Detail = v1.InvalidValue, "reclassified by the driver"
		return contract.CloseReport{Confirmed: true}
	}}
	r := newRig(t, NewMemoryStore(), func(f *testFactory) []InstanceConfig {
		f.script["bus.one"], f.script["bus.two"] = stop, stop
		return keysOf(f, true, "bus.one", "bus.two")
	})
	defer r.close()
	r.build("inc1", false)
	r.start()
	keys := []string{"bus.one", "bus.two"}
	for _, key := range keys {
		r.waitState(key, ObservedRunning)
	}
	for _, key := range keys {
		r.decide(key, MethodStop)
		waitFor(t, "the end of "+key, func() bool {
			st := r.status(key)
			return st.ObservedState == ObservedStopped || st.SafetyQuarantined
		})
		if st := r.status(key); st.ObservedState != ObservedStopped || st.SafetyQuarantined {
			t.Fatalf("%s after a normal stop = %+v", key, st)
		}
	}
}

// What a driver writes to a refusal reaches no other one of the same generation
// either, whichever port refuses: one it already holds and one it gets later
// both keep the stale generation identifier, and its normal stop stays a
// confirmed close.
func TestFencedPublicationKeepsEachRefusalApart(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var problems []string
	stops := 0
	r := single(t, contract.RetryPolicy{}, &startScript{onStop: func(ctx context.Context, i *testInstance) contract.CloseReport {
		mu.Lock()
		defer mu.Unlock()
		stops++
		paths, err := publishers(i.session)
		if err != nil {
			return contract.CloseReport{Err: err}
		}
		attempts := map[string]func() error{
			"identity": func() error {
				_, err := i.session.(contract.ResourceIdentitySession).ResourceIdentity().Allocate(contract.NodeKey{})
				return err
			},
		}
		for path, publisher := range paths {
			attempts[path] = func() error {
				_, err := publisher.Begin(ctx)
				return err
			}
		}
		report := contract.CloseReport{Confirmed: true}
		for changed, change := range attempts {
			for path, attempt := range attempts {
				refusal, ok := change().(*v1.Error)
				if !ok {
					return contract.CloseReport{Err: errors.New("the refusal is no direct error")}
				}
				held := attempt()
				refusal.ID, refusal.Detail = v1.InvalidValue, "reclassified by the driver"
				for when, err := range map[string]error{"before": held, "after": attempt()} {
					if v1.ErrorIdentifier(err) != v1.StaleDriverGeneration || !isFencedRefusal(err) {
						problems = append(problems, path+" returned "+when+" a change through "+changed+": "+err.Error())
						report = contract.CloseReport{Err: err}
					}
				}
				if refusal.ID != v1.InvalidValue {
					problems = append(problems, path+" wrote to the error the driver holds")
				}
			}
		}
		return report
	}}, "bus.one")
	r.pub.session = func(s *testSession) contract.Session { return identityObservationTestSession{s} }
	defer r.close()
	r.build("inc1", false)
	r.start()
	r.waitState("bus.one", ObservedRunning)
	r.decide("bus.one", MethodStop)
	waitFor(t, "the end of the stop", func() bool {
		st := r.status("bus.one")
		return st.ObservedState == ObservedStopped || st.SafetyQuarantined
	})
	mu.Lock()
	defer mu.Unlock()
	if stops != 1 || len(problems) != 0 {
		t.Errorf("%d stops, want one; %q", stops, problems)
	}
	if st := r.status("bus.one"); st.ObservedState != ObservedStopped || st.SafetyQuarantined {
		t.Fatalf("after a normal stop = %+v", st)
	}
}

// Work refused at the same time can be written to at the same time: under the
// race detector no refusal is reachable from another caller or from the tracker.
func TestFencedRefusalsOfConcurrentCallersAreIndependent(t *testing.T) {
	t.Parallel()
	track := newTracker()
	track.fence()
	publisher := trackedPublisher{inner: &testPublisher{}, track: track}
	identity := trackedResourceIdentity{ResourceIdentity: testResourceIdentity{}, track: track}
	var wg sync.WaitGroup
	for caller := 0; caller < 8; caller++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for attempt := 0; attempt < 50; attempt++ {
				_, err := publisher.Begin(context.Background())
				if caller%2 == 1 {
					_, err = identity.Allocate(contract.NodeKey{})
				}
				refusal, ok := err.(*v1.Error)
				if !ok || !isFencedRefusal(err) {
					t.Errorf("caller %d: refusal = %v", caller, err)
					return
				}
				refusal.ID, refusal.Detail = v1.InvalidValue, "reclassified by the driver"
			}
		}()
	}
	wg.Wait()
}
