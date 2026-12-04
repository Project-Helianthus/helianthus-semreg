package runtime

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func TestCommitRejectsADeclaredLineageAndCandidateThatDisagree(t *testing.T) {
	cert := testEvidence("certification:one")
	cert.Kind = v1.EvidenceKindCertification
	for _, tc := range []struct {
		name    string
		lineage driver.OriginKind
		declare bool
	}{
		{"declared lineage with a native candidate", driver.OriginDeclared, false},
		{"measured lineage with a declared candidate", driver.OriginMeasured, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := newTestClock()
			svc := openService(t, clock)
			session := openPlain(t, svc, "unit.declared", "asset:declared", "source:declared", "epoch:declared", "1")
			fact := keepFresh(observedFact(session.spec, "candidate:declared", "binding:declared", "1", "32165", clock.Now(), 100))
			if tc.declare {
				fact.BindingID, fact.SourceEpochID, fact.DriverGeneration = nil, nil, nil
				fact.Quality.Assertion = v1.AssertionInferred
				fact.Origin = v1.OriginRef{OriginID: "origin:declared", Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{cert}}
			}
			self := driver.InputRef{At: graph.CutRef{}, Candidate: "candidate:declared", Revision: "1"}
			err := commitErr(session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{fact} }, func(tx *transaction) {
				tx.self, tx.origin, tx.hasLine = self, driver.Origin{Kind: tc.lineage, Evidence: []v1.EvidenceRef{cert}}, true
			})
			if err == nil || !strings.Contains(err.Error(), "disagree") {
				t.Fatalf("commit error: %v", err)
			}
		})
	}
}

// Exercise the same takeover shape in the original epoch and after journal
// replay into a new epoch, including a sibling member on a sibling resource.
func TestHostRetiresOwnedDeclaredCandidate(t *testing.T) {
	for _, recovered := range []bool{false, true} {
		name := "same epoch"
		if recovered {
			name = "successor epoch"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("committed outcome", func(t *testing.T) {
				testOwnedDeclaredTakeover(t, recovered, false)
			})
			t.Run("pending outcome", func(t *testing.T) {
				testOwnedDeclaredTakeover(t, recovered, true)
			})
		})
	}
}

func testOwnedDeclaredTakeover(t *testing.T, recovered, failOutcome bool) {
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	owner := openPlain(t, svc, "unit.declared", "asset:declared", "source:declared", "epoch:initial", "1")
	store := &gateStore{MemoryStore: loadStore(t, owner.id)}
	svc.BindRecovery(store)

	begin := func(session *Session) driver.PublicationTransaction {
		t.Helper()
		tx, err := (&hostPublisher{session: session, rt: &Runtime{svc: svc}}).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return tx
	}
	stage := func(tx driver.PublicationTransaction, batch v1.PublicationBatch) {
		t.Helper()
		if err := tx.Stage(batch); err != nil {
			t.Fatal(err)
		}
	}
	fact := func(session *Session, id, revision string) v1.FactCandidate {
		return keepFresh(observedFact(session.spec, id, "binding:test", revision, "32165", clock.Now(), 100))
	}
	targetKey := dhwKey()
	targetKey.Dimensions = []v1.Dimension{
		{ID: "thermal.dimension.resource", Value: v1.Value{Kind: v1.ValueText, Text: textPointer("resource:first")}},
		{ID: "thermal.dimension.type", Value: v1.Value{Kind: v1.ValueText, Text: textPointer("temperature")}},
	}
	makeDeclared := func(id string, key v1.FactKey) v1.FactCandidate {
		c := fact(owner, id, "1")
		c.Key = key
		cert := testEvidence(id)
		cert.Kind = v1.EvidenceKindCertification
		c.BindingID, c.SourceEpochID, c.DriverGeneration = nil, nil, nil
		c.Quality.Assertion = v1.AssertionInferred
		c.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + id), Kind: v1.OriginDeclared, Evidence: []v1.EvidenceRef{cert}}
		c.Evidence = []v1.EvidenceRef{cert}
		return c
	}
	siblingKey := targetKey
	siblingKey.Dimensions = append([]v1.Dimension(nil), targetKey.Dimensions...)
	siblingKey.Dimensions[0].Value.Text = textPointer("resource:second")
	otherMember := targetKey
	otherMember.FactID = "thermal.measurement.air_temperature"
	first := memberNode(t, svc, "unit.declared", "slot.first")
	second := memberNode(t, svc, "unit.declared", "slot.second")
	native := fact(owner, "candidate:observed", "1")
	native.Key = otherMember
	declared := []v1.FactCandidate{
		makeDeclared("candidate:target", targetKey),
		makeDeclared("candidate:sibling", siblingKey),
		makeDeclared("candidate:member", otherMember),
	}
	source := []driver.Source{
		declareFact(first, first, "declared.target", 1, declared[0]),
		declareFact(second, second, "declared.sibling", 1, declared[1]),
		declareFact(first, first, "declared.member", 1, declared[2]),
	}
	tx := begin(owner)
	for i, candidate := range declared {
		if err := tx.DeclareSource(source[i]); err != nil {
			t.Fatal(err)
		}
		if err := tx.StageSample(driver.Sample{From: source[i], Candidate: candidate}); err != nil {
			t.Fatal(err)
		}
	}
	stage(tx, v1.PublicationBatch{
		SourceUpserts:       []v1.SourceDescriptor{descriptorOf(owner.spec, "registry:test")},
		BindingUpserts:      []v1.NativeBinding{bindingOf(owner.spec, "binding:test", "native:test")},
		IdentityLinkUpserts: []v1.IdentityLink{linkOf(owner.spec, "binding:test", "link:test", nil)},
		FactUpserts:         append(declared, native),
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	initial := assetSnap(t, svc, owner.spec.Asset)
	targetID := v1.CandidateID(scopedID(owner.spec, string(declared[0].CandidateID)))
	nativeID := v1.CandidateID(scopedID(owner.spec, string(native.CandidateID)))
	if recovered {
		svc = openService(t, clock)
		owner = openPlain(t, svc, "unit.declared", "asset:declared", "source:declared", "epoch:successor", "2")
		if err := svc.BindRecovery(store).Restore(ctx, store.Recovery()); err != nil {
			t.Fatal(err)
		}
		if got := assetSnap(t, svc, owner.spec.Asset); got.SnapshotID != initial.SnapshotID {
			t.Fatal("successor did not recover the original member")
		}
	}

	retire := func(tx driver.PublicationTransaction, key v1.FactKey, id v1.CandidateID) {
		t.Helper()
		port, ok := tx.(interface {
			RetireOwnedDeclaredCandidate(v1.FactKey, v1.CandidateID) error
		})
		if !ok {
			t.Fatal("ordinary publication transaction has no declared retirement operation")
		}
		if err := port.RetireOwnedDeclaredCandidate(key, id); err != nil {
			t.Fatal(err)
		}
	}
	checkState := func(withdrawn bool) {
		t.Helper()
		view, err := svc.CaptureView(ctx, driver.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		for i, decl := range source {
			state := sourceState(svc.Element(decl.For, view), decl.PathKey)
			if i == 0 && withdrawn {
				if state.Disposition != sources.DispositionWithdrawn || state.Latest != nil {
					t.Fatalf("retired sample still resolves: %+v", state)
				}
			} else if state.Latest == nil || !sameFactKey(state.Latest.Candidate.Key, decl.For.Key) {
				t.Fatalf("missing sample for %s: %+v", decl.PathKey, state)
			}
		}
	}
	checkState(false)
	err := commitErr(owner, func(batch *v1.PublicationBatch) {
		batch.ExpectedSemanticRevision = "999"
	}, func(tx *transaction) {
		retire(tx, targetKey, targetID)
	})
	var conflict *v1.Error
	if !errors.As(err, &conflict) || conflict.ID != v1.RevisionConflict ||
		conflict.Detail != "declared retirement semantic revision" {
		t.Fatalf("future revision was not refused at authorization: %v", err)
	}
	const retirementRefusal = "declared retirement candidate, key or issuing owner"
	reject := func(session *Session, key v1.FactKey, id v1.CandidateID, batch v1.PublicationBatch, wantDetail string) {
		t.Helper()
		before := svc.positionUnsafe()
		tx := begin(session)
		retire(tx, key, id)
		stage(tx, batch)
		err := tx.Commit(ctx)
		if err == nil || !strings.Contains(err.Error(), wantDetail) {
			t.Fatalf("commit error = %v, want %q", err, wantDetail)
		}
		if wantDetail == retirementRefusal {
			var invalid *v1.Error
			if !errors.As(err, &invalid) || invalid.ID != v1.InvalidValue {
				t.Fatalf("retirement refusal = %v", err)
			}
		}
		if got := assetSnap(t, svc, owner.spec.Asset); got.SnapshotID != initial.SnapshotID || svc.positionUnsafe() != before {
			t.Fatal("failed commit changed the member or cursor")
		}
		checkState(false)
	}

	foreign := openPlain(t, svc, "unit.foreign", string(owner.spec.Asset), "source:foreign", "epoch:foreign", "1")
	otherAsset := openPlain(t, svc, "unit.declared", "asset:other", "source:other", "epoch:other", "1")
	otherDriverSpec := owner.spec
	otherDriverSpec.Driver = "driver.foreign"
	otherDriver, err := svc.OpenSession(otherDriverSpec)
	if err != nil {
		t.Fatal(err)
	}
	reject(foreign, targetKey, targetID, v1.PublicationBatch{}, retirementRefusal)
	reject(otherAsset, targetKey, targetID, v1.PublicationBatch{}, retirementRefusal)
	reject(otherDriver, targetKey, targetID, v1.PublicationBatch{}, retirementRefusal)
	reject(owner, native.Key, nativeID, v1.PublicationBatch{}, retirementRefusal)
	reject(owner, targetKey, declared[0].CandidateID, v1.PublicationBatch{}, retirementRefusal)
	pack, version, otherType := targetKey, targetKey, targetKey
	pack.PackID = "helianthus.pack.synthetic"
	version.PackVersion = "1.0.1"
	otherType.Dimensions = append([]v1.Dimension(nil), targetKey.Dimensions...)
	otherType.Dimensions[1].Value.Text = textPointer("other")
	otherDimension := targetKey
	otherDimension.Dimensions = append([]v1.Dimension(nil), targetKey.Dimensions...)
	otherDimension.Dimensions[1].ID = "thermal.dimension.variant"
	for _, key := range []v1.FactKey{pack, version, otherMember, siblingKey, otherType, otherDimension} {
		reject(owner, key, targetID, v1.PublicationBatch{}, retirementRefusal)
	}
	replacement := fact(owner, "candidate:replacement", "2")
	replacement.Key = targetKey
	replacementBatch := v1.PublicationBatch{FactUpserts: []v1.FactCandidate{replacement}}
	if recovered {
		replacementBatch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(owner.spec, "registry:test")}
		replacementBatch.BindingUpserts = []v1.NativeBinding{bindingOf(owner.spec, "binding:test", "native:test")}
		replacementBatch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(owner.spec, "binding:test", "link:test", nil)}
	}
	invalid := replacementBatch
	invalid.FactUpserts = []v1.FactCandidate{replacement}
	absent := v1.NativeBindingID("binding:absent")
	invalid.FactUpserts[0].BindingID, invalid.FactUpserts[0].Origin.BindingID = &absent, &absent
	reject(owner, targetKey, targetID, invalid, "binding")

	store.failOpen = true
	reject(owner, targetKey, targetID, replacementBatch, "secure write failed")
	store.failOpen = false

	tx = begin(owner)
	retire(tx, targetKey, targetID)
	stage(tx, replacementBatch)
	prepared := *tx.(*hostTransaction).PublicationTransaction.(*transaction).batch
	if failOutcome {
		svc.recovery.beforeApply = func() {
			store.mu.Lock()
			store.openFail = 1
			store.mu.Unlock()
		}
	}
	err = tx.Commit(ctx)
	if failOutcome {
		if err == nil || !strings.Contains(err.Error(), "outcome write failed") {
			t.Fatalf("commit error = %v, want an outcome write failure", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	svc.recovery.beforeApply = nil
	after := assetSnap(t, svc, owner.spec.Asset)
	replacementID := v1.CandidateID(scopedID(owner.spec, string(replacement.CandidateID)))
	if !candidateGone(initial, after, targetID, "1") || factCandidate(after, replacementID, "2") == nil {
		t.Fatal("commit did not atomically replace the declared candidate")
	}
	for _, envelope := range initial.Facts {
		for _, prior := range envelope.Candidates {
			if prior.CandidateID != targetID && !reflect.DeepEqual(&prior, factCandidate(after, prior.CandidateID, prior.Revision)) {
				t.Fatalf("commit changed unrelated candidate %s", prior.CandidateID)
			}
		}
	}
	checkState(true)

	replay := func(session *Session, batch v1.PublicationBatch, key v1.FactKey) error {
		t.Helper()
		tx, err := session.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		retire(tx, key, targetID)
		stage(tx, batch)
		return tx.Commit(ctx)
	}
	position := svc.positionUnsafe()
	if err := replay(owner, prepared, targetKey); err != nil {
		t.Fatalf("exact retirement replay: %v", err)
	}
	if svc.recovery.pending != nil {
		t.Fatal("retirement replay left the accepted outcome pending")
	}
	changed := prepared
	changed.BatchID = "batch:conflicting-retirement-replay"
	changed.BatchDigest, err = changed.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range []error{
		replay(owner, changed, targetKey),
		replay(owner, prepared, siblingKey),
		replay(otherDriver, prepared, targetKey),
	} {
		if v1.ErrorIdentifier(err) != v1.SequenceConflict {
			t.Fatalf("conflicting retirement replay error = %v", err)
		}
	}
	if svc.positionUnsafe() != position || assetSnap(t, svc, owner.spec.Asset).SnapshotID != after.SnapshotID {
		t.Fatal("retirement replay changed the member or cursor")
	}
	checkState(true)

	svc = openService(t, clock)
	openPlain(t, svc, "unit.declared", "asset:declared", "source:declared", "epoch:verify", "3")
	if err := svc.BindRecovery(store).Restore(ctx, store.Recovery()); err != nil {
		t.Fatal(err)
	}
	if got := assetSnap(t, svc, owner.spec.Asset); got.SnapshotID != after.SnapshotID {
		t.Fatal("journal replay changed the replacement snapshot")
	}
	checkState(true)
}

func textPointer(value string) *string { return &value }
