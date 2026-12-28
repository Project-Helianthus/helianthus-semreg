package runtime

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// HostPublicationGrant gives the embedding application one persisted source
// and an explicit set of asset homes.
type HostPublicationGrant struct {
	Source v1.SourceID
	Assets []v1.AssetID
}

// OwnedPublication publishes a host-granted source into its admitted homes.
type OwnedPublication struct {
	rt          *Runtime
	source      v1.SourceID
	epoch       v1.SourceEpochID
	withdrawing bool // guarded by rt.ownedMu
	withdrawn   bool
}

const ownedPublisherPrefix = "host-owned:"

func ownedPublisher(id life.InstanceID) bool {
	return strings.HasPrefix(string(id), ownedPublisherPrefix)
}

func (rt *Runtime) setHostPublicationGrants(grants []HostPublicationGrant) error {
	if len(grants) == 0 {
		return nil
	}
	rt.ownedGrants = make(map[v1.SourceID][]v1.AssetID, len(grants))
	rt.ownedOpen = make(map[v1.SourceID]*OwnedPublication, len(grants))
	for _, grant := range grants {
		if grant.Source.Validate() != nil || grant.Source == installationSource || len(grant.Assets) == 0 ||
			strings.HasPrefix(string(grant.Source), "source:instance:") ||
			strings.HasPrefix(string(grant.Source), "source:observation:") {
			return fmt.Errorf("%w: invalid host publication grant", life.ErrInvalidConfig)
		}
		if _, exists := rt.ownedGrants[grant.Source]; exists {
			return fmt.Errorf("%w: duplicate host publication source", life.ErrInvalidConfig)
		}
		homes := slices.Clone(grant.Assets)
		slices.Sort(homes)
		for i, asset := range homes {
			if asset.Validate() != nil || asset == installationAsset || i > 0 && asset == homes[i-1] {
				return fmt.Errorf("%w: invalid or duplicate host publication asset", life.ErrInvalidConfig)
			}
		}
		rt.ownedGrants[grant.Source] = homes
	}
	return nil
}

// OpenOwnedPublication acquires the configured source for a new publishing
// handle. It fences the previous handle and resumes any current source epochs.
func (rt *Runtime) OpenOwnedPublication(ctx context.Context, source v1.SourceID) (*OwnedPublication, error) {
	rt.ownedMu.Lock()
	defer rt.ownedMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(rt.ownedGrants[source]) == 0 {
		return nil, &v1.Error{ID: v1.InvalidValue, Detail: "host publication source is not granted"}
	}
	if !rt.ownedReady {
		return nil, life.ErrServiceState
	}
	if current := rt.ownedOpen[source]; current != nil && current.withdrawing {
		return nil, &v1.Error{ID: v1.StaleDriverGeneration, Detail: "host publication withdrawal is pending"}
	}
	rt.ownedOrdinal++
	p := &OwnedPublication{rt: rt, source: source,
		epoch: v1.SourceEpochID("epoch." + rt.svc.incarnation + ".host." + strconv.FormatUint(rt.ownedOrdinal, 10))}
	rt.ownedOpen[source] = p
	return p, nil
}

func (p *OwnedPublication) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !p.rt.ownedReady || p.rt.ownedOpen[p.source] != p {
		return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "host publication handle is fenced"}
	}
	return nil
}

// Publish applies one home's records to the normal host cut. The batch names
// its exact source and home. SemReg supplies the publication lifecycle fields.
func (p *OwnedPublication) Publish(ctx context.Context, batch v1.PublicationBatch) error {
	p.rt.ownedMu.Lock()
	defer p.rt.ownedMu.Unlock()
	if err := p.active(ctx); err != nil {
		return err
	}
	if p.withdrawing {
		return &v1.Error{ID: v1.StaleDriverGeneration, Detail: "host publication is being withdrawn"}
	}
	if batch.SourceID != p.source || !slices.Contains(p.rt.ownedGrants[p.source], batch.AssetID) {
		return &v1.Error{ID: v1.InvalidValue, Detail: "host publication source or asset is outside the grant"}
	}
	session, current := p.session(batch.AssetID)
	sealed, err := p.seal(batch, session.spec, current)
	if err != nil {
		return err
	}
	return p.commit(ctx, session, sealed)
}

func (p *OwnedPublication) session(asset v1.AssetID) (*Session, v1.Snapshot) {
	p.rt.svc.mu.Lock()
	defer p.rt.svc.mu.Unlock()
	return p.sessionLocked(asset)
}

func (p *OwnedPublication) sessionLocked(asset v1.AssetID) (*Session, v1.Snapshot) {
	s := p.rt.svc
	id := life.InstanceID(ownedPublisherPrefix + string(p.source))
	spec := SessionSpec{
		Asset: asset, Source: p.source, Epoch: p.epoch, Generation: "1",
		Graph: true, Validators: hostValidators(),
	}
	current := s.heldLocked(asset).snapshot()
	if s.ownedRecords[asset][sourceRecord(p.source)] == p.source {
		for _, cursor := range current.Cursors {
			if cursor.SourceID == p.source && !cursor.Fenced && s.epochStateLocked(asset, p.source, cursor.SourceEpochID) == v1.SourceCurrent {
				spec.Epoch, spec.Generation = cursor.SourceEpochID, cursor.DriverGeneration
				break
			}
		}
	}
	return &Session{svc: s, spec: spec, id: id}, current
}

func (p *OwnedPublication) commit(ctx context.Context, session *Session, batch v1.PublicationBatch) error {
	staged := stagedCommit{batch: batch}
	if err := staged.operators(session); err != nil {
		return err
	}
	return p.rt.recovery.commit(ctx, session, staged)
}

// restampOwnedBatch refreshes the semantic revision assigned by SemReg if a
// driver committed after sealing. Recovery holds the sequence lock until apply.
func (s *Service) restampOwnedBatch(batch *v1.PublicationBatch) error {
	s.mu.Lock()
	revision := v1.Uint64("0")
	if held := s.heldLocked(batch.AssetID); held != nil {
		revision = held.rest.Revisions.Semantic
	}
	s.mu.Unlock()
	if batch.ExpectedSemanticRevision == revision {
		return nil
	}
	batch.ExpectedSemanticRevision = revision
	digest, err := batch.ComputedDigest()
	batch.BatchDigest = digest
	return err
}

func (p *OwnedPublication) seal(input v1.PublicationBatch, spec SessionSpec, current v1.Snapshot) (v1.PublicationBatch, error) {
	if input.SourceEpochID != "" || input.DriverGeneration != "" ||
		len(input.SourceRetirements) != 0 || len(input.GenerationFences) != 0 {
		return v1.PublicationBatch{}, &v1.Error{ID: v1.StaleDriverGeneration, Detail: "host publication lifecycle is assigned by SemReg"}
	}
	b, err := cloneValue(input)
	if err != nil {
		return v1.PublicationBatch{}, err
	}
	if b.Contract == "" {
		b.Contract = v1.ContractKernelV1
	}
	origin := func(ref *v1.OriginRef) bool {
		if ref.SourceEpochID != nil || ref.SourceID != nil && *ref.SourceID != spec.Source {
			return false
		}
		if ref.Kind == v1.OriginNativeObservation {
			ref.SourceID, ref.SourceEpochID = &spec.Source, &spec.Epoch
		}
		return true
	}
	asset := func(id *v1.AssetID) bool {
		if *id != "" && *id != spec.Asset {
			return false
		}
		*id = spec.Asset
		return true
	}
	path := func(epoch *v1.SourceEpochID, generation *v1.Uint64) bool {
		if *epoch != "" || *generation != "" {
			return false
		}
		*epoch, *generation = spec.Epoch, spec.Generation
		return true
	}
	mismatch := &v1.Error{ID: v1.InvalidValue, Detail: "host publication record source, asset or lifecycle"}
	for i := range b.SourceUpserts {
		r := &b.SourceUpserts[i]
		if r.SourceID != spec.Source || r.SourceEpochID != "" {
			return v1.PublicationBatch{}, mismatch
		}
		r.SourceEpochID = spec.Epoch
	}
	for i := range b.BindingUpserts {
		r := &b.BindingUpserts[i]
		if r.SourceID != spec.Source || !asset(&r.AssetID) || !path(&r.SourceEpochID, &r.DriverGeneration) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	for i := range b.IdentityLinkUpserts {
		if !asset(&b.IdentityLinkUpserts[i].AssetID) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	for i := range b.ServiceUpserts {
		r := &b.ServiceUpserts[i]
		if !asset(&r.AssetID) || !path(&r.SourceEpochID, &r.DriverGeneration) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	for i := range b.CapabilityUpserts {
		r := &b.CapabilityUpserts[i]
		if !asset(&r.AssetID) || !path(&r.SourceEpochID, &r.DriverGeneration) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	for i := range b.ResourceUpserts {
		if !origin(&b.ResourceUpserts[i].Origin) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	for i := range b.RelationUpserts {
		if !origin(&b.RelationUpserts[i].Origin) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	for i := range b.AbsenceUpserts {
		if !origin(&b.AbsenceUpserts[i].Origin) {
			return v1.PublicationBatch{}, mismatch
		}
	}
	mono, err := p.rt.svc.liveMono()
	if err != nil {
		return v1.PublicationBatch{}, err
	}
	for i := range b.FactUpserts {
		r := &b.FactUpserts[i]
		if r.SourceEpochID != nil || r.DriverGeneration != nil || !origin(&r.Origin) {
			return v1.PublicationBatch{}, mismatch
		}
		if r.BindingID != nil {
			r.SourceEpochID, r.DriverGeneration = &spec.Epoch, &spec.Generation
		}
		if r.Times.ReceiptMonotonic == (v1.MonotonicPoint{}) {
			r.Times.ReceiptMonotonic = mono
		}
		if r.Times.EvaluateMonotonic == (v1.MonotonicPoint{}) {
			r.Times.EvaluateMonotonic = mono
		}
	}
	return p.finalize(b, spec, current)
}

func (p *OwnedPublication) finalize(b v1.PublicationBatch, spec SessionSpec, current v1.Snapshot) (v1.PublicationBatch, error) {
	expected := current.Revisions.Semantic
	if expected == "" {
		expected = "0"
	}
	base := blankBatch(spec, cursorSequence(current, spec)+1, expected, p.rt.svc.wall())
	b.BatchID = v1.BatchID(fmt.Sprintf("batch:%s:%s:%s:%s", spec.Epoch, instanceDigest(life.InstanceID(spec.Asset)), spec.Generation, base.Sequence))
	b.Sequence, b.ExpectedSemanticRevision = base.Sequence, base.ExpectedSemanticRevision
	b.SourceEpochID, b.DriverGeneration = spec.Epoch, spec.Generation
	if b.ObservedAt == (v1.TimePoint{}) {
		b.ObservedAt = base.ObservedAt
	}
	b.SourceUpserts = emptyIfNil(b.SourceUpserts)
	b.SourceRetirements = emptyIfNil(b.SourceRetirements)
	b.GenerationFences = emptyIfNil(b.GenerationFences)
	b.BindingUpserts = emptyIfNil(b.BindingUpserts)
	b.IdentityLinkUpserts = emptyIfNil(b.IdentityLinkUpserts)
	b.FactUpserts = emptyIfNil(b.FactUpserts)
	b.FactWithdrawals = emptyIfNil(b.FactWithdrawals)
	b.ServiceUpserts = emptyIfNil(b.ServiceUpserts)
	b.ServiceWithdrawals = emptyIfNil(b.ServiceWithdrawals)
	b.CapabilityUpserts = emptyIfNil(b.CapabilityUpserts)
	b.CapabilityWithdrawals = emptyIfNil(b.CapabilityWithdrawals)
	digest, err := b.ComputedDigest()
	b.BatchDigest = digest
	return b, err
}

func emptyIfNil[T any](records []T) []T {
	if records == nil {
		return []T{}
	}
	return records
}

// Withdraw fences the handle and withdraws its source in each admitted home.
// A failed or cancelled withdrawal can be resumed on the same handle.
func (p *OwnedPublication) Withdraw(ctx context.Context) error {
	p.rt.ownedMu.Lock()
	defer p.rt.ownedMu.Unlock()
	if p.withdrawn {
		return nil
	}
	if err := p.active(ctx); err != nil {
		return err
	}
	p.withdrawing = true
	for _, asset := range p.rt.ownedGrants[p.source] {
		session, current := p.session(asset)
		spec := session.spec
		if !slices.ContainsFunc(current.Sources, func(source v1.SourceDescriptor) bool {
			return source.SourceID == spec.Source && source.SourceEpochID == spec.Epoch && source.State == v1.SourceCurrent
		}) {
			continue
		}
		p.rt.svc.mu.Lock()
		records := p.rt.svc.ownedRecords[asset]
		batch := ownedWithdrawal(current, spec, records)
		p.rt.svc.mu.Unlock()
		sealed, err := p.finalize(batch, spec, current)
		if err != nil {
			return err
		}
		if err := p.commit(ctx, session, sealed); err != nil {
			return err
		}
	}
	// An interrupted outcome write can leave a retired source in memory.
	// Settle it even when the resumed withdrawal finds no current epoch.
	recovery := p.rt.recovery
	recovery.seqMu.Lock()
	err := recovery.settlePending(ctx)
	recovery.seqMu.Unlock()
	if err != nil {
		return err
	}
	p.withdrawn = true
	delete(p.rt.ownedOpen, p.source)
	return nil
}

func ownedWithdrawal(current v1.Snapshot, spec SessionSpec, records map[string]v1.SourceID) v1.PublicationBatch {
	b := v1.PublicationBatch{Contract: v1.ContractKernelV1, AssetID: spec.Asset, SourceID: spec.Source,
		SourceRetirements: []v1.SourceEpochID{spec.Epoch}}
	for _, resource := range current.Resources {
		if resource.State == v1.ResourceCurrent && records["resource:"+string(resource.ResourceID)] == spec.Source {
			revision, _ := strconv.ParseUint(string(resource.Revision), 10, 64)
			resource.State = v1.ResourceWithdrawn
			resource.Revision = v1.Uint64(strconv.FormatUint(revision+1, 10))
			b.ResourceUpserts = append(b.ResourceUpserts, resource)
		}
	}
	for _, envelope := range current.Facts {
		for _, fact := range envelope.Candidates {
			// The kernel removes current observed candidates with their binding
			// and retains eligible stale observations under the normal rules.
			if fact.BindingID == nil && records["candidate:"+string(fact.CandidateID)] == spec.Source {
				b.FactWithdrawals = append(b.FactWithdrawals, fact.CandidateID)
			}
		}
	}
	slices.Sort(b.FactWithdrawals)
	for _, relation := range current.Relations {
		key := v1.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To}
		if records[relationRecord(key)] == spec.Source {
			b.RelationWithdrawals = append(b.RelationWithdrawals, key)
		}
	}
	for _, absence := range current.RelationAbsences {
		key := v1.RelationAbsenceKey{Definition: absence.Definition, Resource: absence.Resource, Side: absence.Side}
		if records[absenceRecord(key)] == spec.Source {
			b.AbsenceWithdrawals = append(b.AbsenceWithdrawals, key)
		}
	}
	return b
}

func sourceRecord(id v1.SourceID) string { return "source:" + string(id) }

func relationRecord(key v1.RelationKey) string {
	definition, _ := v1.CanonicalJSON(key.Definition)
	return "relation:" + string(definition) + "\x00" + string(key.From) + "\x00" + string(key.To)
}

func absenceRecord(key v1.RelationAbsenceKey) string {
	definition, _ := v1.CanonicalJSON(key.Definition)
	return "absence:" + string(definition) + "\x00" + string(key.Resource) + "\x00" + string(key.Side)
}

// publicationRecords names the record identities a batch writes. A false value
// marks a withdrawal, or a resource which does not compete for a current home.
func publicationRecords(b v1.PublicationBatch) map[string]bool {
	keys := map[string]bool{sourceRecord(b.SourceID): true}
	for _, r := range b.BindingUpserts {
		keys["binding:"+string(r.BindingID)] = true
	}
	for _, r := range b.IdentityLinkUpserts {
		keys["binding:"+string(r.BindingID)] = true
	}
	for _, r := range b.ServiceUpserts {
		keys["service:"+string(r.InstanceID)] = true
	}
	for _, r := range b.ServiceWithdrawals {
		keys["service:"+string(r)] = false
	}
	for _, r := range b.CapabilityUpserts {
		keys["capability:"+string(r.InstanceID)] = true
	}
	for _, r := range b.CapabilityWithdrawals {
		keys["capability:"+string(r)] = false
	}
	for _, r := range b.FactUpserts {
		keys["candidate:"+string(r.CandidateID)] = true
	}
	for _, r := range b.FactWithdrawals {
		keys["candidate:"+string(r)] = false
	}
	for _, r := range b.ResourceUpserts {
		keys["resource:"+string(r.ResourceID)] = r.State != v1.ResourceWithdrawn
	}
	for _, r := range b.RelationUpserts {
		keys[relationRecord(v1.RelationKey{Definition: r.Definition, From: r.From, To: r.To})] = true
	}
	for _, r := range b.RelationWithdrawals {
		keys[relationRecord(r)] = false
	}
	for _, r := range b.AbsenceUpserts {
		keys[absenceRecord(v1.RelationAbsenceKey{Definition: r.Definition, Resource: r.Resource, Side: r.Side})] = true
	}
	for _, r := range b.AbsenceWithdrawals {
		keys[absenceRecord(r)] = false
	}
	return keys
}

// heldPublicationRecords marks which identities occupy a current home. It
// includes retained observations and tombstones for ownership checks.
func heldPublicationRecords(snapshot v1.Snapshot) map[string]bool {
	keys := publicationRecords(v1.PublicationBatch{
		ResourceUpserts: snapshot.Resources, RelationUpserts: snapshot.Relations, AbsenceUpserts: snapshot.RelationAbsences,
	})
	delete(keys, sourceRecord(""))
	for _, source := range snapshot.Sources {
		keys[sourceRecord(source.SourceID)] = true
	}
	for _, binding := range snapshot.Bindings {
		keys["binding:"+string(binding.BindingID)] = binding.State == v1.BindingCurrent
	}
	for _, service := range snapshot.Services {
		keys["service:"+string(service.InstanceID)] = service.Availability != v1.AvailabilityWithdrawn
	}
	for _, capability := range snapshot.Capabilities {
		keys["capability:"+string(capability.InstanceID)] = capability.Availability != v1.AvailabilityWithdrawn
	}
	for _, record := range snapshot.Retained {
		keys["candidate:"+string(record.Candidate.CandidateID)] = false
	}
	for _, envelope := range snapshot.Facts {
		for _, candidate := range envelope.Candidates {
			keys["candidate:"+string(candidate.CandidateID)] = true
		}
	}
	return keys
}

// checkOwnedPublication runs under the same lock as the kernel commit. Most
// record types already have source checks in the kernel. This also covers
// source-less operator records and collisions between homes on the host cut.
func (s *Service) checkOwnedPublication(batch v1.PublicationBatch, before v1.Snapshot, owned bool) error {
	if !owned && len(s.ownedRecords) == 0 {
		return nil
	}
	keys := publicationRecords(batch)
	asset, source := batch.AssetID, batch.SourceID
	collision := func() error {
		return &v1.Error{ID: v1.DuplicateIdentity, Detail: "publication identity already has an owner or home"}
	}
	if owned {
		restored, err := s.checkHomeRecords(batch, before)
		if err != nil {
			return err
		}
		for home := range s.kernels {
			if home == asset {
				continue
			}
			snapshot := s.heldLocked(home).snapshot()
			for key, current := range heldPublicationRecords(snapshot) {
				if !keys[key] || key == sourceRecord(source) && s.ownedRecords[home][key] == source {
					continue
				}
				if current || (s.ownedRecords[home][key] != source && !isWithdrawnResource(key, snapshot)) {
					return collision()
				}
			}
		}
		if len(restored) == 0 {
			return nil
		}
		return s.previewSuccession(batch, restored)
	}
	for home, records := range s.ownedRecords {
		var held map[string]bool
		for key := range keys {
			if records[key] == "" {
				continue
			}
			// A withdrawn resource can move under the existing graph rules.
			if home != asset && strings.HasPrefix(key, "resource:") {
				if !keys[key] {
					continue
				}
				if held == nil {
					held = heldPublicationRecords(s.heldLocked(home).snapshot())
				}
				if !held[key] {
					continue
				}
			}
			return collision()
		}
	}
	return nil
}

// previewSuccession checks the successor's identity basis on a detached kernel,
// before the batch reaches the live one. The caller holds the service lock.
func (s *Service) previewSuccession(batch v1.PublicationBatch, restored map[string]v1.Resource) error {
	mono, err := s.publicationMono()
	if err != nil {
		return err
	}
	kernel, err := s.kernels[batch.AssetID].Fork()
	if err != nil {
		return err
	}
	after, _, err := kernel.Apply(batch, mono)
	if err != nil {
		return err
	}
	return checkSuccessorIdentity(restored, after, batch.SourceID)
}

// rememberOwnedPublication records only authority metadata. The existing
// snapshot remains the only source of record data for reads and recovery.
func (s *Service) rememberOwnedPublication(batch v1.PublicationBatch, after v1.Snapshot, owned bool) {
	records := s.ownedRecords[batch.AssetID]
	if !owned && len(records) == 0 {
		return
	}
	if s.ownedRecords == nil {
		s.ownedRecords = make(map[v1.AssetID]map[string]v1.SourceID)
	}
	if records == nil {
		records = make(map[string]v1.SourceID)
		s.ownedRecords[batch.AssetID] = records
	}
	held := heldPublicationRecords(after)
	for key := range records {
		if _, exists := held[key]; !exists {
			delete(records, key)
		}
	}
	if owned {
		for key := range publicationRecords(batch) {
			if _, exists := held[key]; exists {
				records[key] = batch.SourceID
			}
		}
	}
	if len(records) == 0 {
		delete(s.ownedRecords, batch.AssetID)
	}
}
