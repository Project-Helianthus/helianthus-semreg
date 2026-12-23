package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/identity"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// The recovery file holds the accepted state and the latest accepted entries.
// An entry that leaves those is applied, by the replay itself, to a private
// runtime that holds one asset, and what that runtime holds is stored. The state
// is therefore what a replay of every earlier entry builds, and its size follows
// what is published, not how often.

// recoveryTail is the number of latest accepted entries the file keeps as
// entries. A restart replays them on top of the state.
const recoveryTail = 3

// recoveryState is the accepted state of every entry that left the tail.
type recoveryState struct {
	Position uint64           `json:"position"`
	Assets   []*assetRecovery `json:"assets,omitempty"`
}

// assetRecovery is the state of one asset. Publishers are the instances that
// published on it, in the order they first did, and Observers those that
// observed it. A lane is the same state without the entries of some publishers:
// the asset is restored from it when exactly those have moved to other assets.
// Lanes are kept without one publisher, with only one and with none, which is
// every choice for up to three publishers.
type assetRecovery struct {
	Asset      v1.AssetID        `json:"asset"`
	Graph      bool              `json:"graph,omitempty"`
	Publishers []life.InstanceID `json:"publishers,omitempty"`
	Observers  []life.InstanceID `json:"observers,omitempty"`
	State      json.RawMessage   `json:"state,omitempty"`
	Lanes      []recoveryLane    `json:"lanes,omitempty"`
}

type recoveryLane struct {
	// Without is sorted.
	Without []life.InstanceID `json:"without"`
	State   json.RawMessage   `json:"state,omitempty"`
}

// join adds a publisher to the asset. Each state the asset holds goes on to
// take the newcomer's entries, and a copy of it goes without them.
func (a *assetRecovery) join(id life.InstanceID) {
	count := len(a.Publishers) + 1
	kept := func(without []life.InstanceID) bool { return len(without) <= 1 || len(without) >= count-1 }
	var lanes []recoveryLane
	for _, lane := range append([]recoveryLane{{State: a.State}}, a.Lanes...) {
		if len(lane.Without) > 0 && kept(lane.Without) {
			lanes = append(lanes, lane)
		}
		without := append(slices.Clone(lane.Without), id)
		slices.Sort(without)
		if kept(without) {
			lanes = append(lanes, recoveryLane{Without: without, State: bytes.Clone(lane.State)})
		}
	}
	a.Publishers, a.Lanes = append(a.Publishers, id), lanes
}

func (s *recoveryState) asset(record journalRecord) *assetRecovery {
	at := sort.Search(len(s.Assets), func(i int) bool { return s.Assets[i].Asset >= record.Asset })
	if at == len(s.Assets) || s.Assets[at].Asset != record.Asset {
		s.Assets = slices.Insert(s.Assets, at, &assetRecovery{Asset: record.Asset, Graph: record.Graph})
	}
	return s.Assets[at]
}

// history names, for the decisions on moved instances, who the state holds
// entries of. These items carry no batch and are not replayed.
func (s *recoveryState) history() []replayItem {
	if s == nil {
		return nil
	}
	var items []replayItem
	add := func(owner life.InstanceID, asset v1.AssetID, delegated bool) {
		items = append(items, replayItem{owner: owner, record: journalRecord{Instance: owner, Asset: asset, Delegated: delegated}, stored: true})
	}
	for _, asset := range s.Assets {
		for _, owner := range asset.Publishers {
			add(owner, asset.Asset, false)
		}
		for _, owner := range asset.Observers {
			add(owner, asset.Asset, true)
		}
	}
	return items
}

// replayedState is what replay has built for one asset. Records and Snapshots
// hold each snapshot record once, however many snapshots carry it.
type replayedState struct {
	Records     []json.RawMessage                  `json:"records,omitempty"`
	Snapshots   []packedSnapshot                   `json:"snapshots,omitempty"`
	Current     *int                               `json:"current,omitempty"`
	Results     []storedResult                     `json:"results,omitempty"`
	Owner       life.InstanceID                    `json:"owner,omitempty"`
	Sources     []storedSource                     `json:"sources,omitempty"`
	Table       []sources.Entry                    `json:"table,omitempty"`
	Generations []storedGeneration                 `json:"generations,omitempty"`
	Fenced      []string                           `json:"fenced,omitempty"`
	Routes      []storedRoute                      `json:"routes,omitempty"`
	Issuers     map[v1.CandidateID]life.InstanceID `json:"issuers,omitempty"`
	Retirements map[v1.Digest]*journalRetirement   `json:"retirements,omitempty"`
	Observed    []storedScope                      `json:"observed,omitempty"`
	Links       []storedLink                       `json:"links,omitempty"`
	Serials     []storedSerial                     `json:"serials,omitempty"`
	Ledger      []driver.Source                    `json:"ledger,omitempty"`
	Applied     map[v1.SourceID]uint64             `json:"applied,omitempty"`
	Failed      []life.InstanceID                  `json:"failed,omitempty"`
}

// packedSnapshot is a snapshot whose list members name records by index.
type packedSnapshot struct {
	Fields map[string]json.RawMessage `json:"fields"`
	Lists  map[string][]int           `json:"lists,omitempty"`
}

type storedResult struct {
	Source     v1.SourceID      `json:"source"`
	Epoch      v1.SourceEpochID `json:"epoch"`
	Generation v1.Uint64        `json:"generation"`
	Snapshot   int              `json:"snapshot"`
}

type storedSource struct {
	Key      string         `json:"key"`
	Declared *driver.Source `json:"declared,omitempty"`
	Basis    *int           `json:"basis,omitempty"`
	Asset    v1.AssetID     `json:"asset,omitempty"`
	Stopped  *bool          `json:"stopped,omitempty"`
	Owner    *factOwner     `json:"owner,omitempty"`
}

type storedGeneration struct {
	Key     string          `json:"key"`
	Sources []driver.Source `json:"sources"`
}

type storedRoute struct {
	Route    routeRec `json:"route"`
	Position uint64   `json:"position"`
}

type storedScope struct {
	Driver     driver.DriverKind  `json:"driver"`
	Instance   driver.InstanceKey `json:"instance"`
	Asset      v1.AssetID         `json:"asset"`
	Source     v1.SourceID        `json:"source"`
	Epoch      v1.SourceEpochID   `json:"epoch"`
	Generation v1.Uint64          `json:"generation"`
	Graph      bool               `json:"graph,omitempty"`
}

type storedLink struct {
	Publisher identity.Publisher `json:"publisher"`
	Claim     driver.LinkClaim   `json:"claim"`
}

type storedSerial struct {
	Publisher identity.Publisher             `json:"publisher"`
	Claim     driver.ManufacturerSerialClaim `json:"claim"`
}

// snapshotPacker fills the records and snapshots of one state.
type snapshotPacker struct {
	state   *replayedState
	records map[string]int
	ids     map[v1.SnapshotID]int
}

func (p *snapshotPacker) add(snapshot v1.Snapshot) (int, error) {
	if at, ok := p.ids[snapshot.SnapshotID]; ok {
		return at, nil
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return 0, err
	}
	packed := packedSnapshot{Lists: map[string][]int{}}
	if err := json.Unmarshal(raw, &packed.Fields); err != nil {
		return 0, err
	}
	names := make([]string, 0, len(packed.Fields))
	for name, value := range packed.Fields {
		if len(value) > 0 && value[0] == '[' {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		var members []json.RawMessage
		if err := json.Unmarshal(packed.Fields[name], &members); err != nil {
			return 0, err
		}
		list := make([]int, len(members))
		for i, member := range members {
			at, ok := p.records[string(member)]
			if !ok {
				at = len(p.state.Records)
				p.records[string(member)] = at
				p.state.Records = append(p.state.Records, member)
			}
			list[i] = at
		}
		packed.Lists[name] = list
		delete(packed.Fields, name)
	}
	at := len(p.state.Snapshots)
	p.state.Snapshots = append(p.state.Snapshots, packed)
	p.ids[snapshot.SnapshotID] = at
	return at, nil
}

func (s *replayedState) snapshot(at int) (v1.Snapshot, error) {
	if at < 0 || at >= len(s.Snapshots) {
		return v1.Snapshot{}, fmt.Errorf("runtime: the stored state has no snapshot %d", at)
	}
	packed := s.Snapshots[at]
	members := make(map[string]json.RawMessage, len(packed.Fields)+len(packed.Lists))
	for name, value := range packed.Fields {
		members[name] = value
	}
	for name, list := range packed.Lists {
		joined := []byte{'['}
		for i, record := range list {
			if record < 0 || record >= len(s.Records) {
				return v1.Snapshot{}, fmt.Errorf("runtime: the stored state has no record %d", record)
			}
			if i > 0 {
				joined = append(joined, ',')
			}
			joined = append(joined, s.Records[record]...)
		}
		members[name] = append(joined, ']')
	}
	raw, err := json.Marshal(members)
	if err != nil {
		return v1.Snapshot{}, err
	}
	var snapshot v1.Snapshot
	err = json.Unmarshal(raw, &snapshot)
	return snapshot, err
}

// loadState puts the stored state of spec's asset into the service: the kernel,
// the source table and what the publications recorded beside them. Routes and
// identity claims are the caller's to place. scoped, when set, gives an
// observation scope the spec a replay of its entries would. On an error the
// service is unchanged.
func (s *Service) loadState(spec SessionSpec, state *replayedState, scoped func(SessionSpec) SessionSpec) error {
	snapshots := make([]v1.Snapshot, len(state.Snapshots))
	for i := range state.Snapshots {
		snapshot, err := state.snapshot(i)
		if err != nil {
			return err
		}
		snapshots[i] = snapshot
	}
	held := func(at int) (v1.Snapshot, error) {
		if at < 0 || at >= len(snapshots) {
			return v1.Snapshot{}, fmt.Errorf("runtime: the stored state has no snapshot %d", at)
		}
		return snapshots[at], nil
	}
	scratch, err := sources.NewTable(s.receipt.now)
	if err != nil {
		return err
	}
	if err := scratch.Restore(state.Table); err != nil {
		return err
	}
	basis := map[string]v1.Snapshot{}
	for _, source := range state.Sources {
		if source.Basis != nil {
			// Each source holds its own copy, as a publication leaves it.
			snapshot, err := state.snapshot(*source.Basis)
			if err != nil {
				return err
			}
			basis[source.Key] = snapshot
		}
	}
	var accepted v1.AcceptedState
	if state.Current != nil {
		if accepted.Current, err = held(*state.Current); err != nil {
			return err
		}
		for _, result := range state.Results {
			snapshot, err := held(result.Snapshot)
			if err != nil {
				return err
			}
			accepted.Results = append(accepted.Results, v1.AcceptedResult{SourceID: result.Source, SourceEpochID: result.Epoch, DriverGeneration: result.Generation, Snapshot: snapshot})
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	asset := spec.Asset
	if state.Current != nil {
		_, existed := s.kernels[asset]
		kernel, err := s.kernel(spec)
		if err != nil {
			return err
		}
		if err := kernel.RestoreState(accepted); err != nil {
			if !existed {
				delete(s.kernels, asset)
			}
			return err
		}
		delete(s.known, asset)
	}
	if err := s.table.Restore(state.Table); err != nil {
		return err
	}
	if state.Owner != "" {
		s.ownerOf[asset] = state.Owner
	}
	for _, source := range state.Sources {
		if source.Declared != nil {
			s.declared[source.Key] = *source.Declared
		}
		if source.Basis != nil {
			s.basis[source.Key] = basis[source.Key]
		}
		if source.Asset != "" {
			s.assetOf[source.Key] = source.Asset
		}
		if source.Stopped != nil {
			s.stopped[source.Key] = *source.Stopped
		}
		if source.Owner != nil {
			s.owners[source.Key] = *source.Owner
		}
	}
	for _, generation := range state.Generations {
		if s.generationSources == nil {
			s.generationSources = map[string]map[string]driver.Source{}
		}
		if s.generationSources[generation.Key] == nil {
			s.generationSources[generation.Key] = map[string]driver.Source{}
		}
		for _, source := range generation.Sources {
			s.generationSources[generation.Key][sourceKeyOf(source)] = source
		}
	}
	for _, key := range state.Fenced {
		s.fencedGen[key] = true
	}
	if len(state.Issuers) > 0 {
		if s.declaredIssuers == nil {
			s.declaredIssuers = map[v1.AssetID]map[v1.CandidateID]life.InstanceID{}
		}
		s.declaredIssuers[asset] = state.Issuers
	}
	for digest, retirement := range state.Retirements {
		if s.declaredReplays == nil {
			s.declaredReplays = map[v1.Digest]declaredRetirementReplay{}
		}
		s.declaredReplays[digest] = retirement.replay()
	}
	for _, scope := range state.Observed {
		if s.observedScopes == nil {
			s.observedScopes = map[observationScope]SessionSpec{}
		}
		observed := SessionSpec{Driver: scope.Driver, Instance: scope.Instance, Asset: scope.Asset, Source: scope.Source,
			Epoch: scope.Epoch, Generation: scope.Generation, Graph: scope.Graph, Validators: spec.Validators}
		if scoped != nil {
			observed = scoped(observed)
		}
		s.observedScopes[observationScopeOf(observed)] = observed
	}
	for _, session := range s.sessions {
		if session.spec.Asset == asset && s.epochStateLocked(asset, session.spec.Source, session.spec.Epoch) == v1.SourceRetired {
			session.ended = true
		}
	}
	return nil
}

// replica is a private runtime that holds the replayed state of one asset.
type replica struct {
	svc     *Service
	routeAt []uint64 // the commit position of each of svc.routes
	links   map[string]storedLink
	serials map[driver.NodeRef]storedSerial
	failed  map[life.InstanceID]bool
	applied map[v1.SourceID]uint64
}

type replicaKey struct {
	asset v1.AssetID
	// without names the lane, and is empty for the asset's own state.
	without string
}

// cachedReplica is a replica and the stored bytes it holds. Other stored bytes,
// after a write that did not take effect, are read again.
type cachedReplica struct {
	raw     []byte
	replica *replica
}

func (s *Service) newReplica() (*replica, error) {
	allocator, err := identity.NewAllocator(identity.NewMemoryStore(), s.catalog)
	if err != nil {
		return nil, err
	}
	ledger, err := identity.NewLedger(allocator)
	if err != nil {
		return nil, err
	}
	private := &Service{
		catalog: s.catalog, clock: s.clock, eval: s.eval, opened: s.opened, incarnation: s.incarnation, publication: s.publication,
		ledger: ledger, kernels: map[v1.AssetID]*v1.PublicationKernel{}, known: map[v1.AssetID]graph.NotIncludedReason{}, hidden: map[v1.AssetID]bool{},
		publicationOwnership: publicationOwnership{ownerOf: map[v1.AssetID]life.InstanceID{}},
		owners:               map[string]factOwner{}, basis: map[string]v1.Snapshot{}, stopped: map[string]bool{},
		assetOf: map[string]v1.AssetID{}, declared: map[string]driver.Source{}, failed: map[life.InstanceID]bool{},
		fencedGen: map[string]bool{}, historyBudget: maxReplayHistory, trimmedExpired: map[v1.AssetID]commitMark{},
	}
	private.receipt = &receiptClock{sample: private.receiptSample}
	if private.table, err = sources.NewTable(private.receipt.now); err != nil {
		return nil, err
	}
	return &replica{svc: private, links: map[string]storedLink{}, serials: map[driver.NodeRef]storedSerial{},
		failed: map[life.InstanceID]bool{}, applied: map[v1.SourceID]uint64{}}, nil
}

func (s *Service) readReplica(spec SessionSpec, raw []byte) (*replica, error) {
	p, err := s.newReplica()
	if err != nil || len(raw) == 0 {
		return p, err
	}
	var state replayedState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	if err := p.svc.loadState(spec, &state, nil); err != nil {
		return nil, err
	}
	for _, source := range state.Ledger {
		if err := p.svc.ledger.RecordSource(source); err != nil {
			return nil, err
		}
	}
	for _, route := range state.Routes {
		p.svc.routes = append(p.svc.routes, route.Route)
		p.routeAt = append(p.routeAt, route.Position)
	}
	for _, link := range state.Links {
		p.links[linkClaimKey(link)] = link
	}
	for _, serial := range state.Serials {
		p.serials[serial.Claim.Member] = serial
	}
	for _, owner := range state.Failed {
		p.failed[owner] = true
	}
	for source, position := range state.Applied {
		p.applied[source] = position
	}
	return p, nil
}

func linkClaimKey(link storedLink) string {
	raw, err := v1.CanonicalJSON(link.Claim.Key)
	if err != nil {
		raw, _ = json.Marshal(link.Claim.Key)
	}
	return string(raw) + "\x00" + string(link.Publisher.Driver) + "\x00" + string(link.Publisher.Instance)
}

// apply replays one entry. A refused entry fails its instance, whose later
// entries are left out, as in a replay. ignore is set for an observation on a
// lane: what it observed may have left with the instance.
func (p *replica) apply(ctx context.Context, spec SessionSpec, record journalRecord, gapped, ignore bool) {
	if p.failed[record.Instance] {
		return
	}
	before := p.svc.kernels[record.Batch.AssetID].CurrentID()
	// Claims go to the installation's identity ledger, which the replica has no
	// nodes of. They are kept beside it.
	unclaimed := record
	unclaimed.Serials, unclaimed.Links = nil, nil
	err := p.svc.replayRecord(ctx, spec, unclaimed, gapped)
	p.svc.history, p.svc.trimmed = nil, nil
	if err != nil {
		if !ignore {
			p.failed[record.Instance] = true
		}
		return
	}
	p.applied[record.Batch.SourceID] = max(p.applied[record.Batch.SourceID], record.Position)
	if p.svc.kernels[record.Batch.AssetID].CurrentID() == before {
		return
	}
	publisher := identity.Publisher{Driver: spec.Driver, Instance: spec.Instance}
	for _, claim := range record.Links {
		link := storedLink{Publisher: publisher, Claim: claim}
		p.links[linkClaimKey(link)] = link
	}
	for _, claim := range record.Serials {
		p.serials[claim.Member] = storedSerial{Publisher: publisher, Claim: claim}
	}
	for len(p.routeAt) < len(p.svc.routes) {
		p.routeAt = append(p.routeAt, record.Position)
	}
}

// prune drops what no later publication or read can reach: the records of
// generations and epochs that left the asset's snapshot.
func (p *replica) prune(current v1.Snapshot) {
	s := p.svc
	live := map[sourceEpoch]bool{}
	for _, source := range current.Sources {
		live[sourceEpoch{source.SourceID, source.SourceEpochID}] = source.State == v1.SourceCurrent
	}
	cursors, unfenced := map[string]bool{}, map[string]bool{}
	digests, publishers := map[v1.Digest]bool{}, map[v1.SourceID]bool{}
	for _, cursor := range current.Cursors {
		key := fenceKey(cursor.SourceID, cursor.SourceEpochID, cursor.DriverGeneration)
		cursors[key], unfenced[key] = true, !cursor.Fenced
		digests[cursor.LastBatchDigest], publishers[cursor.SourceID] = true, true
	}
	// Every start stops and retires the observation scopes it knows. One whose
	// epoch has ended is stopped here, as that start would, and forgotten.
	for scope := range s.observedScopes {
		if !live[sourceEpoch{scope.source, scope.epoch}] {
			s.stopGeneration(scope.source, scope.epoch, scope.generation)
			delete(s.observedScopes, scope)
		}
	}
	for key := range s.generationSources {
		if !cursors[key] {
			delete(s.generationSources, key)
		}
	}
	for key := range s.fencedGen {
		if !cursors[key] {
			delete(s.fencedGen, key)
		}
	}
	routes, at := s.routes[:0], p.routeAt[:0]
	for i, route := range s.routes {
		if unfenced[fenceKey(route.Source, route.Epoch, route.Generation)] && live[sourceEpoch{route.Source, route.Epoch}] {
			routes, at = append(routes, route), append(at, p.routeAt[i])
		}
	}
	s.routes, p.routeAt = routes, at
	for digest := range s.declaredReplays {
		if !digests[digest] {
			delete(s.declaredReplays, digest)
		}
	}
	for source := range p.applied {
		if !publishers[source] {
			delete(p.applied, source)
		}
	}
}

type sourceEpoch struct {
	source v1.SourceID
	epoch  v1.SourceEpochID
}

// write is the stored form of the replica.
func (p *replica) write(asset v1.AssetID) (json.RawMessage, error) {
	s := p.svc
	state := &replayedState{}
	packer := &snapshotPacker{state: state, records: map[string]int{}, ids: map[v1.SnapshotID]int{}}
	if kernel := s.kernels[asset]; kernel != nil {
		if accepted, ok := kernel.AcceptedState(); ok {
			p.prune(accepted.Current)
			at, err := packer.add(accepted.Current)
			if err != nil {
				return nil, err
			}
			state.Current = &at
			for _, result := range accepted.Results {
				at, err := packer.add(result.Snapshot)
				if err != nil {
					return nil, err
				}
				state.Results = append(state.Results, storedResult{Source: result.SourceID, Epoch: result.SourceEpochID, Generation: result.DriverGeneration, Snapshot: at})
			}
		}
	}
	state.Owner = s.ownerOf[asset]
	keys := map[string]bool{}
	for key := range s.declared {
		keys[key] = true
	}
	for key := range s.basis {
		keys[key] = true
	}
	for key := range s.assetOf {
		keys[key] = true
	}
	for key := range s.stopped {
		keys[key] = true
	}
	for key := range s.owners {
		keys[key] = true
	}
	for _, key := range sortedKeys(keys) {
		source := storedSource{Key: key, Asset: s.assetOf[key]}
		if declared, ok := s.declared[key]; ok {
			source.Declared = &declared
		}
		if basis, ok := s.basis[key]; ok {
			at, err := packer.add(basis)
			if err != nil {
				return nil, err
			}
			source.Basis = &at
		}
		if stopped, ok := s.stopped[key]; ok {
			source.Stopped = &stopped
		}
		if owner, ok := s.owners[key]; ok {
			source.Owner = &owner
		}
		state.Sources = append(state.Sources, source)
	}
	state.Table = s.table.Entries()
	for _, key := range sortedKeys(s.generationSources) {
		generation := storedGeneration{Key: key}
		for _, source := range sortedKeys(s.generationSources[key]) {
			generation.Sources = append(generation.Sources, s.generationSources[key][source])
		}
		state.Generations = append(state.Generations, generation)
	}
	state.Fenced = sortedKeys(s.fencedGen)
	for i, route := range s.routes {
		state.Routes = append(state.Routes, storedRoute{Route: route, Position: p.routeAt[i]})
	}
	state.Issuers = s.declaredIssuers[asset]
	for digest, replay := range s.declaredReplays {
		if state.Retirements == nil {
			state.Retirements = map[v1.Digest]*journalRetirement{}
		}
		state.Retirements[digest] = journalRetirementOf(replay)
	}
	for _, spec := range s.observedScopes {
		state.Observed = append(state.Observed, storedScope{Driver: spec.Driver, Instance: spec.Instance, Asset: spec.Asset, Source: spec.Source, Epoch: spec.Epoch, Generation: spec.Generation, Graph: spec.Graph})
	}
	sort.Slice(state.Observed, func(i, j int) bool {
		a, b := state.Observed[i], state.Observed[j]
		return fenceKey(a.Source, a.Epoch, a.Generation) < fenceKey(b.Source, b.Epoch, b.Generation)
	})
	for _, key := range sortedKeys(p.links) {
		state.Links = append(state.Links, p.links[key])
	}
	for _, serial := range p.serials {
		state.Serials = append(state.Serials, serial)
	}
	sort.Slice(state.Serials, func(i, j int) bool {
		a, b := state.Serials[i].Claim.Member, state.Serials[j].Claim.Member
		return a.Bridge < b.Bridge || a.Bridge == b.Bridge && a.ID < b.ID
	})
	state.Ledger = s.ledger.Sources()
	state.Applied = p.applied
	state.Failed = sortedKeys(p.failed)
	return json.Marshal(state)
}

func sortedKeys[K ~string, V any](values map[K]V) []K {
	keys := make([]K, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// validatorsOf are the pack validators of the first of the instances that a
// session or the plan names.
func (r *Recovery) validatorsOf(instances ...life.InstanceID) []v1.PackValidator {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range instances {
		if spec, ok := r.specs[id]; ok && spec.Validators != nil {
			return spec.Validators
		}
	}
	return nil
}

// foldValidators are those of the entry's instance. An accepted entry of an
// instance the plan no longer names is still folded, with the host's packs.
func (r *Recovery) foldValidators(id life.InstanceID) []v1.PackValidator {
	if validators := r.validatorsOf(id); validators != nil {
		return validators
	}
	r.mu.Lock()
	ids := sortedKeys(r.specs)
	r.mu.Unlock()
	return r.validatorsOf(ids...)
}

// fold applies one accepted entry that leaves the tail to the stored state. The
// caller holds seqMu.
func (r *Recovery) fold(ctx context.Context, state *recoveryState, record journalRecord) error {
	state.Position = max(state.Position, record.Position)
	asset := state.asset(record)
	if record.Delegated {
		if !slices.Contains(asset.Observers, record.Instance) {
			asset.Observers = append(asset.Observers, record.Instance)
		}
	} else if !slices.Contains(asset.Publishers, record.Instance) {
		asset.join(record.Instance)
	}
	spec := SessionSpec{
		Driver: record.Driver, Instance: record.Owner, Asset: record.Asset, Source: record.Source,
		Epoch: record.Epoch, Generation: record.Generation, Graph: record.Graph,
		Validators: r.foldValidators(record.Instance),
	}
	// More than one publisher moves the revision a batch was stamped against,
	// as in a replay of such an asset.
	var err error
	if asset.State, err = r.foldInto(ctx, replicaKey{asset: asset.Asset}, asset.State, spec, record, len(asset.Publishers) > 1, false); err != nil {
		return err
	}
	for i := range asset.Lanes {
		lane := &asset.Lanes[i]
		if !record.Delegated && slices.Contains(lane.Without, record.Instance) {
			continue
		}
		key := replicaKey{asset: asset.Asset, without: fmt.Sprintf("%q", lane.Without)}
		if lane.State, err = r.foldInto(ctx, key, lane.State, spec, record, true, record.Delegated); err != nil {
			return err
		}
	}
	return nil
}

func (r *Recovery) foldInto(ctx context.Context, key replicaKey, raw json.RawMessage, spec SessionSpec, record journalRecord, gapped, ignore bool) (json.RawMessage, error) {
	cached, ok := r.replicas[key]
	delete(r.replicas, key)
	if !ok || !bytes.Equal(cached.raw, raw) {
		p, err := r.svc.readReplica(spec, raw)
		if err != nil {
			// A state that cannot be read restores nothing. It is kept as it
			// is, and the other assets go on.
			return raw, nil
		}
		cached = cachedReplica{replica: p}
	}
	cached.replica.apply(ctx, spec, record, gapped, ignore)
	next, err := cached.replica.write(key.asset)
	if err != nil {
		return nil, err
	}
	cached.raw = next
	if r.replicas == nil {
		r.replicas = map[replicaKey]cachedReplica{}
	}
	r.replicas[key] = cached
	return next, nil
}

// tailEntry is one entry of the envelope with its owner's position in it.
type tailEntry struct {
	owner  int
	raw    json.RawMessage
	record journalRecord
	gone   bool
}

// readTail decodes the entries of every owner that decodes. An owner that does
// not keeps its bytes.
func readTail(env diskEnv) (entries []*tailEntry, decoded []bool) {
	decoded = make([]bool, len(env.Owners))
	for i, owner := range env.Owners {
		var raws []json.RawMessage
		if json.Unmarshal(owner.Records, &raws) != nil {
			continue
		}
		part := make([]*tailEntry, 0, len(raws))
		for _, raw := range raws {
			entry := &tailEntry{owner: i, raw: raw}
			if json.Unmarshal(raw, &entry.record) != nil {
				break
			}
			part = append(part, entry)
		}
		if len(part) == len(raws) {
			decoded[i] = true
			entries = append(entries, part...)
		}
	}
	return entries, decoded
}

// writeTail puts the entries that are left back under their owners.
func writeTail(env *diskEnv, entries []*tailEntry, decoded []bool) error {
	left := make([][]json.RawMessage, len(env.Owners))
	for _, entry := range entries {
		if !entry.gone {
			left[entry.owner] = append(left[entry.owner], entry.raw)
		}
	}
	owners := make([]ownerBlob, 0, len(env.Owners))
	for i, owner := range env.Owners {
		if decoded[i] {
			if len(left[i]) == 0 {
				continue
			}
			raw, err := json.Marshal(left[i])
			if err != nil {
				return err
			}
			owner.Records = raw
		}
		owners = append(owners, owner)
	}
	env.Owners = owners
	return nil
}

// withoutUnaccepted drops the intents that no publication followed. Restore
// replays none of them.
func withoutUnaccepted(payload []byte) ([]byte, error) {
	env := decodeEnv(payload)
	entries, decoded := readTail(env)
	dropped := false
	for _, entry := range entries {
		if entry.record.Outcome != "accepted" || !entry.record.Applied {
			entry.gone, dropped = true, true
		}
	}
	if !dropped {
		return payload, nil
	}
	if err := writeTail(&env, entries, decoded); err != nil {
		return nil, err
	}
	return json.Marshal(env)
}

// shorten folds the oldest entries, in the order a restore replays them, until
// the tail is left. The caller holds seqMu.
func (r *Recovery) shorten(ctx context.Context, payload []byte) ([]byte, error) {
	env := decodeEnv(payload)
	entries, decoded := readTail(env)
	if len(entries) <= recoveryTail {
		return payload, nil
	}
	ordered := slices.Clone(entries)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].record.Position != ordered[j].record.Position {
			return ordered[i].record.Position < ordered[j].record.Position
		}
		return ordered[i].record.Seq < ordered[j].record.Seq
	})
	if env.State == nil {
		env.State = &recoveryState{}
	}
	// The publication was accepted; a caller that gives up does not change what
	// its entries build.
	ctx = context.WithoutCancel(ctx)
	for _, entry := range ordered[:len(ordered)-recoveryTail] {
		if err := r.fold(ctx, env.State, entry.record); err != nil {
			return nil, err
		}
		entry.gone = true
	}
	if err := writeTail(&env, entries, decoded); err != nil {
		return nil, err
	}
	return json.Marshal(env)
}

// scopeSpec is specFor for a stored observation scope.
func (r *Recovery) scopeSpec(scope SessionSpec) SessionSpec {
	spec := r.specFor(journalRecord{
		Instance: life.Ref{Driver: scope.Driver, Instance: scope.Instance}.ID(), Driver: scope.Driver, Owner: scope.Instance,
		Asset: scope.Asset, Source: scope.Source, Epoch: scope.Epoch, Generation: scope.Generation, Graph: scope.Graph,
	})
	if spec.Validators == nil {
		spec.Validators = scope.Validators
	}
	return spec
}

// forget drops the kept state and the entries of assets no lane holds the state
// of. The instances that stayed publish such an asset anew, and what they publish
// does not follow on what was kept.
func forget(payload []byte, assets map[v1.AssetID]bool) ([]byte, error) {
	if len(assets) == 0 {
		return payload, nil
	}
	env := decodeEnv(payload)
	entries, decoded := readTail(env)
	for _, entry := range entries {
		entry.gone = assets[entry.record.Asset]
	}
	if err := writeTail(&env, entries, decoded); err != nil {
		return nil, err
	}
	if env.State != nil {
		env.State.Assets = slices.DeleteFunc(env.State.Assets, func(asset *assetRecovery) bool { return assets[asset.Asset] })
	}
	return json.Marshal(env)
}

// restoreState loads the state of every asset the plan still publishes on. An
// asset whose state cannot be restored fails its publishers; another asset
// still restores. left names the assets whose entries are not to be replayed:
// those that failed and unheld, those no lane holds the state of.
func (r *Recovery) restoreState(state *recoveryState, superseded map[v1.AssetID]bool, corrupt map[life.InstanceID]bool, fail func(life.InstanceID, error)) (left, unheld map[v1.AssetID]bool) {
	left, unheld = map[v1.AssetID]bool{}, map[v1.AssetID]bool{}
	if state == nil {
		return left, unheld
	}
	var routes []storedRoute
	for _, asset := range state.Assets {
		if superseded[asset.Asset] {
			continue
		}
		var moved, held []life.InstanceID
		for _, owner := range asset.Publishers {
			if current, planned := r.assets[owner]; planned && current != asset.Asset || corrupt[owner] {
				moved = append(moved, owner)
			} else {
				held = append(held, owner)
			}
		}
		raw := asset.State
		if len(moved) > 0 {
			slices.Sort(moved)
			at := slices.IndexFunc(asset.Lanes, func(lane recoveryLane) bool { return slices.Equal(lane.Without, moved) })
			if at < 0 {
				// The instances that stayed publish the asset again.
				left[asset.Asset], unheld[asset.Asset] = true, true
				continue
			}
			raw = asset.Lanes[at].State
		}
		if len(raw) == 0 || r.svc.restored(asset.Asset) {
			continue
		}
		spec := SessionSpec{Asset: asset.Asset, Graph: asset.Graph, Validators: r.validatorsOf(append(slices.Clone(held), asset.Observers...)...)}
		var stored replayedState
		err := json.Unmarshal(raw, &stored)
		if err == nil {
			err = r.svc.loadState(spec, &stored, r.scopeSpec)
		}
		if err != nil {
			left[asset.Asset] = true
			r.svc.hide(asset.Asset)
			for _, owner := range held {
				fail(owner, err)
			}
			continue
		}
		refused := func(publisher identity.Publisher, err error) {
			fail(life.Ref{Driver: publisher.Driver, Instance: publisher.Instance}.ID(), err)
		}
		for _, source := range stored.Ledger {
			if err := r.svc.ledger.RecordSource(source); err != nil {
				for _, owner := range held {
					fail(owner, err)
				}
			}
		}
		for _, link := range stored.Links {
			if err := r.svc.ledger.ClaimLink(link.Publisher, link.Claim); err != nil {
				refused(link.Publisher, err)
			}
		}
		for _, serial := range stored.Serials {
			if err := r.svc.ledger.AdmitManufacturerSerial(serial.Publisher, serial.Claim); err != nil {
				refused(serial.Publisher, err)
			}
		}
		for _, owner := range stored.Failed {
			fail(owner, fmt.Errorf("runtime: a stored entry of %s was refused", owner))
		}
		routes = append(routes, stored.Routes...)
		r.mu.Lock()
		for source, position := range stored.Applied {
			r.noteApplied(journalRecord{Position: position, Batch: v1.PublicationBatch{AssetID: asset.Asset, SourceID: source}})
		}
		r.mu.Unlock()
	}
	sort.SliceStable(routes, func(i, j int) bool { return routes[i].Position < routes[j].Position })
	r.svc.mu.Lock()
	for _, route := range routes {
		r.svc.routes = append(r.svc.routes, route.Route)
	}
	r.svc.mu.Unlock()
	return left, unheld
}

// restored reports that the asset already holds a publication.
func (s *Service) restored(asset v1.AssetID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kernel := s.kernels[asset]; kernel != nil {
		_, _, ok := kernel.Current()
		return ok
	}
	return false
}

func (s *Service) hide(asset v1.AssetID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hidden[asset] = true
}
