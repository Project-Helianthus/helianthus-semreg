package life

// ObservedState records the manager's current view of a driver.
type ObservedState string

// These values distinguish disabled, transitional and settled driver states.
const (
	ObservedDisabled ObservedState = "DISABLED"
	ObservedStopped  ObservedState = "STOPPED"
	ObservedStarting ObservedState = "STARTING"
	ObservedRunning  ObservedState = "RUNNING"
	ObservedDegraded ObservedState = "DEGRADED"
	ObservedBackoff  ObservedState = "BACKOFF"
	ObservedStopping ObservedState = "STOPPING"
	ObservedFailed   ObservedState = "FAILED"
)

// ReasonCode explains a lifecycle state or transition.
type ReasonCode string

// These reason codes describe lifecycle decisions and failure classes.
const (
	ReasonNone                  ReasonCode = "NONE"
	ReasonConfigDisabled        ReasonCode = "CONFIG_DISABLED"
	ReasonOperatorStopped       ReasonCode = "OPERATOR_STOPPED"
	ReasonStartRequested        ReasonCode = "START_REQUESTED"
	ReasonStopRequested         ReasonCode = "STOP_REQUESTED"
	ReasonConfigInvalid         ReasonCode = "CONFIG_INVALID"
	ReasonProviderUnavailable   ReasonCode = "PROVIDER_UNAVAILABLE"
	ReasonDependencyUnavailable ReasonCode = "DEPENDENCY_UNAVAILABLE"
	ReasonRuntimeNotReady       ReasonCode = "RUNTIME_NOT_READY"
	ReasonCapabilityDegraded    ReasonCode = "CAPABILITY_DEGRADED"
	ReasonRetryScheduled        ReasonCode = "RETRY_SCHEDULED"
	ReasonRetryExhausted        ReasonCode = "RETRY_EXHAUSTED"
	ReasonStopTimeout           ReasonCode = "STOP_TIMEOUT"
	ReasonCloseUnconfirmed      ReasonCode = "CLOSE_UNCONFIRMED"
	ReasonInternalError         ReasonCode = "INTERNAL_ERROR"
)

// Capability identifies a class of driver functions subject to lifecycle admission.
type Capability string

// These capabilities mark discovery, I/O, evidence and projection independently.
const (
	CapabilityDiscovery          Capability = "DISCOVERY"
	CapabilityRead               Capability = "READ"
	CapabilityWrite              Capability = "WRITE"
	CapabilityPairing            Capability = "PAIRING"
	CapabilityTopology           Capability = "TOPOLOGY"
	CapabilityRawEvidence        Capability = "RAW_EVIDENCE"
	CapabilitySemanticProjection Capability = "SEMANTIC_PROJECTION"
)
