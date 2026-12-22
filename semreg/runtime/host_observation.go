package runtime

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

type hostObservations struct {
	mu       sync.Mutex
	primary  *Session
	producer driver.NodeRef
	rt       *Runtime
	opened   map[v1.ResourceID]*Session
}

type hostObservationPublication struct {
	hostPublisher
}

func (p hostObservationPublication) Priority() int32 {
	return p.session.observation.priority
}

func (p hostObservationPublication) FreshnessPolicy() v1.FreshnessPolicy {
	return p.session.observation.freshness
}

func (p hostObservationPublication) Prepare(mutate func(*v1.PublicationBatch)) (v1.PublicationBatch, error) {
	return p.session.Prepare(mutate)
}

func (s *hostSession) OpenObservation(resource v1.ResourceID) (driver.ObservationPublication, error) {
	return s.observations.open(resource)
}

func (p *hostObservations) open(resource v1.ResourceID) (driver.ObservationPublication, error) {
	grant, ok := p.rt.observationGrants[observationGrantKey{observer: p.primary.id, resource: resource}]
	if !ok {
		return nil, fmt.Errorf("runtime: no observation grant for the resource")
	}
	if p.primary.fencedNow() {
		return nil, &v1.Error{ID: v1.StaleDriverGeneration, Detail: "observation publisher is fenced"}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	owner, err := p.rt.svc.observationOwner(grant, resource)
	if err != nil {
		return nil, err
	}
	opened := p.opened[resource]
	if opened == nil || opened.observation.ownerEpoch != owner.spec.Epoch || opened.observation.ownerGen != owner.spec.Generation {
		spec := p.primary.spec
		spec.Asset = owner.spec.Asset
		spec.Source = v1.SourceID("source:observation:" + instanceDigest(life.InstanceID(strings.Join([]string{
			string(p.primary.id), string(spec.Asset), string(resource), string(owner.spec.Epoch), string(owner.spec.Generation),
		}, "\x00"))))
		spec = p.rt.openSpec(spec)
		authority := &observationAuthority{
			owner: owner.id, resource: resource, keys: grant.keys, ownerSource: owner.spec.Source,
			ownerEpoch: owner.spec.Epoch, ownerGen: owner.spec.Generation, priority: grant.priority, freshness: grant.freshness, producer: p.producer, observer: p.primary, ownerSession: owner,
		}
		opened, err = p.rt.svc.openSession(spec, authority)
		if err != nil {
			return nil, err
		}
		if p.opened == nil {
			p.opened = make(map[v1.ResourceID]*Session)
		}
		p.opened[resource] = opened
	}
	return &hostObservationPublication{hostPublisher{session: opened, rt: p.rt}}, nil
}

func (s *Service) observationOwner(grant observationGrantPlan, resource v1.ResourceID) (*Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	owner := grant.owner.ID()
	for i := len(s.sessions) - 1; i >= 0; i-- {
		session := s.sessions[i]
		if session.id != owner || session.observation != nil || s.hidden[session.spec.Asset] {
			continue
		}
		kernel := s.kernels[session.spec.Asset]
		if kernel == nil {
			break
		}
		current, _, _ := kernel.Current()
		authority := observationAuthority{
			owner: owner, resource: resource, ownerSource: session.spec.Source,
			ownerEpoch: session.spec.Epoch, ownerGen: session.spec.Generation, ownerSession: session,
		}
		if err := s.checkObservationOwner(session.spec.Asset, current, &authority); err != nil {
			return nil, err
		}
		return session, nil
	}
	return nil, &v1.Error{ID: v1.IdentityNotQualified, Detail: "observation owner is unavailable"}
}

type observationScope struct {
	asset      v1.AssetID
	source     v1.SourceID
	epoch      v1.SourceEpochID
	generation v1.Uint64
}

func observationScopeOf(spec SessionSpec) observationScope {
	return observationScope{asset: spec.Asset, source: spec.Source, epoch: spec.Epoch, generation: spec.Generation}
}

func (rt *Runtime) retireObservations(ctx context.Context, owns func(SessionSpec) bool) error {
	for _, spec := range rt.svc.observationScopes(owns) {
		if err := rt.svc.retireObservation(ctx, spec); err != nil {
			return err
		}
	}
	return nil
}

func (rt *Runtime) retireMemberObservations(ctx context.Context, member SessionSpec) error {
	return rt.retireObservations(ctx, func(spec SessionSpec) bool {
		return spec.Asset == member.Asset && !rt.svc.observesPeerLocked(spec, member.Source) || spec.Driver == member.Driver && spec.Instance == member.Instance &&
			spec.Generation == member.Generation &&
			(spec.Epoch == member.Epoch || strings.HasPrefix(string(spec.Epoch), string(member.Epoch)+".retry"))
	})
}

// observesPeerLocked reports that the observation session of the spec observes
// another source than owner: on a shared asset its grant belongs to another
// instance. The caller holds the service lock.
func (s *Service) observesPeerLocked(spec SessionSpec, owner v1.SourceID) bool {
	scope := observationScopeOf(spec)
	return slices.ContainsFunc(s.sessions, func(session *Session) bool {
		return session.observation != nil && observationScopeOf(session.spec) == scope && session.observation.ownerSource != owner
	})
}

func (s *Service) observationScopes(owns func(SessionSpec) bool) []SessionSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	var scopes []SessionSpec
	for _, spec := range s.observedScopes {
		if owns(spec) {
			s.stopGeneration(spec.Source, spec.Epoch, spec.Generation)
			scopes = append(scopes, spec)
		}
	}
	return scopes
}

func (s *Service) retireObservation(ctx context.Context, spec SessionSpec) error {
	s.mu.Lock()
	kernel := s.kernels[spec.Asset]
	s.mu.Unlock()
	if kernel == nil {
		return nil
	}
	current, _, _ := kernel.Current()
	if !slices.ContainsFunc(current.Sources, func(source v1.SourceDescriptor) bool {
		return source.SourceID == spec.Source && source.SourceEpochID == spec.Epoch && source.State == v1.SourceCurrent
	}) {
		return nil
	}

	var facts []v1.CandidateID
	for _, envelope := range current.Facts {
		for _, fact := range envelope.Candidates {
			if fact.Origin.SourceID != nil && *fact.Origin.SourceID == spec.Source &&
				fact.SourceEpochID != nil && *fact.SourceEpochID == spec.Epoch &&
				fact.DriverGeneration != nil && *fact.DriverGeneration == spec.Generation {
				facts = append(facts, fact.CandidateID)
			}
		}
	}
	slices.Sort(facts)
	session := &Session{
		svc: s, spec: spec, id: life.Ref{Driver: spec.Driver, Instance: spec.Instance}.ID(),
		delegated: true, retiringObservation: true,
	}
	if len(facts) > 0 {
		if err := commitObservationMaintenance(ctx, session, func(batch *v1.PublicationBatch) {
			batch.FactWithdrawals = facts
		}); err != nil {
			return err
		}
	}
	return commitObservationMaintenance(ctx, session, func(batch *v1.PublicationBatch) {
		batch.SourceRetirements = []v1.SourceEpochID{spec.Epoch}
	})
}

func commitObservationMaintenance(ctx context.Context, session *Session, mutate func(*v1.PublicationBatch)) error {
	batch, err := session.Prepare(mutate)
	if err != nil {
		return err
	}
	tx, err := session.Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		return err
	}
	return tx.Commit(ctx)
}
