package runtime

import (
	"encoding/json"
	"reflect"
	"sort"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func (s *Service) stopGeneration(source v1.SourceID, epoch v1.SourceEpochID, generation v1.Uint64) {
	s.fencedGen[fenceKey(source, epoch, generation)] = true
	for i := range s.routes {
		if s.routes[i].Source == source && s.routes[i].Epoch == epoch && s.routes[i].Generation == generation {
			s.routes[i].Live = false
		}
	}
	for key, declared := range s.generationSources[fenceKey(source, epoch, generation)] {
		ref := driver.SourceRef{For: declared.For, Producer: declared.Producer, PathKey: declared.PathKey}
		s.table.GenerationStopped(ref)
		s.stopped[key] = true
	}
}

// ownDeclaration keeps a declaration with the generation whose batch carried it,
// so a declaration restored from the journal stops with that generation too.
func (s *Service) ownDeclaration(batch v1.PublicationBatch, source driver.Source) {
	generation := fenceKey(batch.SourceID, batch.SourceEpochID, batch.DriverGeneration)
	if s.generationSources == nil {
		s.generationSources = map[string]map[string]driver.Source{}
	}
	if s.generationSources[generation] == nil {
		s.generationSources[generation] = map[string]driver.Source{}
	}
	s.generationSources[generation][sourceKeyOf(source)] = source
}

func candidateGone(before, after v1.Snapshot, id v1.CandidateID, revision v1.Uint64) bool {
	return factCandidate(before, id, revision) != nil && factCandidate(after, id, revision) == nil
}

// heldSnapshot is the snapshot of one commit as the host holds it for the
// sources it admitted a sample of and for the replay history. All of them share
// the one value, so nothing writes to it once holdSnapshot has returned it, and
// a caller that could change what it is given gets a detached copy.
//
// A fact or a collection that equals that of the snapshot held before is that
// earlier value. A commit therefore adds what it changed and one reference for
// each fact, not a copy of the asset.
type heldSnapshot struct {
	rest  v1.Snapshot // without its facts
	facts []*heldFact // in the canonical order of their keys
}

type heldFact struct {
	key      string
	envelope v1.FactEnvelope
}

// holdSnapshot takes over snapshot, which nothing else may hold. previous is the
// snapshot to share equal parts with; it may be nil.
func holdSnapshot(snapshot v1.Snapshot, previous *heldSnapshot) *heldSnapshot {
	if previous == nil {
		previous = &heldSnapshot{}
	}
	h := &heldSnapshot{rest: snapshot}
	h.rest.Facts = nil
	if snapshot.Facts != nil {
		h.facts = make([]*heldFact, len(snapshot.Facts))
	}
	for i, envelope := range snapshot.Facts {
		fact := &heldFact{key: canonicalFactKey(envelope.Key), envelope: envelope}
		if before := previous.fact(fact.key); before != nil && reflect.DeepEqual(before.envelope, envelope) {
			fact = before
		}
		h.facts[i] = fact
	}
	rest, prior := &h.rest, previous.rest
	rest.Sources = sharedList(prior.Sources, rest.Sources)
	rest.Bindings = sharedList(prior.Bindings, rest.Bindings)
	rest.IdentityLinks = sharedList(prior.IdentityLinks, rest.IdentityLinks)
	rest.Retained = sharedList(prior.Retained, rest.Retained)
	rest.Services = sharedList(prior.Services, rest.Services)
	rest.Capabilities = sharedList(prior.Capabilities, rest.Capabilities)
	rest.Fences = sharedList(prior.Fences, rest.Fences)
	rest.Cursors = sharedList(prior.Cursors, rest.Cursors)
	rest.Resources = sharedList(prior.Resources, rest.Resources)
	rest.Relations = sharedList(prior.Relations, rest.Relations)
	rest.RelationAbsences = sharedList(prior.RelationAbsences, rest.RelationAbsences)
	return h
}

func sharedList[T any](prior, next []T) []T {
	if reflect.DeepEqual(prior, next) {
		return prior
	}
	return next
}

// fact is the fact of the canonical key, and nil when the snapshot has none.
func (h *heldSnapshot) fact(key string) *heldFact {
	at := sort.Search(len(h.facts), func(i int) bool { return h.facts[i].key >= key })
	if at == len(h.facts) || h.facts[at].key != key {
		return nil
	}
	return h.facts[at]
}

// snapshot is the held snapshot for a reader inside this package. It shares
// every record, so the reader does not write to it or hand it on.
func (h *heldSnapshot) snapshot() v1.Snapshot {
	if h == nil {
		return v1.Snapshot{}
	}
	out := h.rest
	if h.facts != nil {
		out.Facts = make([]v1.FactEnvelope, len(h.facts))
		for i, fact := range h.facts {
			out.Facts[i] = fact.envelope
		}
	}
	return out
}

// MarshalJSON is the form of the snapshot itself.
func (h *heldSnapshot) MarshalJSON() ([]byte, error) { return json.Marshal(h.snapshot()) }

// Ref names the asset and the snapshot for the source table.
func (h *heldSnapshot) Ref() (v1.AssetID, v1.SnapshotID) { return h.rest.AssetID, h.rest.SnapshotID }

// Carries reports that the fact of the canonical key holds the candidate at that
// revision.
func (h *heldSnapshot) Carries(key string, id v1.CandidateID, revision v1.Uint64) bool {
	fact := h.fact(key)
	if fact == nil || fact.envelope.AssetID != h.rest.AssetID {
		return false
	}
	for _, candidate := range fact.envelope.Candidates {
		if candidate.CandidateID == id && candidate.Revision == revision {
			return true
		}
	}
	return false
}

// snapshotDetacher copies held snapshots for one caller. What the snapshots
// share, their copies share, and no copy shares anything with the host.
type snapshotDetacher struct {
	snapshots map[*heldSnapshot]v1.Snapshot
	facts     map[*heldFact]v1.FactEnvelope
}

func newSnapshotDetacher() snapshotDetacher {
	return snapshotDetacher{snapshots: map[*heldSnapshot]v1.Snapshot{}, facts: map[*heldFact]v1.FactEnvelope{}}
}

func (d snapshotDetacher) detach(h *heldSnapshot) (v1.Snapshot, error) {
	if out, ok := d.snapshots[h]; ok {
		return out, nil
	}
	out, err := cloneValue(h.rest)
	if err != nil {
		return v1.Snapshot{}, err
	}
	if h.facts != nil {
		out.Facts = make([]v1.FactEnvelope, len(h.facts))
	}
	for i, fact := range h.facts {
		envelope, ok := d.facts[fact]
		if !ok {
			if envelope, err = cloneValue(fact.envelope); err != nil {
				return v1.Snapshot{}, err
			}
			d.facts[fact] = envelope
		}
		out.Facts[i] = envelope
	}
	d.snapshots[h] = out
	return out, nil
}

// heldLocked is the committed snapshot of the asset, and nil when it has none.
// The caller holds the service lock.
func (s *Service) heldLocked(asset v1.AssetID) *heldSnapshot {
	kernel := s.kernels[asset]
	id := kernel.CurrentID()
	if id == "" {
		return nil
	}
	if held := s.held[asset]; held != nil && held.rest.SnapshotID == id {
		return held
	}
	// A restore and a withdrawal change the kernel without a publication.
	current, _, _ := kernel.Current()
	s.held[asset] = holdSnapshot(current, s.held[asset])
	return s.held[asset]
}

// committed is the committed snapshot of the asset for a reader inside this
// package, as heldSnapshot.snapshot gives it. It reports false when the asset has
// none.
func (s *Service) committed(asset v1.AssetID) (v1.Snapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.heldLocked(asset)
	return held.snapshot(), held != nil
}

// candidatesOf indexes the current and the retained candidates of a snapshot as
// factCandidate finds them.
func candidatesOf(snapshot v1.Snapshot) map[factLineageKey]*v1.FactCandidate {
	index := map[factLineageKey]*v1.FactCandidate{}
	add := func(candidate *v1.FactCandidate) {
		key := factLineageKey{candidate: candidate.CandidateID, revision: candidate.Revision}
		if index[key] == nil {
			index[key] = candidate
		}
	}
	for _, envelope := range snapshot.Facts {
		for i := range envelope.Candidates {
			add(&envelope.Candidates[i])
		}
	}
	for i := range snapshot.Retained {
		add(&snapshot.Retained[i].Candidate)
	}
	return index
}

// sessionSource is a declaration of a session with the key of its source, which
// a later declaration of the same source does not change.
type sessionSource struct {
	driver.Source
	key string
}

// declareSource adds a declaration to the session, or replaces that of the same
// source at its place.
func (s *Session) declareSource(key string, source driver.Source) {
	if at, ok := s.sourceAt[key]; ok {
		s.sources[at].Source = source
		return
	}
	if s.sourceAt == nil {
		s.sourceAt = map[string]int{}
	}
	s.sourceAt[key] = len(s.sources)
	s.sources = append(s.sources, sessionSource{Source: source, key: key})
}

// sampleAdmission is what the admission of one commit's samples reads, prepared
// once: the snapshot the commit makes and the staged samples by their source.
type sampleAdmission struct {
	member     *heldSnapshot
	candidates map[factLineageKey]*v1.FactCandidate
	upserted   map[v1.CandidateID]bool
	// sampled holds, under the key of its source, each staged candidate.
	sampled map[string]map[v1.CandidateID]bool
}

func prepareAdmission(staged stagedCommit, member *heldSnapshot) *sampleAdmission {
	a := &sampleAdmission{
		member: member, candidates: candidatesOf(member.snapshot()),
		upserted: map[v1.CandidateID]bool{}, sampled: map[string]map[v1.CandidateID]bool{},
	}
	for _, candidate := range staged.batch.FactUpserts {
		a.upserted[candidate.CandidateID] = true
	}
	for _, sample := range staged.samples {
		key := sourceKeyOf(sample.From)
		if a.sampled[key] == nil {
			a.sampled[key] = map[v1.CandidateID]bool{}
		}
		a.sampled[key][sample.Candidate.CandidateID] = true
	}
	return a
}

// candidate is the committed candidate a staged sample names.
func (a *sampleAdmission) candidate(sample driver.Sample) *v1.FactCandidate {
	return a.candidates[factLineageKey{candidate: sample.Candidate.CandidateID, revision: sample.Candidate.Revision}]
}

// each calls admit for every source of the list that has a staged sample, in the
// order of the list, with each candidate of its fact that the batch upserted and
// the sample names. The committed revision can be another than the staged one.
func (a *sampleAdmission) each(list []sessionSource, admit func(driver.Source, v1.FactCandidate) error) error {
	for _, source := range list {
		sampled := a.sampled[source.key]
		if sampled == nil {
			continue
		}
		fact := a.member.fact(canonicalFactKey(source.For.Key))
		if fact == nil {
			continue
		}
		for _, candidate := range fact.envelope.Candidates {
			if !a.upserted[candidate.CandidateID] || !sampled[candidate.CandidateID] {
				continue
			}
			if err := admit(source.Source, candidate); err != nil {
				return err
			}
		}
	}
	return nil
}
