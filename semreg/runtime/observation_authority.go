package runtime

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type publicationOwnership struct {
	ownerOf        map[v1.AssetID]life.InstanceID
	observedScopes map[observationScope]SessionSpec
}

type observationAuthority struct {
	owner        life.InstanceID
	resource     v1.ResourceID
	keys         map[string]bool
	ownerSource  v1.SourceID
	ownerEpoch   v1.SourceEpochID
	ownerGen     v1.Uint64
	priority     int32
	freshness    v1.FreshnessPolicy
	producer     driver.NodeRef
	observer     *Session
	ownerSession *Session
}

func (a *observationAuthority) admits(staged stagedCommit) error {
	batch := staged.batch
	if len(batch.GenerationFences)+len(batch.SourceRetirements)+
		len(batch.ResourceUpserts)+len(batch.RelationUpserts)+len(batch.RelationWithdrawals)+
		len(batch.AbsenceUpserts)+len(batch.AbsenceWithdrawals)+len(batch.ServiceUpserts)+
		len(batch.ServiceWithdrawals)+len(batch.CapabilityUpserts)+len(batch.CapabilityWithdrawals)+
		len(staged.routes)+len(staged.links)+len(staged.serials)+len(staged.drop)+len(staged.ops) != 0 || staged.hasLine {
		return fmt.Errorf("runtime: an observation source can publish only its observations")
	}
	for _, link := range batch.IdentityLinkUpserts {
		if link.Resource == nil || *link.Resource != a.resource {
			return fmt.Errorf("runtime: an observation binding must name the granted resource")
		}
	}
	for _, source := range staged.sources {
		if !a.admitsSource(source) {
			return fmt.Errorf("runtime: observation source is outside the grant")
		}
	}
	samples := make(map[v1.CandidateID]driver.Sample, len(staged.samples))
	for _, sample := range staged.samples {
		fact := sample.Candidate
		if !a.admitsSource(sample.From) || !a.admitsFact(batch, fact) || canonicalFactKey(sample.From.For.Key) != canonicalFactKey(fact.Key) {
			return fmt.Errorf("runtime: observation sample is outside the grant")
		}
		if _, duplicate := samples[fact.CandidateID]; duplicate {
			return fmt.Errorf("runtime: observation requires one sample per fact")
		}
		samples[fact.CandidateID] = sample
	}
	for _, fact := range batch.FactUpserts {
		sample, exists := samples[fact.CandidateID]
		if !a.admitsFact(batch, fact) || !exists || !reflect.DeepEqual(sample.Candidate, fact) {
			return fmt.Errorf("runtime: observation fact requires a scoped source and sample")
		}
		delete(samples, fact.CandidateID)
	}
	if len(samples) != 0 {
		return fmt.Errorf("runtime: observation sample requires a fact in the same batch")
	}
	return nil
}

func (a *observationAuthority) admitsFact(batch v1.PublicationBatch, fact v1.FactCandidate) bool {
	return fact.Origin.Kind == v1.OriginNativeObservation && a.admitsKey(fact.Key) && fact.FreshnessPolicy == a.freshness &&
		fact.Origin.SourceID != nil && *fact.Origin.SourceID == batch.SourceID &&
		fact.SourceEpochID != nil && *fact.SourceEpochID == batch.SourceEpochID &&
		fact.DriverGeneration != nil && *fact.DriverGeneration == batch.DriverGeneration
}

func (a *observationAuthority) admitsSource(source driver.Source) bool {
	return source.For.Subject.ID == a.resource && source.For.Subject.Bridge == a.producer.Bridge &&
		source.Priority == a.priority && a.admitsKey(source.For.Key) && a.admitsProducer(source.Producer)
}

func (a *observationAuthority) admitsProducer(producer driver.NodeRef) bool {
	return producer.Bridge == a.producer.Bridge &&
		(producer.ID == a.producer.ID || strings.HasPrefix(string(producer.ID), string(a.producer.ID)+"/"))
}

func (a *observationAuthority) admitsWithdrawals(batch v1.PublicationBatch, snapshot v1.Snapshot) error {
	for _, id := range batch.FactWithdrawals {
		if !slices.ContainsFunc(snapshot.Facts, func(envelope v1.FactEnvelope) bool {
			return a.admitsKey(envelope.Key) && slices.ContainsFunc(envelope.Candidates, func(fact v1.FactCandidate) bool {
				return fact.CandidateID == id && fact.Origin.SourceID != nil && *fact.Origin.SourceID == batch.SourceID &&
					fact.SourceEpochID != nil && *fact.SourceEpochID == batch.SourceEpochID &&
					fact.DriverGeneration != nil && *fact.DriverGeneration == batch.DriverGeneration
			})
		}) {
			return fmt.Errorf("runtime: observation withdrawal is outside the grant")
		}
	}
	return nil
}

func (a *observationAuthority) admitsKey(key v1.FactKey) bool {
	return a.keys[canonicalFactKey(key)]
}

// Called with the service lock held, so the owner fence and the accepted
// publication share one ordering.
func (s *Service) checkObservationOwner(asset v1.AssetID, snapshot v1.Snapshot, grant *observationAuthority) error {
	if s.ownerOf[asset] != grant.owner || s.failed[grant.owner] ||
		s.observationMemberFenced(grant.ownerSession) || s.observationMemberFenced(grant.observer) {
		return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "observation resource owner changed"}
	}
	ownerCurrent := slices.ContainsFunc(snapshot.Cursors, func(cursor v1.PublicationCursor) bool {
		return cursor.SourceID == grant.ownerSource && cursor.SourceEpochID == grant.ownerEpoch &&
			cursor.DriverGeneration == grant.ownerGen && !cursor.Fenced
	})
	resourceCurrent := slices.ContainsFunc(snapshot.Resources, func(resource v1.Resource) bool {
		return resource.ResourceID == grant.resource && resource.State == v1.ResourceCurrent
	})
	sourceCurrent := slices.ContainsFunc(snapshot.Sources, func(source v1.SourceDescriptor) bool {
		return source.SourceID == grant.ownerSource && source.SourceEpochID == grant.ownerEpoch && source.State == v1.SourceCurrent
	})
	if !ownerCurrent || !sourceCurrent || !resourceCurrent {
		return &v1.Error{ID: v1.IdentityNotQualified, Detail: "observation resource is not current"}
	}
	return nil
}

func (s *Service) observationMemberFenced(member *Session) bool {
	if member == nil {
		return false
	}
	spec := member.spec
	return s.failed[member.id] || s.fencedGen[fenceKey(spec.Source, spec.Epoch, spec.Generation)]
}

// ObservationGrant is a trusted installation declaration allowing an observing
// instance to provide the named facts on a resource in its owner's home asset.
type ObservationGrant struct {
	Owner     life.Ref
	Observer  life.Ref
	Resource  v1.ResourceID
	Keys      []v1.FactKey
	Priority  int32
	Freshness v1.FreshnessPolicy
}

type observationGrantKey struct {
	observer life.InstanceID
	resource v1.ResourceID
}

type observationGrantPlan struct {
	owner     life.Ref
	keys      map[string]bool
	priority  int32
	freshness v1.FreshnessPolicy
}

func (rt *Runtime) setObservationGrants(grants []ObservationGrant) error {
	rt.observationGrants = make(map[observationGrantKey]observationGrantPlan, len(grants))
	for _, grant := range grants {
		owner, observer := grant.Owner.ID(), grant.Observer.ID()
		if _, ok := rt.byID[owner]; !ok {
			return fmt.Errorf("%w: observation owner is not a planned instance", life.ErrInvalidConfig)
		}
		if _, ok := rt.byID[observer]; !ok || owner == observer || grant.Resource.Validate() != nil || len(grant.Keys) == 0 || grant.Freshness.Validate() != nil {
			return fmt.Errorf("%w: invalid observation grant", life.ErrInvalidConfig)
		}
		index := observationGrantKey{observer: observer, resource: grant.Resource}
		if _, ok := rt.observationGrants[index]; ok {
			return fmt.Errorf("%w: duplicate observation grant", life.ErrInvalidConfig)
		}
		seen := map[string]bool{}
		for _, key := range grant.Keys {
			pack := v1.PackRef{ID: key.PackID, Version: key.PackVersion}
			subject, ok := rt.svc.catalog.FactSubject(pack, key.FactID)
			if key.Validate() != nil || !ok || !subject.Resolved || !slices.ContainsFunc(key.Dimensions, func(d v1.Dimension) bool {
				return d.ID == subject.Dimension && d.Value.Kind == v1.ValueText && d.Value.Text != nil && *d.Value.Text == string(grant.Resource)
			}) {
				return fmt.Errorf("%w: observation fact does not resolve to the granted resource", life.ErrInvalidConfig)
			}
			canonical := canonicalFactKey(key)
			if seen[canonical] {
				return fmt.Errorf("%w: duplicate observation fact", life.ErrInvalidConfig)
			}
			seen[canonical] = true
		}
		rt.observationGrants[index] = observationGrantPlan{owner: grant.Owner, keys: seen, priority: grant.Priority, freshness: grant.Freshness}
	}
	return nil
}
