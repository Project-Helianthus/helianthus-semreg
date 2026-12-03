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
	for _, session := range s.sessions {
		if session.spec.Source != source || session.spec.Epoch != epoch || session.spec.Generation != generation {
			continue
		}
		for _, declared := range session.sources {
			ref := driver.SourceRef{For: declared.For, Producer: declared.Producer, PathKey: declared.PathKey}
			s.table.GenerationStopped(ref)
			s.stopped[sourceKeyOf(declared)] = true
		}
	}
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
