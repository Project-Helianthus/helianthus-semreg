package driver

// FailureClass identifies the kind of a failed start or lost connection.
type FailureClass string

const (
	// FailureDialFailed reports that a connection could not be established.
	FailureDialFailed FailureClass = "DIAL_FAILED"
	// FailureTimeout reports that an attempt or connection exceeded its time limit.
	FailureTimeout FailureClass = "TIMEOUT"
	// FailureTransportClosed reports that an established connection was closed or lost.
	FailureTransportClosed FailureClass = "TRANSPORT_CLOSED"
	// FailureOther covers other failures.
	FailureOther FailureClass = "OTHER"
)

// Valid reports whether the class is in the closed set.
func (class FailureClass) Valid() bool {
	switch class {
	case FailureDialFailed, FailureTimeout, FailureTransportClosed, FailureOther:
		return true
	}
	return false
}

// FailureDetail describes a failure for the host's retry status. The zero value
// omits detail. A nonempty detail with an invalid class is reported as
// FailureOther. Cause is short display text and must omit sensitive information.
type FailureDetail struct {
	Class FailureClass
	Cause string
}

// RejectedConfiguration is an optional interface on an error returned by
// Instance.Start. The host uses errors.As and treats a true result as a
// non-retryable configuration rejection.
type RejectedConfiguration interface {
	ConfigRejected() bool
}

// DetailedFailure is an optional interface on an error returned by
// Instance.Start. The host uses errors.As to obtain detail for a retryable
// failure. The detail does not determine whether an error is retryable.
type DetailedFailure interface {
	FailureDetail() FailureDetail
}

// TerminalFailureDetailSource is optional on an Instance that implements
// TerminalFailureSource. When the signal closes for an admitted instance
// whose plan permits retry, the host reads the detail once. The instance must
// make the detail available before closing the signal and return it promptly.
type TerminalFailureDetailSource interface {
	TerminalFailureDetail() FailureDetail
}
