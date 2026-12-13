package driver

import (
	"context"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// NativeObservation is a snapshot of one retained member. Encoded follows the
// member schema and units. Raw carries the optional native bytes for that sample.
type NativeObservation struct {
	Encoded      []byte
	Raw          []byte
	Verification string
	ReceivedAt   *v1.TimePoint
	Freshness    v1.Freshness
	// Age is elapsed nanoseconds since receipt. A nil age is unknown.
	Age *v1.Uint64
	// Revision, when supplied, pins a successful observation at tree capture.
	Revision *v1.Uint64
	Derived  bool
	// Name is the optional native name of a value whose interpretation is undefined.
	Name string
	// Absent reports that no observation is held. Leave payloads, receipt time and age unset.
	Absent bool
}

// ObservedReader returns one coherent, detached snapshot of an already retained
// observation. It performs no transport I/O or acquisition scheduling. Report an
// absent sample with a nil error. Readers projecting a shared retained source can
// pass their context to a shared OncePerCapture wrapper.
type ObservedReader func(context.Context) (NativeObservation, error)
