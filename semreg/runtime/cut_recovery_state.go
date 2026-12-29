package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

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
	// Homes outlives the assets: a publisher that left one still had the
	// resource there last. It includes the entries of the tail, so that it
	// names their publisher when they cannot be read.
	Homes resourceHomes `json:"homes,omitempty"`
	// Waiting names the publishers that were unavailable while the
	// host stored later entries of others.
	Waiting []life.InstanceID `json:"waiting,omitempty"`
}

// assetRecovery is the state of one asset, kept once however many instances
// publish on it. Publishers are those instances, in the order they first did,
// and Observers those that observed it. Published names what each publisher
// brought, which leaves with it when the configuration moves it to another
// asset, and Observed the publisher each observation source observed.
type assetRecovery struct {
	Asset      v1.AssetID                          `json:"asset"`
	Graph      bool                                `json:"graph,omitempty"`
	Publishers []life.InstanceID                   `json:"publishers,omitempty"`
	Observers  []life.InstanceID                   `json:"observers,omitempty"`
	State      json.RawMessage                     `json:"state,omitempty"`
	Published  map[life.InstanceID]*publishedState `json:"published,omitempty"`
	Observed   map[v1.SourceID]life.InstanceID     `json:"observed,omitempty"`
	// Withdrawn is set once a publisher has left the asset. The entries kept
	// after it were stamped against revisions a replay does not reach again.
	Withdrawn bool `json:"withdrawn,omitempty"`
	// LeftOut has the entries of host-owned publishers that were not replayed,
	// and Kept the asset as it was with those whose entries cannot be read.
	LeftOut []journalRecord   `json:"left_out,omitempty"`
	Kept    []*keptCheckpoint `json:"kept,omitempty"`
}

// publishedState is what one publisher's accepted entries brought to an asset.
type publishedState struct {
	Driver    driver.DriverKind       `json:"driver"`
	Instance  driver.InstanceKey      `json:"instance"`
	Sources   []v1.SourceID           `json:"sources,omitempty"`
	Producers []driver.NodeRef        `json:"producers,omitempty"`
	Resources []v1.ResourceID         `json:"resources,omitempty"`
	Relations []v1.RelationKey        `json:"relations,omitempty"`
	Absences  []v1.RelationAbsenceKey `json:"absences,omitempty"`
	// Position is that of the publisher's latest entry.
	Position uint64 `json:"position"`
}

func addOnce[T comparable](list []T, value T) []T {
	if slices.Contains(list, value) {
		return list
	}
	return append(list, value)
}

// add keeps what one folded entry of its publisher brought.
func (a *assetRecovery) add(record journalRecord) {
	if a.Published == nil {
		a.Published = map[life.InstanceID]*publishedState{}
	}
	p := a.Published[record.Instance]
	if p == nil {
		p = &publishedState{}
		a.Published[record.Instance] = p
	}
	p.Driver, p.Instance, p.Position = record.Driver, record.Owner, max(p.Position, record.Position)
	p.Sources = addOnce(p.Sources, record.Batch.SourceID)
	for _, source := range record.Sources {
		p.Producers = addOnce(p.Producers, source.Producer)
	}
	for _, resource := range record.Batch.ResourceUpserts {
		p.Resources = addOnce(p.Resources, resource.ResourceID)
	}
	for _, relation := range record.Batch.RelationUpserts {
		p.Relations = addOnce(p.Relations, v1.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To})
	}
	for _, absence := range record.Batch.AbsenceUpserts {
		p.Absences = addOnce(p.Absences, v1.RelationAbsenceKey{Definition: absence.Definition, Resource: absence.Resource, Side: absence.Side})
	}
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
		for _, record := range asset.LeftOut {
			add(record.Instance, asset.Asset, false)
		}
		for _, kept := range asset.Kept {
			for _, owner := range kept.Owners {
				add(owner, asset.Asset, false)
			}
		}
	}
	return items
}

// replayedState is what replay has built for one asset. Records and Snapshots
// hold each snapshot record once, however many snapshots carry it.
type replayedState struct {
	Records      []json.RawMessage                  `json:"records,omitempty"`
	Snapshots    []packedSnapshot                   `json:"snapshots,omitempty"`
	Current      *int                               `json:"current,omitempty"`
	Results      []storedResult                     `json:"results,omitempty"`
	Owner        life.InstanceID                    `json:"owner,omitempty"`
	Sources      []storedSource                     `json:"sources,omitempty"`
	Table        []sources.Entry                    `json:"table,omitempty"`
	Generations  []storedGeneration                 `json:"generations,omitempty"`
	Fenced       []string                           `json:"fenced,omitempty"`
	Routes       []storedRoute                      `json:"routes,omitempty"`
	Issuers      map[v1.CandidateID]life.InstanceID `json:"issuers,omitempty"`
	OwnedRecords map[string]v1.SourceID             `json:"owned_records,omitempty"`
	Retirements  map[v1.Digest]*journalRetirement   `json:"retirements,omitempty"`
	Observed     []storedScope                      `json:"observed,omitempty"`
	Links        []storedLink                       `json:"links,omitempty"`
	Serials      []storedSerial                     `json:"serials,omitempty"`
	Ledger       []driver.Source                    `json:"ledger,omitempty"`
	Applied      map[v1.SourceID]uint64             `json:"applied,omitempty"`
	Failed       []life.InstanceID                  `json:"failed,omitempty"`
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
	facts   map[*heldFact]int
}

func (p *snapshotPacker) record(raw json.RawMessage) int {
	at, ok := p.records[string(raw)]
	if !ok {
		at = len(p.state.Records)
		p.records[string(raw)] = at
		p.state.Records = append(p.state.Records, raw)
	}
	return at
}

func (p *snapshotPacker) add(snapshot v1.Snapshot) (int, error) {
	return p.pack(snapshot, nil)
}

// addHeld is add for a snapshot the host holds. A fact that several of them
// share is encoded once.
func (p *snapshotPacker) addHeld(held *heldSnapshot) (int, error) {
	snapshot := held.rest
	snapshot.Facts = []v1.FactEnvelope{}
	return p.pack(snapshot, held.facts)
}

// pack stores a snapshot whose facts are those it has or, for a held one, facts.
func (p *snapshotPacker) pack(snapshot v1.Snapshot, facts []*heldFact) (int, error) {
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
			list[i] = p.record(member)
		}
		if name == "facts" {
			for _, fact := range facts {
				at, ok := p.facts[fact]
				if !ok {
					raw, err := json.Marshal(fact.envelope)
					if err != nil {
						return 0, err
					}
					at = p.record(raw)
					p.facts[fact] = at
				}
				list = append(list, at)
			}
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

// heldInOrder is the member snapshot of each stored source, by the key of the
// source, and the newest of them. Each is held after the one of the revision
// before it, so they share what the publications left as it was.
func heldInOrder(state *replayedState, snapshots []v1.Snapshot) (map[string]*heldSnapshot, *heldSnapshot, error) {
	used := map[int]*heldSnapshot{}
	for _, source := range state.Sources {
		if source.Basis != nil {
			if *source.Basis < 0 || *source.Basis >= len(snapshots) {
				return nil, nil, fmt.Errorf("runtime: the stored state has no snapshot %d", *source.Basis)
			}
			used[*source.Basis] = nil
		}
	}
	order := make([]int, 0, len(used))
	for at := range used {
		order = append(order, at)
	}
	sort.Slice(order, func(i, j int) bool {
		a, b := string(snapshots[order[i]].Revisions.Semantic), string(snapshots[order[j]].Revisions.Semantic)
		return len(a) < len(b) || len(a) == len(b) && a < b
	})
	var newest *heldSnapshot
	for _, at := range order {
		newest = holdSnapshot(snapshots[at], newest)
		used[at] = newest
	}
	basis := map[string]*heldSnapshot{}
	for _, source := range state.Sources {
		if source.Basis != nil {
			basis[source.Key] = used[*source.Basis]
		}
	}
	return basis, newest, nil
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
	basis, newest, err := heldInOrder(state, snapshots)
	if err != nil {
		return err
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
		if newest != nil {
			s.held[asset] = newest
		}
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
	if len(state.OwnedRecords) != 0 {
		if s.ownedRecords == nil {
			s.ownedRecords = make(map[v1.AssetID]map[string]v1.SourceID)
		}
		s.ownedRecords[asset] = state.OwnedRecords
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
		owners:               map[string]factOwner{}, basis: map[string]*heldSnapshot{}, held: map[v1.AssetID]*heldSnapshot{}, stopped: map[string]bool{},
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
// entries are left out, as in a replay. ignore is set for an observation on an
// asset a publisher has left: what it observed may have left with it.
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
	packer := &snapshotPacker{state: state, records: map[string]int{}, ids: map[v1.SnapshotID]int{}, facts: map[*heldFact]int{}}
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
			at, err := packer.addHeld(basis)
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
	state.OwnedRecords = s.ownedRecords[asset]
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
		if ownedPublisher(id) {
			return hostValidators()
		}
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
// caller holds seqMu. On an error nothing of the entry is in the state.
func (r *Recovery) fold(ctx context.Context, state *recoveryState, record journalRecord) error {
	asset := state.asset(record)
	refused, err := r.foldAsset(ctx, asset, record)
	if err != nil {
		return err
	}
	state.Position = max(state.Position, record.Position)
	if kept, next := r.followKept(asset, func(checkpoint *assetRecovery) *assetRecovery {
		return r.followed(ctx, checkpoint, record, refused)
	}); kept != nil {
		kept.Asset = next
	}
	return nil
}

// errRefused reports that the stored state does not take an accepted entry of a
// host-owned publisher.
var errRefused = errors.New("runtime: host-owned publication could not be folded")

// foldAsset is fold for the entry's asset alone. It reports whether the entry
// was refused there.
func (r *Recovery) foldAsset(ctx context.Context, asset *assetRecovery, record journalRecord) (bool, error) {
	spec := SessionSpec{
		Driver: record.Driver, Instance: record.Owner, Asset: record.Asset, Source: record.Source,
		Epoch: record.Epoch, Generation: record.Generation, Graph: record.Graph,
		Validators: r.foldValidators(record.Instance),
	}
	publishers := asset.Publishers
	if !record.Delegated {
		publishers = addOnce(publishers, record.Instance)
	}
	// More than one publisher, now or before, moves the revision a batch was
	// stamped against, as in a replay of such an asset.
	next, p, err := r.foldInto(ctx, asset.Asset, asset.State, spec, record,
		asset.Withdrawn || len(publishers) > 1, record.Delegated && asset.Withdrawn)
	if err != nil {
		return false, err
	}
	refused := p.failed[record.Instance]
	asset.State, asset.Publishers = next, publishers
	if !record.Delegated {
		// A refused entry brought nothing.
		if !refused {
			asset.add(record)
		}
		return refused, nil
	}
	asset.Observers = addOnce(asset.Observers, record.Instance)
	if owner := p.svc.ownerOf[asset.Asset]; owner != "" {
		if asset.Observed == nil {
			asset.Observed = map[v1.SourceID]life.InstanceID{}
		}
		asset.Observed[record.Batch.SourceID] = owner
	}
	return refused, nil
}

func (r *Recovery) foldInto(ctx context.Context, asset v1.AssetID, raw json.RawMessage, spec SessionSpec, record journalRecord, gapped, ignore bool) (json.RawMessage, *replica, error) {
	cached, ok := r.replicas[asset]
	delete(r.replicas, asset)
	if !ok || !bytes.Equal(cached.raw, raw) {
		p, err := r.svc.readReplica(spec, raw)
		if err != nil {
			return nil, nil, err
		}
		cached = cachedReplica{replica: p}
	}
	cached.replica.apply(ctx, spec, record, gapped, ignore)
	if ownedPublisher(record.Instance) && cached.replica.failed[record.Instance] {
		return nil, nil, errRefused
	}
	next, err := cached.replica.write(asset)
	if err != nil {
		return nil, nil, err
	}
	cached.raw = next
	if r.replicas == nil {
		r.replicas = map[v1.AssetID]cachedReplica{}
	}
	r.replicas[asset] = cached
	return next, cached.replica, nil
}

// withdraw takes publishers that have left the asset out of its stored state:
// each is withdrawn there as a stop withdraws an instance from a shared asset,
// and nothing of it stays. What the other publishers published stays. On an
// error the state is unchanged.
func (r *Recovery) withdraw(asset *assetRecovery, leaving []life.InstanceID) error {
	var stayed []life.InstanceID
	left := map[life.InstanceID]bool{}
	for _, owner := range asset.Publishers {
		if slices.Contains(leaving, owner) {
			left[owner] = true
		} else {
			stayed = append(stayed, owner)
		}
	}
	if len(left) == 0 {
		return nil
	}
	// A checkpoint can lack what a host-owned publisher brought. Its ID still
	// names its source, and the state the records of that source.
	for owner := range left {
		if source, owned := strings.CutPrefix(string(owner), ownedPublisherPrefix); owned && asset.Published[owner] == nil {
			if asset.Published == nil {
				asset.Published = map[life.InstanceID]*publishedState{}
			}
			asset.Published[owner] = &publishedState{Sources: []v1.SourceID{v1.SourceID(source)}}
		}
	}
	var next json.RawMessage
	observed := maps.Clone(asset.Observed)
	for source, owner := range observed {
		if left[owner] {
			delete(observed, source)
		}
	}
	if len(stayed) > 0 && len(asset.State) > 0 {
		spec := SessionSpec{Asset: asset.Asset, Graph: asset.Graph,
			Validators: r.validatorsOf(slices.Concat(stayed, asset.Observers, leaving)...)}
		p, err := r.svc.readReplica(spec, asset.State)
		if err != nil {
			return err
		}
		gone, err := p.withdraw(asset, left, stayed)
		if err != nil {
			return err
		}
		if next, err = p.write(asset.Asset); err != nil {
			return err
		}
		// Identity has no removal of a declaration, so the written form loses
		// those that left.
		var stored replayedState
		if err := json.Unmarshal(next, &stored); err != nil {
			return err
		}
		stored.Ledger = slices.DeleteFunc(stored.Ledger, func(source driver.Source) bool { return gone[sourceKeyOf(source)] })
		if next, err = json.Marshal(stored); err != nil {
			return err
		}
	}
	asset.State, asset.Publishers, asset.Observed, asset.Withdrawn = next, stayed, observed, true
	for owner := range left {
		delete(asset.Published, owner)
	}
	return nil
}

// without are the values of the leaving publishers that no publisher that stays
// holds too.
func without[T comparable](asset *assetRecovery, left map[life.InstanceID]bool, values func(*publishedState) []T) []T {
	kept := map[T]bool{}
	for owner, published := range asset.Published {
		if !left[owner] && published != nil {
			for _, value := range values(published) {
				kept[value] = true
			}
		}
	}
	var out []T
	for _, owner := range asset.Publishers {
		if published := asset.Published[owner]; left[owner] && published != nil {
			for _, value := range values(published) {
				if !kept[value] {
					out = addOnce(out, value)
				}
			}
		}
	}
	return out
}

// withdraw takes the publishers that left out of the replica and returns the
// keys of the source declarations that went with them.
func (p *replica) withdraw(asset *assetRecovery, left map[life.InstanceID]bool, stayed []life.InstanceID) (map[string]bool, error) {
	s := p.svc
	sourcesOf := func(published *publishedState) []v1.SourceID { return published.Sources }
	resources := without(asset, left, func(published *publishedState) []v1.ResourceID { return published.Resources })
	relations := without(asset, left, func(published *publishedState) []v1.RelationKey { return published.Relations })
	absences := without(asset, left, func(published *publishedState) []v1.RelationAbsenceKey { return published.Absences })
	producers := map[driver.NodeRef]bool{}
	for _, producer := range without(asset, left, func(published *publishedState) []driver.NodeRef { return published.Producers }) {
		producers[producer] = true
	}

	// Each leaving source with the candidates it takes by name. An observation
	// of a leaving publisher goes too.
	named := map[v1.SourceID]func(v1.Snapshot) []v1.CandidateID{}
	for _, source := range without(asset, left, sourcesOf) {
		var publisher life.InstanceID
		for owner := range left {
			if published := asset.Published[owner]; published != nil && slices.Contains(published.Sources, source) {
				publisher = owner
			}
		}
		foreign := s.foreignCandidate(asset.Asset, source, publisher)
		named[source] = func(snapshot v1.Snapshot) []v1.CandidateID { return withdrawnFacts(snapshot, source, foreign) }
	}
	for source, owner := range asset.Observed {
		if left[owner] {
			named[source] = func(v1.Snapshot) []v1.CandidateID { return nil }
		}
	}

	gone := map[string]bool{}
	kernel := s.kernels[asset.Asset]
	var prior v1.Snapshot
	if kernel != nil {
		prior, _, _ = kernel.Current()
	}
	for _, source := range sortedKeys(named) {
		withdrawal := func(snapshot v1.Snapshot) v1.SourceWithdrawal {
			return v1.SourceWithdrawal{Source: source, Facts: named[source](snapshot), Resources: resources, Relations: relations, Absences: absences}
		}
		for generation, declared := range s.generationSources {
			if strings.HasPrefix(generation, string(source)+"\x00") {
				for key := range declared {
					gone[key] = true
				}
				delete(s.generationSources, generation)
			}
		}
		delete(p.applied, source)
		if kernel == nil {
			continue
		}
		if err := kernel.WithdrawSource(withdrawal); err != nil {
			return nil, err
		}
		// The member snapshot a sample was taken from holds the source too.
		next := map[*heldSnapshot]*heldSnapshot{}
		for key, basis := range s.basis {
			if next[basis] == nil {
				snapshot := basis.snapshot()
				left, err := kernel.SnapshotWithout(snapshot, withdrawal(snapshot))
				if err != nil {
					return nil, err
				}
				next[basis] = holdSnapshot(left, basis)
			}
			s.basis[key] = next[basis]
		}
	}

	if kernel != nil {
		// The relations and absence statements of every source that left end
		// first, because they keep the resources they name.
		for _, steps := range []func(v1.PublicationBatch) []v1.PublicationBatch{leftRelations, leftResources} {
			for _, owner := range sortedKeys(left) {
				if ownedPublisher(owner) {
					source := v1.SourceID(strings.TrimPrefix(string(owner), ownedPublisherPrefix))
					if err := withdrawLeftRecords(kernel, source, prior, s.ownedRecords[asset.Asset], steps); err != nil {
						return nil, err
					}
				}
			}
		}
	}

	for _, entry := range s.table.Entries() {
		if producers[entry.Source.Producer] {
			gone[sourceKeyOf(entry.Source)] = true
		}
	}
	for _, declared := range s.generationSources {
		for key := range declared {
			delete(gone, key)
		}
	}
	for _, entry := range s.table.Entries() {
		if key := sourceKeyOf(entry.Source); gone[key] {
			s.table.Withdraw(driver.SourceRef{For: entry.Source.For, Producer: entry.Source.Producer, PathKey: entry.Source.PathKey})
		}
	}
	for key := range gone {
		delete(s.declared, key)
		delete(s.basis, key)
		delete(s.owners, key)
		delete(s.assetOf, key)
		delete(s.stopped, key)
	}
	// A declaration that stays can have held a value that left.
	if kernel != nil {
		current, _, _ := kernel.Current()
		s.rememberOwnedPublication(v1.PublicationBatch{AssetID: asset.Asset}, current, false)
		for key, owner := range s.owners {
			if candidateGone(prior, current, owner.ID, owner.Revision) {
				s.table.WithdrawFact(owner.Ref, owner.Asset, owner.ID, owner.Revision, sources.ExplicitWithdrawal)
				delete(s.basis, key)
				delete(s.owners, key)
			}
		}
	}

	if left[s.ownerOf[asset.Asset]] {
		delete(s.ownerOf, asset.Asset)
		var latest uint64
		for _, owner := range stayed {
			if published := asset.Published[owner]; published != nil && !ownedPublisher(owner) && published.Position >= latest {
				latest, s.ownerOf[asset.Asset] = published.Position, owner
			}
		}
	}
	maps.DeleteFunc(s.declaredIssuers[asset.Asset], func(_ v1.CandidateID, issuer life.InstanceID) bool { return left[issuer] })
	maps.DeleteFunc(s.declaredReplays, func(_ v1.Digest, replay declaredRetirementReplay) bool { return left[replay.owner] })
	maps.DeleteFunc(s.observedScopes, func(scope observationScope, _ SessionSpec) bool { return named[scope.source] != nil })
	publishers := map[identity.Publisher]bool{}
	for owner := range left {
		delete(p.failed, owner)
		if published := asset.Published[owner]; published != nil {
			publishers[identity.Publisher{Driver: published.Driver, Instance: published.Instance}] = true
		}
	}
	maps.DeleteFunc(p.links, func(_ string, link storedLink) bool { return publishers[link.Publisher] })
	maps.DeleteFunc(p.serials, func(_ driver.NodeRef, serial storedSerial) bool { return publishers[serial.Publisher] })
	return gone, nil
}

// leftRelations takes the relations and absence statements out of a withdrawal.
func leftRelations(withdrawal v1.PublicationBatch) []v1.PublicationBatch {
	if len(withdrawal.RelationWithdrawals)+len(withdrawal.AbsenceWithdrawals) == 0 {
		return nil
	}
	return []v1.PublicationBatch{{RelationWithdrawals: withdrawal.RelationWithdrawals, AbsenceWithdrawals: withdrawal.AbsenceWithdrawals}}
}

// leftResources takes the resources out of a withdrawal, each on its own.
func leftResources(withdrawal v1.PublicationBatch) []v1.PublicationBatch {
	var steps []v1.PublicationBatch
	for _, resource := range withdrawal.ResourceUpserts {
		steps = append(steps, v1.PublicationBatch{ResourceUpserts: []v1.Resource{resource}})
	}
	return steps
}

// withdrawLeftRecords ends the records in steps that stayed current after their
// recorded host-owned source left the kernel. An earlier publisher of the
// record, or a record that is no longer current, still names it, and neither of
// them publishes it. The source's own withdrawal is made under an epoch that
// leaves with it. A resource that a current record of another source names stays
// as it is, as in a live withdrawal.
func withdrawLeftRecords(kernel *v1.PublicationKernel, source v1.SourceID, prior v1.Snapshot, records map[string]v1.SourceID, steps func(v1.PublicationBatch) []v1.PublicationBatch) error {
	at := slices.IndexFunc(prior.Sources, func(d v1.SourceDescriptor) bool { return d.SourceID == source })
	if at < 0 {
		return nil
	}
	current, _, _ := kernel.Current()
	spec := SessionSpec{Asset: current.AssetID, Source: source, Epoch: "epoch:left", Generation: "1"}
	descriptor := prior.Sources[at]
	descriptor.SourceEpochID, descriptor.State, descriptor.Revision = spec.Epoch, v1.SourceCurrent, "1"
	withdrawn := false
	for _, step := range steps(ownedWithdrawal(current, spec, records)) {
		sequence := cursorSequence(current, spec) + 1
		batch := blankBatch(spec, sequence, current.Revisions.Semantic, current.EvaluatedAt)
		// A source ID can have the full length of an identifier.
		batch.BatchID = v1.BatchID(fmt.Sprintf("batch:%s:%s:%d", spec.Epoch, instanceDigest(life.InstanceID(source)), sequence))
		if sequence == 1 {
			batch.SourceUpserts = []v1.SourceDescriptor{descriptor}
		}
		batch.RelationWithdrawals, batch.AbsenceWithdrawals = step.RelationWithdrawals, step.AbsenceWithdrawals
		batch.ResourceUpserts = step.ResourceUpserts
		var err error
		if batch.BatchDigest, err = batch.ComputedDigest(); err != nil {
			return err
		}
		next, _, err := kernel.ReplayAccepted(v1.AcceptedPublication{Batch: batch, PublicationMonotonic: current.EvaluateMonotonic})
		if len(step.ResourceUpserts) != 0 && v1.ErrorIdentifier(err) == v1.DanglingReference {
			continue
		}
		if err != nil {
			return err
		}
		current, withdrawn = next, true
	}
	if !withdrawn {
		return nil
	}
	return kernel.WithdrawSource(func(v1.Snapshot) v1.SourceWithdrawal { return v1.SourceWithdrawal{Source: source} })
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
		raws, err := journalEntries(owner.Records)
		if err != nil {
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

// movedOff reports that the plan has the publisher on another asset, while the
// asset it published on is still one of the plan. An asset every planned
// publisher has left is superseded: it is not restored and its state is left as
// it is.
func (r *Recovery) movedOff(owner life.InstanceID, asset v1.AssetID, hosted map[v1.AssetID]bool) bool {
	current, planned := r.assets[owner]
	if !planned || current == asset {
		return false
	}
	if hosted[asset] {
		return true
	}
	for _, used := range r.assets {
		if used == asset {
			return true
		}
	}
	return false
}

// shorten withdraws the publishers that have moved from the stored state of the
// assets they left, and those that are unavailable, as a restore does. The host
// accepted the later entries on a state without them. What the restore left out
// of a host-owned publisher stays beside the state. It then folds the
// oldest entries, in the order a restore replays them, until the tail is left. An
// entry that cannot be folded stays, with the later ones of its asset. The caller
// holds seqMu.
func (r *Recovery) shorten(ctx context.Context, payload []byte) ([]byte, error) {
	env := decodeEnv(payload)
	r.mu.Lock()
	unavailable, leftOut, replayOrder := maps.Clone(r.unavailable), r.leftOut, r.replayOrder
	r.mu.Unlock()
	if unavailable == nil {
		unavailable = map[life.InstanceID]bool{}
	}
	_, decoded := readTail(env)
	for i, owner := range env.Owners {
		if !decoded[i] {
			unavailable[owner.Instance] = true
		}
	}
	// The restore has these in the host again.
	changed := r.returnKept(env.State, unavailable)
	returned, err := env.returnLeftOut(func(record journalRecord) bool {
		return unavailable[record.Instance] || leftOut[entryOf(record)]
	})
	if err != nil {
		return nil, err
	}
	changed = changed || returned
	entries, decoded := readTail(env)
	stuck := map[v1.AssetID]bool{}
	hosted := map[v1.AssetID]bool{}
	if env.State != nil {
		for _, asset := range env.State.Assets {
			hosted[asset.Asset] = slices.ContainsFunc(asset.Publishers, ownedPublisher) ||
				slices.ContainsFunc(asset.LeftOut, func(record journalRecord) bool { return ownedPublisher(record.Instance) }) ||
				slices.ContainsFunc(asset.Kept, func(kept *keptCheckpoint) bool { return slices.ContainsFunc(kept.Owners, ownedPublisher) })
		}
	}
	for _, entry := range entries {
		if entry.record.Applied && entry.record.Outcome == "accepted" && ownedPublisher(entry.record.Instance) {
			hosted[entry.record.Asset] = true
		}
	}
	if env.State != nil {
		for _, asset := range env.State.Assets {
			changed = asset.dropMoved(func(owner life.InstanceID) bool {
				return !unavailable[owner] && r.movedOff(owner, asset.Asset, hosted)
			}) || changed
			var moved, lost []life.InstanceID
			for _, owner := range asset.Publishers {
				if unavailable[owner] {
					lost = append(lost, owner)
				} else if r.movedOff(owner, asset.Asset, hosted) {
					moved = append(moved, owner)
				}
			}
			if len(moved)+len(lost) == 0 {
				continue
			}
			if err := r.takeOut(asset, moved, lost); err != nil {
				stuck[asset.Asset] = true
				continue
			}
			changed = true
		}
	}
	var live []*tailEntry
	for _, entry := range entries {
		record := entry.record
		if unavailable[env.Owners[entry.owner].Instance] {
			continue
		}
		if leftOut[entryOf(record)] {
			if env.State == nil {
				env.State = &recoveryState{}
			}
			env.State.asset(record).holdBack(record)
			entry.gone, changed = true, true
			continue
		}
		if record.Delegated || stuck[record.Asset] || !r.movedOff(env.Owners[entry.owner].Instance, record.Asset, hosted) {
			if order := replayOrder[entryOf(record)]; order != 0 && order != record.ReplayOrder {
				entry.record.ReplayOrder = order
				entry.raw, err = json.Marshal(entry.record)
				if err != nil {
					return nil, err
				}
				changed = true
			}
			live = append(live, entry)
			continue
		}
		// No restore under this plan replays it, and it is not to come back.
		if env.State == nil {
			env.State = &recoveryState{}
		}
		env.State.asset(record).Withdrawn = true
		env.State.Position = max(env.State.Position, record.Position)
		entry.gone, changed = true, true
	}
	changed = env.noteWaiting(unavailable) || changed
	if !changed && len(live) <= recoveryTail && !env.State.keeps() {
		return payload, nil
	}
	sort.SliceStable(live, func(i, j int) bool {
		return journalBefore(live[i].record, live[j].record)
	})
	if env.State == nil {
		env.State = &recoveryState{}
	}
	// The publication was accepted; a caller that gives up does not change what
	// its entries build.
	ctx = context.WithoutCancel(ctx)
	for len(live) > recoveryTail {
		entry := live[0]
		if entry.record.Related {
			n := 1
			for n < len(live) && live[n].record.Related && live[n].record.Position == entry.record.Position {
				n++
			}
			r.foldRelated(ctx, &env, live[:n], stuck)
			live = live[n:]
			continue
		}
		live = live[1:]
		asset := entry.record.Asset
		if stuck[asset] {
			continue
		}
		if held := env.State.asset(entry.record); held.holdsBack(entry.record.Instance) {
			held.holdBack(entry.record)
			entry.gone = true
			continue
		}
		if err := r.fold(ctx, env.State, entry.record); errors.Is(err, errRefused) {
			env.State.asset(entry.record).holdBack(entry.record)
		} else if err != nil {
			// The stored state of this asset cannot be read or written. Its
			// accepted entries stay, and the other assets go on.
			stuck[asset] = true
			continue
		}
		entry.gone = true
	}
	r.checkKept(ctx, env.State, live)
	if err := writeTail(&env, entries, decoded); err != nil {
		return nil, err
	}
	return json.Marshal(env)
}

// foldRelated moves the whole accepted set from the tail to the checkpoint.
// If one home cannot fold, the existing checkpoint and the set stay intact.
func (r *Recovery) foldRelated(ctx context.Context, env *diskEnv, entries []*tailEntry, stuck map[v1.AssetID]bool) {
	fold := func() (*recoveryState, error) {
		next, err := cloneValue(*env.State)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if stuck[entry.record.Asset] {
				return nil, errors.New("runtime: cannot fold related publication after an unreadable entry")
			}
			if err := r.fold(ctx, &next, entry.record); err != nil {
				return nil, err
			}
		}
		return &next, nil
	}
	if next, err := fold(); err == nil {
		env.State = next
		for _, entry := range entries {
			entry.gone = true
		}
	} else {
		for _, entry := range entries {
			stuck[entry.record.Asset] = true
		}
	}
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

// restoreState loads the state of every asset the plan still publishes on. An
// asset whose state cannot be restored fails its publishers; another asset
// still restores. left names the assets that failed, whose entries are not to be
// replayed.
func (r *Recovery) restoreState(state *recoveryState, superseded map[v1.AssetID]bool, corrupt map[life.InstanceID]bool, fail func(life.InstanceID, error)) (left map[v1.AssetID]bool) {
	left = map[v1.AssetID]bool{}
	if state == nil {
		return left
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
		// This changes the decoded copy only. The next shortening of the file
		// stores the state without them.
		err := r.withdraw(asset, moved)
		raw := asset.State
		if err == nil && (len(raw) == 0 || r.svc.restored(asset.Asset)) {
			continue
		}
		spec := SessionSpec{Asset: asset.Asset, Graph: asset.Graph, Validators: r.validatorsOf(append(slices.Clone(held), asset.Observers...)...)}
		var stored replayedState
		if err == nil {
			err = json.Unmarshal(raw, &stored)
		}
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
	return left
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
