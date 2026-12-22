package runtime

import (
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

func sampleStaged(samples []driver.Sample, source driver.Source, id v1.CandidateID) bool {
	key := sourceKeyOf(source)
	for _, sample := range samples {
		if sourceKeyOf(sample.From) == key && sample.Candidate.CandidateID == id {
			return true
		}
	}
	return false
}

func upserted(batch v1.PublicationBatch, id v1.CandidateID) bool {
	for _, candidate := range batch.FactUpserts {
		if candidate.CandidateID == id {
			return true
		}
	}
	return false
}
