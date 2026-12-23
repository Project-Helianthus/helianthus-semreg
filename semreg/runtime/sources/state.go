package sources

import (
	"fmt"
	"sort"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// Entry is one source of the table as the recovery state keeps it. The member
// snapshot of its sample is not kept: resolution reads the member from the
// evaluations the caller passes.
type Entry struct {
	Source      driver.Source     `json:"source"`
	Stopped     bool              `json:"stopped,omitempty"`
	Asset       v1.AssetID        `json:"asset,omitempty"`
	Sample      *v1.FactCandidate `json:"sample,omitempty"`
	Acquisition *Acquisition      `json:"acquisition,omitempty"`
	Removal     FactRemovalCause  `json:"removal,omitempty"`
}

// Acquisition is the comparison fields and the receipt of the latest acquisition
// of a source.
type Acquisition struct {
	Asset      v1.AssetID          `json:"asset"`
	Candidate  v1.CandidateID      `json:"candidate"`
	Epoch      *v1.SourceEpochID   `json:"epoch,omitempty"`
	Generation *v1.Uint64          `json:"generation,omitempty"`
	Identity   string              `json:"identity"`
	ReceivedAt v1.TimePoint        `json:"received_at"`
	Receipt    v1.MonotonicPoint   `json:"receipt"`
	Stamp      driver.ReceiptStamp `json:"stamp"`
}

// Entries returns every declared source with its sample and acquisition, in the
// order of the source keys.
func (t *Table) Entries() []Entry {
	t.mu.Lock()
	defer t.mu.Unlock()
	keys := make([]string, 0, len(t.entries))
	for key := range t.entries {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]Entry, 0, len(keys))
	for _, key := range keys {
		e := t.entries[key]
		kept := Entry{Source: clone(e.source), Stopped: e.stopped, Asset: e.asset, Removal: e.removal}
		if e.sample != nil {
			candidate := clone(e.sample.candidate)
			kept.Sample = &candidate
		}
		if a := e.acq; a != nil {
			kept.Acquisition = &Acquisition{Asset: a.asset, Candidate: a.candidate, Epoch: clone(a.epoch), Generation: clone(a.generation), Identity: a.identity, ReceivedAt: a.receivedAt, Receipt: a.receipt, Stamp: a.stamp}
		}
		out = append(out, kept)
	}
	return out
}

// Restore puts entries Entries returned into the table. An entry of the same
// source is replaced. On an error the table is unchanged.
func (t *Table) Restore(entries []Entry) error {
	for _, kept := range entries {
		if err := kept.Source.Validate(); err != nil {
			return err
		}
		if kept.Sample != nil && kept.Acquisition == nil {
			return fmt.Errorf("a stored sample has no acquisition")
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, kept := range entries {
		e := &entry{source: clone(kept.Source), element: elementKey(kept.Source.For), stopped: kept.Stopped, asset: kept.Asset, removal: kept.Removal}
		if kept.Sample != nil {
			e.sample = &held{candidate: clone(*kept.Sample)}
		}
		if a := kept.Acquisition; a != nil {
			e.acq = &acquisition{asset: a.Asset, candidate: a.Candidate, epoch: clone(a.Epoch), generation: clone(a.Generation), identity: a.Identity, receivedAt: a.ReceivedAt, receipt: a.Receipt, stamp: a.Stamp}
		}
		t.entries[refKey(refOf(e.source))] = e
	}
	return nil
}
