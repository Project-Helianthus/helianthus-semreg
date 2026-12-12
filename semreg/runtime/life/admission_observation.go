package life

import (
	"context"
	"sync"
	"time"
)

// NativeStart identifies one invocation of a managed driver's Start. Replacements
// can share the instance, source epoch and host generation. Compare the entire
// value to identify the native attempt within this process.
type NativeStart struct {
	InstanceID     InstanceID
	Epoch          SourceEpoch
	HostGeneration DriverGeneration
	token          *byte
}

type nativeStartKey struct{}

// NativeStartFromContext returns the identity assigned by the host to this
// exact Start call when admission observation is enabled. An embedding
// adapter can associate it with the native callbacks for the call before
// delegating to the driver.
func NativeStartFromContext(ctx context.Context) (NativeStart, bool) {
	start, ok := ctx.Value(nativeStartKey{}).(NativeStart)
	return start, ok
}

// AdmissionEventKind identifies a native start's lifecycle milestone.
type AdmissionEventKind string

const (
	// NativeStarted records a successful Instance.Start still owned by the
	// current, unfenced host lifetime.
	NativeStarted AdmissionEventKind = "STARTED"
	// NativeAdmitted records the guarded RUNNING transition for that start.
	NativeAdmitted AdmissionEventKind = "ADMITTED"
	// NativeLost records an accepted provider loss. A loss before admission
	// has a Started event and no Admitted event.
	NativeLost AdmissionEventKind = "LOST"
	// NativeRetired records fencing of the start. Close proof is separate.
	NativeRetired AdmissionEventKind = "RETIRED"
	// NativeRetryScheduled records a committed retry after a failed Instance.Start
	// or accepted provider loss.
	// It remains evidence of the decision if the retry is later canceled.
	NativeRetryScheduled AdmissionEventKind = "RETRY_SCHEDULED"
)

// AdmissionEvent is one process-local decision concerning Start.
type AdmissionEvent struct {
	Kind  AdmissionEventKind
	Start NativeStart
	// NextAttempt and NextAttemptUTC are the retry ordinal and due time.
	// They are set only for NativeRetryScheduled.
	NextAttempt    int
	NextAttemptUTC time.Time
}

// AdmissionPage is the ordered evidence after a reader's previous cursor.
// Gap means evidence was lost. Discard conclusions that depend on the missing
// events and resume at Next. Changed closes when more evidence is recorded.
type AdmissionPage struct {
	Events  []AdmissionEvent
	Next    uint64
	Gap     bool
	Changed <-chan struct{}
}

// AdmissionObservation is the optional journal of native admission decisions
// for one host. Its zero value is ready to use. It retains the default
// lifecycle event window and runs no consumer code.
type AdmissionObservation struct {
	mu      sync.Mutex
	events  [DefaultEventCapacity]AdmissionEvent
	last    uint64
	changed chan struct{}
}

type admissionObservationKey struct{}

// WithAdmissionObservation installs observation through the context passed to
// Site.Start, Runtime.Start or Supervisor.Start. Use one journal per host.
// The journal remains readable after the host stops.
func WithAdmissionObservation(ctx context.Context, observation *AdmissionObservation) context.Context {
	return context.WithValue(ctx, admissionObservationKey{}, observation)
}

// Read returns detached evidence and a notification acquired atomically with
// it. Read(0) starts at the beginning. Read(page.Next) continues the stream.
func (o *AdmissionObservation) Read(after uint64) AdmissionPage {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.changed == nil {
		o.changed = make(chan struct{})
	}
	page := AdmissionPage{Next: o.last, Changed: o.changed}
	if after > o.last || o.last-after > uint64(len(o.events)) {
		page.Gap = true
		return page
	}
	page.Events = make([]AdmissionEvent, o.last-after)
	for i := range page.Events {
		page.Events[i] = o.events[(after+uint64(i))%uint64(len(o.events))]
	}
	return page
}

func (o *AdmissionObservation) record(event AdmissionEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events[o.last%uint64(len(o.events))] = event
	o.last++
	if o.changed != nil {
		close(o.changed)
		o.changed = nil
	}
}

// nativeAdmissionRecorder is called only at a guarded manager decision. Its
// implementations record evidence without handing control to an observer.
type nativeAdmissionRecorder interface {
	commitStartAdmission(uint64, func())
	recordStartLoss(uint64) *nativeRetryOrigin
}

func (r *instanceRuntime) commitStartAdmission(generation uint64, commit func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// The native transition and its evidence share an ordering point with
	// the outer fence, which can run independently of the manager lock.
	commit()
	r.recordStartDecisionLocked(NativeAdmitted, generation)
}

func (r *instanceRuntime) recordStartLoss(generation uint64) *nativeRetryOrigin {
	r.mu.Lock()
	defer r.mu.Unlock()
	// The lifetime guard also applies when observation is disabled.
	return &nativeRetryOrigin{corr: r.corr, start: r.recordStartDecisionLocked(NativeLost, generation)}
}

func (r *instanceRuntime) recordStartDecisionLocked(kind AdmissionEventKind, generation uint64) NativeStart {
	if r.startGeneration != 0 && r.startGeneration == generation {
		r.admission.record(AdmissionEvent{Kind: kind, Start: r.nativeStart})
		return r.nativeStart
	}
	return NativeStart{}
}

func (r *instanceRuntime) retireStartLocked() {
	if r.startGeneration != 0 {
		r.admission.record(AdmissionEvent{Kind: NativeRetired, Start: r.nativeStart})
	}
	r.startGeneration = 0
	r.nativeStart = NativeStart{}
}
