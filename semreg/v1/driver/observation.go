package driver

import v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"

// ObservationSession is the optional host port for a managed driver with a
// configured grant to observe a resource in another member's home asset.
type ObservationSession interface {
	Session
	OpenObservation(resource v1.ResourceID) (ObservationPublication, error)
}

// ObservationPublication prepares and commits the observing session's own
// source and observations within the exact grant.
type ObservationPublication interface {
	Publisher
	Priority() int32
	FreshnessPolicy() v1.FreshnessPolicy
	Prepare(func(*v1.PublicationBatch)) (v1.PublicationBatch, error)
}
