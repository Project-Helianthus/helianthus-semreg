package semreg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"reflect"
	"sort"
	"strings"
	"sync"
)

const (
	maxSnapshotSources      = 32
	maxSnapshotBindings     = 128
	maxSnapshotIdentity     = 128
	maxSnapshotEnvelopes    = 4096
	maxSnapshotRetained     = maxSnapshotEnvelopes
	defaultRetainedCapacity = 40
	maxSnapshotServices     = 1024
	maxSnapshotCapabilities = 2048
	maxSnapshotFences       = 128
	maxSnapshotCursors      = 128
	maxDerivationNodes      = 4096
	// A conforming replacement can transiently contain every retained node and
	// every node in the final graph. Anything larger cannot close to the public
	// maximum because upserted candidates are never silently discarded.
	maxStagedDerivationNodes = maxDerivationNodes * 2
	maxDerivationDepth       = 32
)

// Validate checks the source epoch and driver generation of the fence.
func (f GenerationFence) Validate() error {
	var numeric error
	if !positive(f.DriverGeneration) || !positive(f.Revision) {
		numeric = errID(InvalidIdentifier, "generation fence")
	}
	return bestError(f.SourceID.Validate(), f.SourceEpochID.Validate(), numeric, f.Reason.Validate(), validateEvidenceSet(f.Evidence, 1, 32))
}

// Validate checks the revisions carried by the publication vector.
func (r RevisionVector) Validate() error {
	if !positive(r.Semantic) || !positive(r.Identity) || !positive(r.Facts) || !positive(r.Services) || !positive(r.Capabilities) {
		return errID(InvalidIdentifier, "revision vector")
	}
	if r.Structure != "" && !positive(r.Structure) {
		return errID(InvalidIdentifier, "structure revision")
	}
	return nil
}

// Validate checks the source generation, last publication sequence and batch digest.
func (c PublicationCursor) Validate() error {
	var numeric error
	if !positive(c.DriverGeneration) || !positive(c.LastSequence) {
		numeric = errID(InvalidIdentifier, "publication cursor")
	}
	return bestError(c.SourceID.Validate(), c.SourceEpochID.Validate(), numeric, c.LastBatchDigest.Validate())
}

// Validate checks batch shape, ordering and the digest of the canonical batch.
func (b PublicationBatch) Validate() error {
	structureError := b.validateStructure(true)
	// Digest binds complete canonical bytes independently of acceptance. Every
	// malformed/member/value/bounds/order error precedes digest in the contract;
	// only later reference/lifecycle semantics may safely compete with it.
	if structureError != nil && errorRanks[ErrorIdentifier(structureError)] < errorRanks[DigestMismatch] {
		return structureError
	}
	digest, err := b.computedDigestUnchecked()
	if err != nil {
		return err
	}
	if digest != b.BatchDigest {
		return bestError(structureError, errID(DigestMismatch, "publication batch"))
	}
	return structureError
}

// ComputedDigest returns the canonical batch digest with batch_digest omitted.
// It is useful to seal a newly constructed typed batch before Apply.
func (b PublicationBatch) ComputedDigest() (Digest, error) {
	if err := b.validateStructure(false); err != nil {
		return "", err
	}
	return b.computedDigestUnchecked()
}

func (b PublicationBatch) computedDigestUnchecked() (Digest, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return "", errID(InvalidJSON, "publication batch")
	}
	node, duplicate, err := parseJSON(raw)
	if err != nil {
		return "", err
	}
	if duplicate {
		return "", errID(DuplicateKey, "publication batch")
	}
	filtered := node.object[:0]
	for _, member := range node.object {
		if member.key != "batch_digest" {
			filtered = append(filtered, member)
		}
	}
	node.object = filtered
	var out bytes.Buffer
	if err := writeCanonical(&out, node); err != nil {
		return "", errID(InvalidJSON, "publication batch")
	}
	sum := sha256.Sum256(out.Bytes())
	return Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}

func (b PublicationBatch) validateStructure(requireDigest bool) error {
	var errs []error
	if b.Contract != ContractKernelV1 {
		errs = append(errs, errID(InvalidContract, "publication batch"))
	}
	errs = append(errs, b.BatchID.Validate(), b.AssetID.Validate(), b.SourceID.Validate(), b.SourceEpochID.Validate(), b.ObservedAt.Validate())
	if requireDigest {
		errs = append(errs, b.BatchDigest.Validate())
	}
	if !positive(b.DriverGeneration) || !positive(b.Sequence) {
		errs = append(errs, errID(InvalidIdentifier, "publication order"))
	}
	if _, ok := u64(b.ExpectedSemanticRevision); !ok {
		errs = append(errs, errID(InvalidValue, "expected semantic revision"))
	}

	required := []any{b.SourceUpserts, b.SourceRetirements, b.BindingUpserts, b.IdentityLinkUpserts, b.FactUpserts, b.FactWithdrawals, b.ServiceUpserts, b.ServiceWithdrawals, b.CapabilityUpserts, b.CapabilityWithdrawals, b.GenerationFences}
	for _, collection := range required {
		if reflect.ValueOf(collection).IsNil() {
			errs = append(errs, errID(MissingMember, "publication collection"))
		}
	}
	if len(b.FactUpserts) > maxStagedDerivationNodes || len(b.FactWithdrawals) > maxDerivationNodes {
		errs = append(errs, errID(BoundsExceeded, "publication candidate operations"))
	}
	for _, record := range b.SourceUpserts {
		errs = append(errs, record.Validate())
		if record.State == SourceRetired {
			errs = append(errs, errID(StaleSourceEpoch, "publisher-retired source"))
		}
	}
	for _, epoch := range b.SourceRetirements {
		errs = append(errs, epoch.Validate())
	}
	for _, record := range b.BindingUpserts {
		errs = append(errs, record.Validate())
		if record.State == BindingFenced {
			errs = append(errs, errID(StaleDriverGeneration, "publisher-fenced binding"))
		} else if record.State == BindingRetired {
			errs = append(errs, errID(StaleSourceEpoch, "publisher-retired binding"))
		}
	}
	for _, record := range b.IdentityLinkUpserts {
		errs = append(errs, record.Validate())
	}
	for _, record := range b.FactUpserts {
		errs = append(errs, record.Validate())
	}
	for _, id := range b.FactWithdrawals {
		errs = append(errs, id.Validate())
	}
	for _, record := range b.ServiceUpserts {
		errs = append(errs, record.Validate())
	}
	for _, id := range b.ServiceWithdrawals {
		errs = append(errs, id.Validate())
	}
	for _, record := range b.CapabilityUpserts {
		errs = append(errs, record.Validate())
	}
	for _, id := range b.CapabilityWithdrawals {
		errs = append(errs, id.Validate())
	}
	for _, record := range b.GenerationFences {
		errs = append(errs, record.Validate())
	}

	errs = append(errs,
		orderedUnique(b.SourceUpserts, func(a, z SourceDescriptor) int { return compareSource(a, z) }),
		orderedUnique(b.SourceRetirements, func(a, z SourceEpochID) int { return strings.Compare(string(a), string(z)) }),
		orderedUnique(b.BindingUpserts, func(a, z NativeBinding) int { return strings.Compare(string(a.BindingID), string(z.BindingID)) }),
		orderedUnique(b.IdentityLinkUpserts, func(a, z IdentityLink) int { return strings.Compare(string(a.BindingID), string(z.BindingID)) }),
		orderedUnique(b.FactUpserts, func(a, z FactCandidate) int { return strings.Compare(string(a.CandidateID), string(z.CandidateID)) }),
		orderedUnique(b.FactWithdrawals, func(a, z CandidateID) int { return strings.Compare(string(a), string(z)) }),
		orderedUnique(b.ServiceUpserts, func(a, z ServiceInstance) int { return strings.Compare(string(a.InstanceID), string(z.InstanceID)) }),
		orderedUnique(b.ServiceWithdrawals, func(a, z ServiceInstanceID) int { return strings.Compare(string(a), string(z)) }),
		orderedUnique(b.CapabilityUpserts, func(a, z CapabilityInstance) int { return strings.Compare(string(a.InstanceID), string(z.InstanceID)) }),
		orderedUnique(b.CapabilityWithdrawals, func(a, z CapabilityInstanceID) int { return strings.Compare(string(a), string(z)) }),
		orderedUnique(b.GenerationFences, compareFence),
		b.graphMembersError(),
	)
	return bestError(errs...)
}

func orderedUnique[T any](values []T, compare func(T, T) int) error {
	duplicate, ordered := duplicateAndOrder(values, compare)
	var duplicateErr, orderErr error
	if duplicate {
		duplicateErr = errID(DuplicateKey, "collection")
	}
	if !ordered {
		orderErr = errID(NoncanonicalOrder, "collection")
	}
	return bestError(duplicateErr, orderErr)
}

func compareSource(a, b SourceDescriptor) int {
	if cmp := strings.Compare(string(a.SourceID), string(b.SourceID)); cmp != 0 {
		return cmp
	}
	return strings.Compare(string(a.SourceEpochID), string(b.SourceEpochID))
}

func compareFence(a, b GenerationFence) int {
	if cmp := strings.Compare(string(a.SourceID), string(b.SourceID)); cmp != 0 {
		return cmp
	}
	if cmp := strings.Compare(string(a.SourceEpochID), string(b.SourceEpochID)); cmp != 0 {
		return cmp
	}
	return compareUint64(a.DriverGeneration, b.DriverGeneration)
}

type cursorKey struct {
	source     SourceID
	epoch      SourceEpochID
	generation Uint64
}

type sourceKey struct {
	source SourceID
	epoch  SourceEpochID
}

// PublicationKernel stores exactly one current immutable snapshot for one
// asset. Apply serializes all mutations under one lock and commits only after
// complete post-state validation and canonical serialization succeed.
type PublicationKernel struct {
	mu            sync.RWMutex
	asset         AssetID
	registry      *Registry
	retainedLimit int
	current       *Snapshot
	canonical     []byte
	replays       map[cursorKey]publicationResult
}

type publicationResult struct {
	snapshot  Snapshot
	canonical []byte
}

// PublicationOptions defines the catalog and reservation policy for an asset.
type PublicationOptions struct {
	// Catalog enables graph validation when supplied.
	Catalog GraphCatalog
	// RetainedObservationCapacity reserves space for retained and fence-eligible
	// current observations together. Zero uses the default of 40.
	RetainedObservationCapacity int
}

// Validate checks the caller's reservation against the v1 structural bound.
func (o PublicationOptions) Validate() error {
	if o.RetainedObservationCapacity < 0 || o.RetainedObservationCapacity > maxSnapshotRetained {
		return errID(BoundsExceeded, "retained observation capacity")
	}
	return nil
}

// NewPublicationKernel creates an asset-scoped kernel with the supplied pack validators.
func NewPublicationKernel(asset AssetID, validators ...PackValidator) (*PublicationKernel, error) {
	return NewPublicationKernelWithOptions(asset, PublicationOptions{}, validators...)
}

// NewPublicationKernelWithOptions opens a kernel with the caller's immutable
// reservation policy. The limit applies to new publications; approved history
// can be restored at any capacity within the snapshot structural bound.
func NewPublicationKernelWithOptions(asset AssetID, options PublicationOptions, validators ...PackValidator) (*PublicationKernel, error) {
	if err := asset.Validate(); err != nil {
		return nil, err
	}
	if err := options.Validate(); err != nil {
		return nil, err
	}
	var registry *Registry
	var err error
	if options.Catalog != nil {
		registry, err = NewGraphRegistry(options.Catalog, validators...)
	} else {
		registry, err = NewRegistry(validators...)
	}
	if err != nil {
		return nil, err
	}
	limit := options.RetainedObservationCapacity
	if limit == 0 {
		limit = defaultRetainedCapacity
	}
	return newPublicationKernel(asset, registry, limit), nil
}

func newPublicationKernel(asset AssetID, registry *Registry, retainedLimit int) *PublicationKernel {
	return &PublicationKernel{asset: asset, registry: registry, retainedLimit: retainedLimit, replays: make(map[cursorKey]publicationResult)}
}

// Current returns a deep copy and a copy of its canonical bytes.
func (k *PublicationKernel) Current() (Snapshot, []byte, bool) {
	if k == nil {
		return Snapshot{}, nil, false
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.current == nil {
		return Snapshot{}, nil, false
	}
	return cloneSnapshot(*k.current), append([]byte(nil), k.canonical...), true
}

// CurrentAt is the public current/readback surface. It pairs an immutable audit
// snapshot with its explicit-time evaluation; it never publishes, reseals, or
// mutates retention state.
func (k *PublicationKernel) CurrentAt(context EvaluationContext) (Snapshot, EvaluationView, []byte, bool, error) {
	if k == nil {
		return Snapshot{}, EvaluationView{}, nil, false, errID(InvalidValue, "publication kernel")
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	if k.current == nil {
		return Snapshot{}, EvaluationView{}, nil, false, nil
	}
	snapshot := cloneSnapshot(*k.current)
	canonical := append([]byte(nil), k.canonical...)
	view, err := EvaluateSnapshot(snapshot, context)
	if err != nil {
		return Snapshot{}, EvaluationView{}, nil, false, err
	}
	return snapshot, view, canonical, true, nil
}

// Fork returns an independent in-memory publication point. The registry is
// immutable after NewPublicationKernel freezes its validators and definition
// indexes, so it is deliberately shared; all state that Apply can replace or
// mutate is detached while the source read lock holds one committed instant.
func (k *PublicationKernel) Fork() (*PublicationKernel, error) {
	if k == nil {
		return nil, errID(InvalidValue, "publication kernel")
	}
	k.mu.RLock()
	defer k.mu.RUnlock()

	fork := &PublicationKernel{
		asset:         k.asset,
		registry:      k.registry,
		retainedLimit: k.retainedLimit,
		replays:       make(map[cursorKey]publicationResult, len(k.replays)),
	}
	if k.current != nil {
		current := cloneSnapshot(*k.current)
		fork.current = &current
	}
	fork.canonical = append([]byte(nil), k.canonical...)
	for key, result := range k.replays {
		fork.replays[key] = publicationResult{
			snapshot:  cloneSnapshot(result.snapshot),
			canonical: append([]byte(nil), result.canonical...),
		}
	}
	return fork, nil
}

func cloneSnapshot(snapshot Snapshot) Snapshot {
	raw, _ := json.Marshal(snapshot)
	var clone Snapshot
	_ = json.Unmarshal(raw, &clone)
	return clone
}

func clonePublicationBatch(batch PublicationBatch) PublicationBatch {
	raw, _ := json.Marshal(batch)
	var clone PublicationBatch
	_ = json.Unmarshal(raw, &clone)
	return clone
}

func (k *PublicationKernel) replayResult(key cursorKey) (Snapshot, []byte, error) {
	result, ok := k.replays[key]
	if !ok {
		return Snapshot{}, nil, errID(DanglingReference, "publication replay")
	}
	return cloneSnapshot(result.snapshot), append([]byte(nil), result.canonical...), nil
}

// Apply validates and applies one complete patch. publicationMonotonic is an
// explicit caller-supplied point; the kernel never reads an implicit clock.
func (k *PublicationKernel) Apply(batch PublicationBatch, publicationMonotonic MonotonicPoint) (Snapshot, []byte, error) {
	return k.applyEntry(batch, publicationMonotonic, true, nil)
}

// ApplyIf is Apply that commits only when accept returns nil for the snapshot
// the batch makes. It returns the error of accept as it is and is then
// unchanged. The snapshot is the detached copy that ApplyIf returns, and accept
// may keep it. A batch that repeats the accepted sequence changes nothing, so
// accept is not called for it. accept must not call the kernel.
func (k *PublicationKernel) ApplyIf(batch PublicationBatch, publicationMonotonic MonotonicPoint, accept func(Snapshot) error) (Snapshot, []byte, error) {
	return k.applyEntry(batch, publicationMonotonic, true, accept)
}

func (k *PublicationKernel) applyEntry(batch PublicationBatch, publicationMonotonic MonotonicPoint, admission bool, accept func(Snapshot) error) (Snapshot, []byte, error) {
	if k == nil {
		return Snapshot{}, nil, errID(InvalidValue, "publication kernel")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.applyLocked(batch, publicationMonotonic, admission, accept)
}

func (k *PublicationKernel) applyLocked(batch PublicationBatch, publicationMonotonic MonotonicPoint, admission bool, accept func(Snapshot) error) (Snapshot, []byte, error) {
	structureError := bestError(batch.validateStructure(false), batch.BatchDigest.Validate(), publicationMonotonic.Validate(), publicationHeaderOwnershipError(k.asset, batch), k.graphRecordGateError(batch))
	// Local member validation ranks malformed/missing fields, invalid values,
	// bounds and collection order before reference/lifecycle semantics. Higher-
	// ranked malformed records need no retained lookup at all.
	if structureError != nil && errorRanks[ErrorIdentifier(structureError)] < errorRanks[InvalidValue] {
		return Snapshot{}, nil, structureError
	}

	key := cursorKey{batch.SourceID, batch.SourceEpochID, batch.DriverGeneration}
	cursors := cursorMap(k.current)
	cursor, knownCursor := cursors[key]
	sequenceComparison := 1
	if knownCursor {
		sequenceComparison = compareUint64(batch.Sequence, cursor.LastSequence)
	}
	// Retained source ownership is immutable and needs no structurally valid
	// proposed record or hypothetical post-state. Do not add current-state
	// diagnostics to an accepted or older sequence: those remain in the replay
	// and sequence-conflict partition below.
	if !knownCursor || sequenceComparison > 0 {
		structureError = bestError(structureError, publicationRetainedSourceOwnershipError(k.current, batch))
	}
	// Keep all partial records out of pointer-dependent staging and validator
	// hooks. A well-formed record's semantic error must still compete with
	// independent later state errors.
	if structureError != nil && errorRanks[ErrorIdentifier(structureError)] < errorRanks[DanglingReference] {
		return Snapshot{}, nil, structureError
	}
	failure := structureError
	check := func(err error) { failure = bestError(failure, err) }

	if knownCursor {
		cmp := sequenceComparison
		if cmp <= 0 && structureError != nil {
			// Preserve the accepted-sequence partition: malformed replays do
			// not acquire diagnostics from a hypothetical new post-state.
			return Snapshot{}, nil, structureError
		}
		if cmp < 0 {
			return Snapshot{}, nil, errID(SequenceConflict, "publication sequence")
		}
		if cmp == 0 {
			digest, digestErr := batch.computedDigestUnchecked()
			if digestErr != nil || digest != batch.BatchDigest || batch.BatchDigest != cursor.LastBatchDigest {
				return Snapshot{}, nil, bestError(failure, errID(SequenceConflict, "publication replay bytes"))
			}
			if failure != nil {
				return Snapshot{}, nil, failure
			}
			return k.replayResult(key)
		}
		if cursor.Fenced {
			check(errID(StaleDriverGeneration, "fenced publication cursor"))
		}
	} else if batch.Sequence != "1" {
		check(errID(SequenceConflict, "first publication sequence"))
	}
	for knownKey := range cursors {
		if knownKey.source == batch.SourceID && knownKey.epoch == batch.SourceEpochID && compareUint64(batch.DriverGeneration, knownKey.generation) < 0 {
			check(errID(StaleDriverGeneration, "regressed publication generation"))
		}
	}
	digest, err := batch.computedDigestUnchecked()
	if err != nil {
		return Snapshot{}, nil, err
	}
	if digest != batch.BatchDigest {
		check(errID(DigestMismatch, "publication batch"))
	}
	currentRevision := Uint64("0")
	if k.current != nil {
		currentRevision = k.current.Revisions.Semantic
	}
	if batch.ExpectedSemanticRevision != currentRevision {
		check(errID(RevisionConflict, "semantic revision"))
	}
	// A header epoch that the asset does not hold and that the batch does not
	// declare is not the current one of its source. Nothing of such a batch can
	// resolve, so no post-state is staged. An asset that holds no state yet
	// reports the unresolved publication source instead.
	if k.current != nil && !namesEpoch(k.current.Sources, batch.SourceID, batch.SourceEpochID) && !namesEpoch(batch.SourceUpserts, batch.SourceID, batch.SourceEpochID) {
		check(errID(StaleSourceEpoch, "publication source epoch"))
		return Snapshot{}, nil, failure
	}
	// Detach every pointer and slice before constructing diagnostic state.
	batch = clonePublicationBatch(batch)

	working := emptySnapshot(k.asset)
	if k.current != nil {
		working = cloneSnapshot(*k.current)
	}
	changed, err := k.applyTo(&working, batch, publicationMonotonic)
	check(err)
	if admission {
		check(retainedAdmissionError(working, k.retainedLimit))
	}
	// An owner-tagged relation update moves the asset to the current wire form.
	// Carry the form across unrelated journal entries for deterministic replay.
	if batch.hasRelationChanges() {
		working.legacyRelationRefs = batch.legacyRelationRefs &&
			(working.legacyRelationRefs || k.current == nil ||
				len(k.current.Relations)+len(k.current.RelationAbsences) == 0)
	}
	if len(working.Relations)+len(working.RelationAbsences) == 0 {
		working.legacyRelationRefs = false
	}
	working.Contract = ContractKernelV1
	working.AssetID = k.asset
	working.EvaluatedAt = batch.ObservedAt
	working.EvaluateMonotonic = publicationMonotonic
	working.Revisions = nextRevisionVector(working.Revisions, k.current == nil, changed)
	check(working.Revisions.Validate())
	if failure != nil {
		return Snapshot{}, nil, failure
	}
	working.SnapshotID = "snapshot:pending"
	id, err := working.computedID()
	if err != nil {
		return Snapshot{}, nil, err
	}
	working.SnapshotID = id
	check(working.Validate())
	if failure != nil {
		return Snapshot{}, nil, failure
	}
	// The checks of CanonicalJSON are those that have just passed.
	raw, err := json.Marshal(working)
	if err != nil {
		return Snapshot{}, nil, errID(InvalidJSON, "marshal")
	}
	canonical, err := canonicalize(raw)
	if err != nil {
		return Snapshot{}, nil, err
	}
	committed := cloneSnapshot(working)
	if accept != nil {
		if err := accept(committed); err != nil {
			return Snapshot{}, nil, err
		}
	}
	k.current = &working
	k.canonical = canonical
	// Nothing writes to a committed snapshot or its bytes: every way out of the
	// kernel copies them. The current state and the replay result are one value.
	k.replays[key] = publicationResult{snapshot: working, canonical: canonical}
	// A cursor that left the snapshot recognizes no replay.
	held := cursorMap(&working)
	for replayKey := range k.replays {
		if _, ok := held[replayKey]; !ok {
			delete(k.replays, replayKey)
		}
	}
	return committed, append([]byte(nil), canonical...), nil
}

func namesEpoch(sources []SourceDescriptor, source SourceID, epoch SourceEpochID) bool {
	for _, descriptor := range sources {
		if descriptor.SourceID == source && descriptor.SourceEpochID == epoch {
			return true
		}
	}
	return false
}

// publicationHeaderOwnershipError compares only supplied scalar ownership
// headers. It is safe for partial records and deliberately excludes any check
// that needs a referenced record, inferred identity, or lifecycle state.
func publicationHeaderOwnershipError(kernelAsset AssetID, batch PublicationBatch) error {
	var failure error
	check := func(mismatch bool, detail string) {
		if mismatch {
			failure = bestError(failure, errID(InvalidValue, detail))
		}
	}
	check(batch.AssetID != kernelAsset, "publication asset")
	for _, source := range batch.SourceUpserts {
		check(source.SourceID != batch.SourceID, "source ownership")
	}
	for _, binding := range batch.BindingUpserts {
		check(binding.AssetID != batch.AssetID || binding.SourceID != batch.SourceID || binding.SourceEpochID != batch.SourceEpochID || binding.DriverGeneration != batch.DriverGeneration, "binding ownership")
	}
	for _, fence := range batch.GenerationFences {
		check(fence.SourceID != batch.SourceID || fence.SourceEpochID != batch.SourceEpochID, "generation fence ownership")
	}
	for _, link := range batch.IdentityLinkUpserts {
		check(link.AssetID != batch.AssetID, "identity asset")
	}
	for _, candidate := range batch.FactUpserts {
		if !candidate.observedPath() {
			continue
		}
		check(suppliedObservedOwnershipMismatch(candidate, batch), "candidate ownership")
	}
	for _, service := range batch.ServiceUpserts {
		check(service.AssetID != batch.AssetID || service.SourceEpochID != batch.SourceEpochID || service.DriverGeneration != batch.DriverGeneration, "service header ownership")
	}
	for _, capability := range batch.CapabilityUpserts {
		check(capability.AssetID != batch.AssetID || capability.SourceEpochID != batch.SourceEpochID || capability.DriverGeneration != batch.DriverGeneration, "capability header ownership")
	}
	return failure
}

func suppliedObservedOwnershipMismatch(candidate FactCandidate, batch PublicationBatch) bool {
	mismatch := candidate.Origin.SourceID != nil && *candidate.Origin.SourceID != batch.SourceID
	mismatch = mismatch || candidate.SourceEpochID != nil && *candidate.SourceEpochID != batch.SourceEpochID
	return mismatch || candidate.DriverGeneration != nil && *candidate.DriverGeneration != batch.DriverGeneration
}

// publicationRetainedSourceOwnershipError resolves only IDs whose owners are
// already immutable in the current snapshot. Source ownership cannot be
// changed by a generation fence or epoch retirement, unlike lifecycle path
// checks that must remain in applyTo. Missing IDs remain reference diagnostics.
func publicationRetainedSourceOwnershipError(current *Snapshot, batch PublicationBatch) error {
	if current == nil {
		return nil
	}
	bindings := make(map[NativeBindingID]SourceID, len(current.Bindings))
	for _, binding := range current.Bindings {
		bindings[binding.BindingID] = binding.SourceID
	}
	foreignBinding := func(id NativeBindingID) bool {
		source, ok := bindings[id]
		return ok && source != batch.SourceID
	}

	var failure error
	checkBinding := func(id NativeBindingID, detail string) {
		if foreignBinding(id) {
			failure = bestError(failure, errID(InvalidValue, detail))
		}
	}
	for _, link := range batch.IdentityLinkUpserts {
		checkBinding(link.BindingID, "retained identity-link source ownership")
	}

	candidates := make(map[CandidateID]NativeBindingID)
	if len(batch.FactUpserts) != 0 || len(batch.FactWithdrawals) != 0 {
		for _, envelope := range current.Facts {
			for _, candidate := range envelope.Candidates {
				if candidate.observedPath() && candidate.BindingID != nil {
					candidates[candidate.CandidateID] = *candidate.BindingID
				}
			}
		}
	}
	for _, candidate := range batch.FactUpserts {
		if candidate.observedPath() && candidate.BindingID != nil {
			checkBinding(*candidate.BindingID, "retained candidate binding source ownership")
		}
		if binding, ok := candidates[candidate.CandidateID]; ok {
			checkBinding(binding, "retained candidate source ownership")
		}
	}
	for _, id := range batch.FactWithdrawals {
		if binding, ok := candidates[id]; ok {
			checkBinding(binding, "retained fact-withdrawal source ownership")
		}
	}

	services := make(map[ServiceInstanceID]NativeBindingID)
	if len(batch.ServiceUpserts) != 0 || len(batch.ServiceWithdrawals) != 0 {
		for _, service := range current.Services {
			services[service.InstanceID] = service.BindingID
		}
	}
	for _, service := range batch.ServiceUpserts {
		checkBinding(service.BindingID, "retained service binding source ownership")
		if binding, ok := services[service.InstanceID]; ok {
			checkBinding(binding, "retained service source ownership")
		}
	}
	for _, id := range batch.ServiceWithdrawals {
		if binding, ok := services[id]; ok {
			checkBinding(binding, "retained service-withdrawal source ownership")
		}
	}

	capabilities := make(map[CapabilityInstanceID]NativeBindingID)
	if len(batch.CapabilityUpserts) != 0 || len(batch.CapabilityWithdrawals) != 0 {
		for _, capability := range current.Capabilities {
			capabilities[capability.InstanceID] = capability.BindingID
		}
	}
	for _, capability := range batch.CapabilityUpserts {
		checkBinding(capability.BindingID, "retained capability binding source ownership")
		if binding, ok := capabilities[capability.InstanceID]; ok {
			checkBinding(binding, "retained capability source ownership")
		}
	}
	for _, id := range batch.CapabilityWithdrawals {
		if binding, ok := capabilities[id]; ok {
			checkBinding(binding, "retained capability-withdrawal source ownership")
		}
	}
	return failure
}

type componentChanges struct {
	identity, facts, services, capabilities, structure bool
}

// nextRevisionVector advances the revision vector. Structure is set to 1 on
// the asset's first accepted structural change and increments on every later
// one; it stays omitted until then.
func nextRevisionVector(old RevisionVector, first bool, changed componentChanges) RevisionVector {
	if first {
		result := RevisionVector{Semantic: "1", Identity: "1", Facts: "1", Services: "1", Capabilities: "1"}
		if changed.structure {
			result.Structure = "1"
		}
		return result
	}
	result := old
	if changed.structure {
		result.Structure = increment(old.Structure)
	}
	result.Semantic = increment(old.Semantic)
	if changed.identity {
		result.Identity = increment(old.Identity)
	}
	if changed.facts {
		result.Facts = increment(old.Facts)
	}
	if changed.services {
		result.Services = increment(old.Services)
	}
	if changed.capabilities {
		result.Capabilities = increment(old.Capabilities)
	}
	return result
}

func increment(value Uint64) Uint64 {
	n, _ := u64(value)
	if n == nil {
		return "1"
	}
	n.Add(n, bigOne)
	return Uint64(n.String())
}

var bigOne = func() *big.Int {
	return big.NewInt(1)
}()

func emptySnapshot(asset AssetID) Snapshot {
	return Snapshot{
		Contract: ContractKernelV1, AssetID: asset,
		Sources: []SourceDescriptor{}, Bindings: []NativeBinding{}, IdentityLinks: []IdentityLink{}, Facts: []FactEnvelope{},
		Services: []ServiceInstance{}, Capabilities: []CapabilityInstance{}, Fences: []GenerationFence{}, Cursors: []PublicationCursor{},
	}
}

func cursorMap(snapshot *Snapshot) map[cursorKey]PublicationCursor {
	result := make(map[cursorKey]PublicationCursor)
	if snapshot == nil {
		return result
	}
	for _, cursor := range snapshot.Cursors {
		result[cursorKey{cursor.SourceID, cursor.SourceEpochID, cursor.DriverGeneration}] = cursor
	}
	return result
}

// These post-state checks remain meaningful even when another operation was
// rejected. Cursor cardinality and actionable lifecycle checks in Validate
// require a successful transition; do not fabricate those errors from an
// incomplete diagnostic transition (for example, a missing required fence).
func (s Snapshot) publicationContentErrors() error {
	var failure error
	check := func(err error) { failure = bestError(failure, err) }
	if len(s.Sources) > maxSnapshotSources || len(s.Bindings) > maxSnapshotBindings || identityLinkBoundsExceeded(s.IdentityLinks) || len(s.Facts) > maxSnapshotEnvelopes || len(s.Retained) > maxSnapshotRetained || len(s.Services) > maxSnapshotServices || len(s.Capabilities) > maxSnapshotCapabilities || len(s.Fences) > maxSnapshotFences || len(s.Cursors) > maxSnapshotCursors || len(s.Resources) > maxSnapshotResources || len(s.Relations) > maxSnapshotRelations || len(s.RelationAbsences) > maxSnapshotAbsences {
		check(errID(BoundsExceeded, "snapshot collection"))
	}
	currentSources := make(map[SourceID]int)
	for _, source := range s.Sources {
		check(source.Validate())
		if source.State == SourceCurrent {
			currentSources[source.SourceID]++
			if currentSources[source.SourceID] > 1 {
				check(errID(StaleSourceEpoch, "multiple current source epochs"))
			}
		}
	}
	for _, binding := range s.Bindings {
		check(binding.Validate())
	}
	for _, link := range s.IdentityLinks {
		check(link.Validate())
	}
	for _, fact := range s.Facts {
		check(fact.Validate())
	}
	for _, record := range s.Retained {
		check(record.Validate())
	}
	services := make(map[ServiceInstanceID]ServiceInstance, len(s.Services))
	for _, service := range s.Services {
		check(service.Validate())
		services[service.InstanceID] = service
	}
	for _, capability := range s.Capabilities {
		check(capability.Validate())
		if service, ok := services[capability.ServiceInstance]; !ok || service.BindingID != capability.BindingID || capability.Availability != AvailabilityWithdrawn && service.Availability == AvailabilityWithdrawn {
			check(errID(DanglingReference, "capability service"))
		}
	}
	return failure
}

func containsFence(fences []GenerationFence, source SourceID, epoch SourceEpochID, generation Uint64) bool {
	for _, fence := range fences {
		if fence.SourceID == source && fence.SourceEpochID == epoch && fence.DriverGeneration == generation {
			return true
		}
	}
	return false
}

func withdrawalCovered(batch PublicationBatch, source SourceID, epoch SourceEpochID, generation Uint64) bool {
	if source != batch.SourceID {
		return false
	}
	if epoch == batch.SourceEpochID && generation == batch.DriverGeneration {
		return true
	}
	if containsFence(batch.GenerationFences, source, epoch, generation) {
		return true
	}
	if _, retiring := findRetirement(batch.SourceRetirements, epoch); retiring {
		return true
	}
	return false
}

func findRetirement(retirements []SourceEpochID, epoch SourceEpochID) (SourceEpochID, bool) {
	for _, retired := range retirements {
		if retired == epoch {
			return retired, true
		}
	}
	return "", false
}

func transitionBinding(binding NativeBinding, state BindingState, evidence []EvidenceRef, bindings map[NativeBindingID]NativeBinding, links map[NativeBindingID]IdentityLink, services map[ServiceInstanceID]ServiceInstance, capabilities map[CapabilityInstanceID]CapabilityInstance) error {
	if binding.State != state {
		binding.State, binding.Revision = state, increment(binding.Revision)
		bindings[binding.BindingID] = binding
	}
	if link, ok := links[binding.BindingID]; ok {
		basis, err := unionEvidence(link.Basis, evidence)
		if err != nil {
			return err
		}
		if link.State != LinkWithdrawn || !reflect.DeepEqual(link.Basis, basis) {
			link.Basis = basis
			link.State, link.Revision = LinkWithdrawn, increment(link.Revision)
			links[binding.BindingID] = link
		}
	}
	for id, service := range services {
		if service.BindingID == binding.BindingID && service.Availability != AvailabilityWithdrawn {
			service.Availability, service.Revision = AvailabilityWithdrawn, increment(service.Revision)
			services[id] = service
		}
	}
	for id, capability := range capabilities {
		if capability.BindingID == binding.BindingID && capability.Availability != AvailabilityWithdrawn {
			capability.Availability, capability.Revision = AvailabilityWithdrawn, increment(capability.Revision)
			capabilities[id] = capability
		}
	}
	return nil
}

func unionEvidence(sets ...[]EvidenceRef) ([]EvidenceRef, error) {
	var result []EvidenceRef
	for _, set := range sets {
		result = append(result, set...)
	}
	sort.Slice(result, func(i, j int) bool { return compareEvidence(result[i], result[j]) < 0 })
	dedup := result[:0]
	for _, item := range result {
		if len(dedup) == 0 || compareEvidence(dedup[len(dedup)-1], item) != 0 {
			dedup = append(dedup, item)
		}
	}
	if err := validateEvidenceSet(dedup, 1, 32); err != nil {
		return nil, err
	}
	return append([]EvidenceRef(nil), dedup...), nil
}

func cloneMap[K comparable, V any](source map[K]V) map[K]V {
	result := make(map[K]V, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

func normalizeObjectRevisions[K comparable, V any](before []V, after map[K]V, key func(V) K) {
	previous := make(map[K]V, len(before))
	for _, value := range before {
		previous[key(value)] = value
	}
	for objectKey, value := range after {
		old, ok := previous[objectKey]
		if !ok {
			continue
		}
		oldValue, nextValue := reflect.ValueOf(old), reflect.ValueOf(value)
		oldRevision := oldValue.FieldByName("Revision").Interface().(Uint64)
		oldClone, nextClone := reflect.New(oldValue.Type()).Elem(), reflect.New(nextValue.Type()).Elem()
		oldClone.Set(oldValue)
		nextClone.Set(nextValue)
		oldClone.FieldByName("Revision").Set(reflect.ValueOf(Uint64("0")))
		nextClone.FieldByName("Revision").Set(reflect.ValueOf(Uint64("0")))
		revision := oldRevision
		if !reflect.DeepEqual(oldClone.Interface(), nextClone.Interface()) {
			revision = increment(oldRevision)
		}
		nextClone.FieldByName("Revision").Set(reflect.ValueOf(revision))
		after[objectKey] = nextClone.Interface().(V)
	}
}

func validateRevisionedUpsert[T any](old, next T) (bool, error) {
	if reflect.DeepEqual(old, next) {
		return false, nil
	}
	oldValue, nextValue := reflect.ValueOf(old), reflect.ValueOf(next)
	oldRevision := oldValue.FieldByName("Revision").Interface().(Uint64)
	nextRevision := nextValue.FieldByName("Revision").Interface().(Uint64)
	oldClone, nextClone := reflect.New(oldValue.Type()).Elem(), reflect.New(nextValue.Type()).Elem()
	oldClone.Set(oldValue)
	nextClone.Set(nextValue)
	oldClone.FieldByName("Revision").Set(reflect.ValueOf(Uint64("0")))
	nextClone.FieldByName("Revision").Set(reflect.ValueOf(Uint64("0")))
	if reflect.DeepEqual(oldClone.Interface(), nextClone.Interface()) || nextRevision != increment(oldRevision) {
		return false, errID(RevisionConflict, "object revision")
	}
	return true, nil
}

func lifecycleError(binding NativeBinding) error {
	if binding.State == BindingRetired {
		return errID(StaleSourceEpoch, "retired binding")
	}
	return errID(StaleDriverGeneration, "fenced binding")
}

func lifecycleOrValue(binding NativeBinding, detail string) error {
	if binding.State != BindingCurrent {
		return lifecycleError(binding)
	}
	return errID(InvalidValue, detail)
}

func validatePriorBindingForBatch(id NativeBindingID, batch PublicationBatch, bindings map[NativeBindingID]NativeBinding) error {
	binding, ok := bindings[id]
	if !ok {
		return errID(DanglingReference, "prior object binding")
	}
	if binding.SourceID != batch.SourceID {
		return errID(InvalidValue, "prior object source ownership")
	}
	if binding.State != BindingCurrent {
		return lifecycleError(binding)
	}
	if binding.SourceEpochID != batch.SourceEpochID || binding.DriverGeneration != batch.DriverGeneration {
		return errID(InvalidValue, "prior object lifecycle ownership")
	}
	return nil
}

func validateObservedForBatch(candidate FactCandidate, batch PublicationBatch, bindings map[NativeBindingID]NativeBinding) error {
	var failure error
	if candidate.Origin.SourceID == nil || candidate.SourceEpochID == nil || candidate.DriverGeneration == nil || suppliedObservedOwnershipMismatch(candidate, batch) {
		failure = errID(InvalidValue, "candidate ownership")
	}
	if candidate.BindingID == nil {
		return bestError(failure, errID(MissingMember, "observed source path"))
	}
	binding, ok := bindings[*candidate.BindingID]
	if !ok {
		return bestError(failure, errID(DanglingReference, "candidate binding"))
	}
	if binding.SourceID != batch.SourceID || binding.SourceEpochID != batch.SourceEpochID || binding.DriverGeneration != batch.DriverGeneration {
		failure = bestError(failure, errID(InvalidValue, "candidate binding ownership"))
	}
	if binding.State != BindingCurrent {
		failure = bestError(failure, lifecycleError(binding))
	}
	return failure
}

func sortedMapValues[K comparable, V any](values map[K]V, compare func(V, V) int) []V {
	result := make([]V, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	sort.Slice(result, func(i, j int) bool { return compare(result[i], result[j]) < 0 })
	return result
}

func compareCursor(a, b PublicationCursor) int {
	if cmp := strings.Compare(string(a.SourceID), string(b.SourceID)); cmp != 0 {
		return cmp
	}
	if cmp := strings.Compare(string(a.SourceEpochID), string(b.SourceEpochID)); cmp != 0 {
		return cmp
	}
	return compareUint64(a.DriverGeneration, b.DriverGeneration)
}

func closeCandidateGraph(candidates map[CandidateID]FactCandidate, upserted map[CandidateID]struct{}, bindings map[NativeBindingID]NativeBinding) error {
	if len(candidates) > maxStagedDerivationNodes {
		return errID(BoundsExceeded, "derivation staging nodes")
	}
	resolver := candidateGraphResolver{
		candidates: candidates,
		bindings:   bindings,
		states:     make(map[CandidateID]uint8, len(candidates)),
		results:    make(map[CandidateID]candidateGraphResult, len(candidates)),
	}
	ids := make([]CandidateID, 0, len(candidates))
	for id := range candidates {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	resolver.findCycles(ids)
	var upsertError error
	var remove []CandidateID
	for _, id := range ids {
		if _, err := resolver.resolve(id); err != nil {
			if _, isUpsert := upserted[id]; isUpsert {
				upsertError = bestError(upsertError, err)
			} else {
				remove = append(remove, id)
			}
		}
	}
	for _, id := range remove {
		delete(candidates, id)
	}
	var sizeError error
	if len(candidates) > maxDerivationNodes {
		sizeError = errID(BoundsExceeded, "derivation nodes")
	}
	return bestError(upsertError, sizeError)
}

type candidateGraphResult struct {
	paths []SourcePathRef
	depth int
	err   error
}

type candidateGraphResolver struct {
	candidates map[CandidateID]FactCandidate
	bindings   map[NativeBindingID]NativeBinding
	states     map[CandidateID]uint8
	results    map[CandidateID]candidateGraphResult
	cycles     map[CandidateID][]CandidateID
}

func (r *candidateGraphResolver) resolve(id CandidateID) (candidateGraphResult, error) {
	if r.states[id] == 1 {
		return candidateGraphResult{}, errID(DerivationCycle, "candidate graph")
	}
	if r.states[id] == 2 {
		result := r.results[id]
		return result, result.err
	}
	if component := r.cycles[id]; len(component) != 0 {
		return r.resolveCycle(component)
	}
	candidate, ok := r.candidates[id]
	if !ok {
		return candidateGraphResult{}, errID(DanglingReference, "derivation input")
	}
	r.states[id] = 1
	result := candidateGraphResult{depth: 1}
	finish := func(err error) (candidateGraphResult, error) {
		result.err = err
		r.states[id], r.results[id] = 2, result
		return result, err
	}
	if candidate.observedPath() {
		if candidate.BindingID == nil || candidate.SourceEpochID == nil || candidate.DriverGeneration == nil || candidate.Origin.SourceID == nil {
			return finish(errID(DanglingReference, "observed candidate path"))
		}
		binding, bindingOK := r.bindings[*candidate.BindingID]
		if !bindingOK {
			return finish(errID(DanglingReference, "observed candidate binding"))
		}
		if binding.State != BindingCurrent {
			return finish(lifecycleError(binding))
		}
		if binding.SourceID != *candidate.Origin.SourceID || binding.SourceEpochID != *candidate.SourceEpochID || binding.DriverGeneration != *candidate.DriverGeneration {
			return finish(errID(DanglingReference, "observed candidate path"))
		}
		result.paths = []SourcePathRef{{BindingID: *candidate.BindingID, SourceID: *candidate.Origin.SourceID, SourceEpochID: *candidate.SourceEpochID, DriverGeneration: *candidate.DriverGeneration}}
		return finish(nil)
	}
	if candidate.Origin.Kind == OriginDeclared {
		return finish(nil)
	}
	if candidate.Derivation == nil {
		return finish(errID(DanglingReference, "derived candidate"))
	}
	var paths []SourcePathRef
	var failure error
	for _, input := range candidate.Derivation.Inputs {
		dependency, dependencyOK := r.candidates[input.CandidateID]
		if !dependencyOK || dependency.Revision != input.CandidateRevision {
			failure = bestError(failure, errID(DanglingReference, "derivation input"))
			continue
		}
		resolved, err := r.resolve(input.CandidateID)
		if err != nil {
			failure = bestError(failure, err)
			continue
		}
		if !reflect.DeepEqual(resolved.paths, input.SourcePaths) {
			failure = bestError(failure, errID(DanglingReference, "derivation source paths"))
		}
		if resolved.depth+1 > result.depth {
			result.depth = resolved.depth + 1
		}
		paths = append(paths, resolved.paths...)
	}
	if result.depth > maxDerivationDepth {
		failure = bestError(failure, errID(DerivationCycle, "derivation depth"))
	}
	sort.Slice(paths, func(i, j int) bool { return compareSourcePath(paths[i], paths[j]) < 0 })
	dedup := paths[:0]
	for _, path := range paths {
		if len(dedup) == 0 || compareSourcePath(dedup[len(dedup)-1], path) != 0 {
			dedup = append(dedup, path)
		}
	}
	if len(dedup) > 32 {
		failure = bestError(failure, errID(BoundsExceeded, "derivation source paths"))
	}
	if failure != nil {
		return finish(failure)
	}
	result.paths = append([]SourcePathRef(nil), dedup...)
	return finish(nil)
}

// Collapse strongly connected components before memoizing failures. A DFS
// back-edge alone cannot finalize a node's diagnostics: another member of the
// cycle may have a missing input. Tarjan's pass and the condensed traversal
// each visit every node/edge once; diagnostics occupy one result per node.
func (r *candidateGraphResolver) findCycles(ids []CandidateID) {
	r.cycles = make(map[CandidateID][]CandidateID)
	index, low := make(map[CandidateID]int), make(map[CandidateID]int)
	onStack := make(map[CandidateID]bool)
	var stack []CandidateID
	next := 0
	var visit func(CandidateID)
	visit = func(id CandidateID) {
		next++
		index[id], low[id] = next, next
		stack = append(stack, id)
		onStack[id] = true
		candidate := r.candidates[id]
		if candidate.Derivation != nil {
			for _, input := range candidate.Derivation.Inputs {
				child, exists := r.candidates[input.CandidateID]
				if !exists || child.Revision != input.CandidateRevision {
					continue
				}
				if index[input.CandidateID] == 0 {
					visit(input.CandidateID)
					if low[input.CandidateID] < low[id] {
						low[id] = low[input.CandidateID]
					}
				} else if onStack[input.CandidateID] && index[input.CandidateID] < low[id] {
					low[id] = index[input.CandidateID]
				}
			}
		}
		if low[id] != index[id] {
			return
		}
		var component []CandidateID
		for {
			last := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[last] = false
			component = append(component, last)
			if last == id {
				break
			}
		}
		cyclic := len(component) > 1
		if !cyclic && candidate.Derivation != nil {
			for _, input := range candidate.Derivation.Inputs {
				if input.CandidateID == id && input.CandidateRevision == candidate.Revision {
					cyclic = true
				}
			}
		}
		if cyclic {
			sort.Slice(component, func(i, j int) bool { return component[i] < component[j] })
			for _, member := range component {
				r.cycles[member] = component
			}
		}
	}
	for _, id := range ids {
		if index[id] == 0 {
			visit(id)
		}
	}
}

func (r *candidateGraphResolver) resolveCycle(component []CandidateID) (candidateGraphResult, error) {
	failure := errID(DerivationCycle, "candidate graph")
	for _, id := range component {
		for _, input := range r.candidates[id].Derivation.Inputs {
			dependency, ok := r.candidates[input.CandidateID]
			if !ok || dependency.Revision != input.CandidateRevision {
				failure = bestError(failure, errID(DanglingReference, "derivation input"))
				continue
			}
			if other := r.cycles[input.CandidateID]; len(other) != 0 && other[0] == component[0] {
				continue
			}
			resolved, err := r.resolve(input.CandidateID)
			failure = bestError(failure, err)
			if err == nil && !reflect.DeepEqual(resolved.paths, input.SourcePaths) {
				failure = bestError(failure, errID(DanglingReference, "derivation source paths"))
			}
		}
	}
	result := candidateGraphResult{err: failure}
	for _, id := range component {
		r.states[id], r.results[id] = 2, result
	}
	return result, failure
}

func rebuildEnvelopes(previous []FactEnvelope, asset AssetID, candidates map[CandidateID]FactCandidate) ([]FactEnvelope, error) {
	oldByKey := make(map[string]FactEnvelope, len(previous))
	for _, envelope := range previous {
		key, err := factKeyIdentity(envelope.Key)
		if err != nil {
			return nil, err
		}
		oldByKey[key] = envelope
	}
	type group struct {
		key        FactKey
		candidates []FactCandidate
	}
	groups := make(map[string]*group)
	for _, candidate := range candidates {
		key, err := factKeyIdentity(candidate.Key)
		if err != nil {
			return nil, err
		}
		if groups[key] == nil {
			groups[key] = &group{key: candidate.Key}
		}
		groups[key].candidates = append(groups[key].candidates, candidate)
	}
	keys := make([]string, 0, len(groups))
	for key := range groups {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]FactEnvelope, 0, len(keys))
	for _, key := range keys {
		group := groups[key]
		sort.Slice(group.candidates, func(i, j int) bool { return group.candidates[i].CandidateID < group.candidates[j].CandidateID })
		conflicts, err := deriveConflicts(asset, group.key, group.candidates)
		if err != nil {
			return nil, err
		}
		revision := Uint64("1")
		if old, ok := oldByKey[key]; ok {
			revision = old.Revision
			if !reflect.DeepEqual(old.Candidates, group.candidates) || !reflect.DeepEqual(old.Conflicts, conflicts) {
				revision = increment(old.Revision)
			}
		}
		result = append(result, FactEnvelope{AssetID: asset, Key: group.key, Candidates: group.candidates, Conflicts: conflicts, Revision: revision})
	}
	return result, nil
}

func factKeyIdentity(key FactKey) (string, error) {
	canonical, err := CanonicalJSON(key)
	return string(canonical), err
}

// computedID derives the identifier from canonical bytes, so graph members must
// first be valid and in canonical order. A snapshot without them hashes the
// same bytes as before they existed.
func (s Snapshot) computedID() (SnapshotID, error) {
	if err := s.graphMembersError(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return "", errID(InvalidJSON, "snapshot identity")
	}
	node, duplicate, err := parseJSON(raw)
	if err != nil {
		return "", err
	}
	if duplicate {
		return "", errID(DuplicateKey, "snapshot identity")
	}
	filtered := node.object[:0]
	for _, member := range node.object {
		if member.key != "snapshot_id" {
			filtered = append(filtered, member)
		}
	}
	node.object = filtered
	var out bytes.Buffer
	if err := writeCanonical(&out, node); err != nil {
		return "", errID(InvalidJSON, "snapshot identity")
	}
	sum := sha256.Sum256(out.Bytes())
	return SnapshotID("sha256:" + hex.EncodeToString(sum[:])), nil
}

func retainedObservationOrderError(records []RetainedObservationRecord) error {
	seen := make(map[string]struct{}, len(records))
	var previous string
	for index, record := range records {
		identity, err := retainedObservationIdentity(record.Candidate)
		if err != nil {
			return err
		}
		if _, exists := seen[identity]; exists {
			return errID(DuplicateKey, "retained observations")
		}
		if index != 0 && strings.Compare(previous, identity) > 0 {
			return errID(NoncanonicalOrder, "retained observations")
		}
		seen[identity] = struct{}{}
		previous = identity
	}
	return nil
}

func retainedObservationIdentity(candidate FactCandidate) (string, error) {
	if candidate.BindingID == nil || candidate.SourceEpochID == nil || candidate.DriverGeneration == nil {
		return "", errID(InvalidValue, "retained observation identity")
	}
	key, err := CanonicalJSON(candidate.Key)
	if err != nil {
		return "", err
	}
	return string(candidate.CandidateID) + "\x00" + string(candidate.Revision) + "\x00" + string(key) + "\x00" + string(*candidate.BindingID) + "\x00" + string(*candidate.SourceEpochID) + "\x00" + string(*candidate.DriverGeneration), nil
}

func compareEnvelope(a, b FactEnvelope) int {
	aKey, _ := factKeyIdentity(a.Key)
	bKey, _ := factKeyIdentity(b.Key)
	return strings.Compare(aKey, bKey)
}

func closeCandidateGraphStrict(candidates map[CandidateID]FactCandidate, bindings map[NativeBindingID]NativeBinding) error {
	all := make(map[CandidateID]struct{}, len(candidates))
	for id := range candidates {
		all[id] = struct{}{}
	}
	return closeCandidateGraph(candidates, all, bindings)
}
