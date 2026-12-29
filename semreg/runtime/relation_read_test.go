package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

func relationReadSession(t *testing.T, svc *Service, name string, scope ...v1.AssetID) *Session {
	t.Helper()
	session, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: driver.InstanceKey("unit." + name), Asset: v1.AssetID("asset:" + name),
		Source: v1.SourceID("source:" + name), Epoch: v1.SourceEpochID("epoch:" + name),
		Generation: "1", Graph: true, Validators: []v1.PackValidator{thermal.New()}, Scope: driver.Filter{Assets: scope},
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func relationReadEnd() v1.RelationAbsenceKey {
	return v1.RelationAbsenceKey{
		Definition: v1.PackElement(v1.DefinitionRef{Pack: v1.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}, ID: "thermal.relation.detector_member", Version: "1.0.0"}),
		Resource:   "resource:detector", Side: v1.AbsenceTo,
	}
}

func TestRelationReadJoinsOneCommittedPosition(t *testing.T) {
	ctx := context.Background()
	svc := openService(t, newTestClock())
	left := relationReadSession(t, svc, "left")
	right := relationReadSession(t, svc, "right")
	end := relationReadEnd()
	origin := v1.OriginRef{Kind: v1.OriginOperator, OriginID: "origin:read", Evidence: []v1.EvidenceRef{testEvidence("origin")}}
	basis := []v1.EvidenceRef{testEvidence("assignment")}
	resource := func(id v1.ResourceID, kind v1.DefinitionID, class v1.AnchorClass) v1.Resource {
		slot := string(id)
		return v1.Resource{ResourceID: id, Kind: kind, State: v1.ResourceCurrent, Revision: "1", Origin: origin,
			Anchor: v1.ResourceAnchor{Class: class, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: basis}}
	}
	zone := resource("resource:zone", "resource.zone", v1.AnchorFunction)
	detector := resource(end.Resource, "resource.detector", v1.AnchorEquipment)
	relation := v1.RelationInstance{Definition: end.Definition, From: zone.ResourceID, To: detector.ResourceID,
		State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1"}
	absence := v1.RelationAbsence{Definition: end.Definition, Resource: end.Resource, Side: end.Side,
		State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1"}
	reader := right.Input().(driver.RelationSemanticInput)
	empty, err := reader.ReadRelations(ctx, driver.RelationQuery{Ends: []v1.RelationAbsenceKey{end}})
	if err != nil || empty.Cursor.Position != "0" || len(empty.Relations)+len(empty.Absences) != 0 {
		t.Fatalf("read before either first publication = %+v, %v", empty, err)
	}
	commit(t, left, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(left.spec, "left")}
		b.ResourceUpserts = []v1.Resource{zone}
		b.RelationUpserts = []v1.RelationInstance{relation}
	}, nil)
	commit(t, right, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(right.spec, "right")}
		b.ResourceUpserts = []v1.Resource{detector}
		b.AbsenceUpserts = []v1.RelationAbsence{absence}
	}, nil)
	from := v1.RelationAbsenceKey{Definition: end.Definition, Resource: zone.ResourceID, Side: v1.AbsenceFrom}
	query := driver.RelationQuery{Ends: []v1.RelationAbsenceKey{end, from}}
	baseline, err := reader.ReadRelations(ctx, query)
	if err != nil || baseline.Cursor.Position != "2" ||
		!reflect.DeepEqual(baseline.Relations, []driver.HeldRelation{{AssetID: left.spec.Asset, Relation: relation}}) ||
		!reflect.DeepEqual(baseline.Absences, []driver.HeldRelationAbsence{{AssetID: right.spec.Asset, Absence: absence}}) {
		t.Fatalf("committed records with both ends selected = %+v, %v", baseline, err)
	}

	for _, test := range []struct {
		name string
		edit func(*v1.RelationAbsenceKey)
	}{
		{"definition", func(end *v1.RelationAbsenceKey) { end.Definition.ID = "thermal.relation.fan_member" }},
		{"resource", func(end *v1.RelationAbsenceKey) { end.Resource = "resource:other" }},
		{"side", func(end *v1.RelationAbsenceKey) { end.Side = v1.AbsenceFrom }},
	} {
		t.Run(test.name, func(t *testing.T) {
			other := end
			test.edit(&other)
			got, err := reader.ReadRelations(ctx, driver.RelationQuery{Ends: []v1.RelationAbsenceKey{other}})
			if err != nil || got.Cursor != baseline.Cursor || len(got.Relations)+len(got.Absences) != 0 {
				t.Fatalf("a different end matched: %+v, %v", got, err)
			}
		})
	}

	const finalRevision = 12
	revisionBasis := func(revision v1.Uint64) []v1.EvidenceRef {
		if revision == "1" {
			return basis
		}
		return []v1.EvidenceRef{testEvidence("assignment " + string(revision))}
	}
	check := func(read driver.RelationRead, err error) {
		t.Helper()
		position, posErr := strconv.Atoi(string(read.Cursor.Position))
		if err != nil || posErr != nil || read.Cursor.Incarnation != baseline.Cursor.Incarnation ||
			position < 2 || position > 2*finalRevision || len(read.Relations) != 1 || len(read.Absences) != 1 {
			t.Errorf("concurrent read = %+v, %v", read, err)
			return
		}
		wantRelation, wantAbsence := relation, absence
		wantRelation.Revision = v1.Uint64(strconv.Itoa((position + 1) / 2))
		wantAbsence.Revision = v1.Uint64(strconv.Itoa(position / 2))
		wantRelation.Basis = revisionBasis(wantRelation.Revision)
		wantAbsence.Basis = revisionBasis(wantAbsence.Revision)
		if !reflect.DeepEqual(read.Relations[0], driver.HeldRelation{AssetID: left.spec.Asset, Relation: wantRelation}) ||
			!reflect.DeepEqual(read.Absences[0], driver.HeldRelationAbsence{AssetID: right.spec.Asset, Absence: wantAbsence}) {
			t.Errorf("position %d returned %+v", position, read)
			return
		}
		read.Relations[0].Relation.Basis[0].Kind = "evidence.edited"
		read.Relations[0].Relation.Origin.Evidence[0].Kind = "evidence.edited"
		read.Absences[0].Absence.Basis[0].Kind = "evidence.edited"
		read.Absences[0].Absence.Origin.Evidence[0].Kind = "evidence.edited"
	}
	readDone := make(chan struct{})
	stopRead := make(chan struct{})
	readerRunning := make(chan struct{})
	go func() {
		defer close(readDone)
		check(reader.ReadRelations(ctx, query))
		close(readerRunning)
		for {
			select {
			case <-stopRead:
				return
			default:
				check(reader.ReadRelations(ctx, query))
			}
		}
	}()
	defer func() {
		close(stopRead)
		<-readDone
	}()
	<-readerRunning
	for i := 2; i <= finalRevision; i++ {
		replacement, restatement := relation, absence
		replacement.Revision = v1.Uint64(strconv.Itoa(i))
		restatement.Revision = replacement.Revision
		replacement.Basis = revisionBasis(replacement.Revision)
		restatement.Basis = revisionBasis(restatement.Revision)
		commit(t, left, func(b *v1.PublicationBatch) { b.RelationUpserts = []v1.RelationInstance{replacement} }, nil)
		check(reader.ReadRelations(ctx, query))
		commit(t, right, func(b *v1.PublicationBatch) { b.AbsenceUpserts = []v1.RelationAbsence{restatement} }, nil)
		check(reader.ReadRelations(ctx, query))
	}
	if baseline.Relations[0].Relation.Revision != "1" || baseline.Absences[0].Absence.Revision != "1" {
		t.Fatal("later commits edited the baseline read")
	}
}

func TestRelationReadRejectsMissingCoverageAndInvalidEnds(t *testing.T) {
	ctx := context.Background()
	svc := openService(t, newTestClock())
	full := relationReadSession(t, svc, "local")
	restricted := relationReadSession(t, svc, "scoped", "asset:scoped")
	read := full.Input().(driver.RelationSemanticInput)
	end := relationReadEnd()
	query := driver.RelationQuery{Ends: []v1.RelationAbsenceKey{end}}
	reject := func(t *testing.T, reader driver.RelationSemanticInput, query driver.RelationQuery, id v1.ErrorID) {
		t.Helper()
		got, err := reader.ReadRelations(ctx, query)
		var typed *v1.Error
		if !errors.As(err, &typed) || typed.ID != id || !reflect.DeepEqual(got, driver.RelationRead{}) {
			t.Fatalf("read = %+v, %v, want %s and no result", got, err, id)
		}
	}
	reject(t, restricted.Input().(driver.RelationSemanticInput), query, v1.DanglingReference)
	reject(t, read, driver.RelationQuery{}, v1.BoundsExceeded)
	reject(t, read, driver.RelationQuery{Ends: []v1.RelationAbsenceKey{end, end}}, v1.DuplicateKey)
	for _, test := range []struct {
		name string
		edit func(*v1.RelationAbsenceKey)
		want v1.ErrorID
	}{
		{"pack ID", func(end *v1.RelationAbsenceKey) { end.Definition.Owner.Pack.ID = "helianthus.pack.other" }, v1.MembershipMissing},
		{"pack version", func(end *v1.RelationAbsenceKey) { end.Definition.Owner.Pack.Version = "2.0.0" }, v1.MembershipMissing},
		{"element version", func(end *v1.RelationAbsenceKey) { end.Definition.Version = "2.0.0" }, v1.MembershipMissing},
		{"owner arm", func(end *v1.RelationAbsenceKey) {
			end.Definition.Owner = v1.ElementOwner{Kind: v1.OwnerCore, Contract: v1.ContractKernelV1}
		}, v1.MembershipMissing},
		{"invalid side", func(end *v1.RelationAbsenceKey) { end.Side = "either" }, v1.InvalidEnum},
	} {
		t.Run(test.name, func(t *testing.T) {
			other := end
			test.edit(&other)
			reject(t, read, driver.RelationQuery{Ends: []v1.RelationAbsenceKey{other}}, test.want)
		})
	}
	many := driver.RelationQuery{Ends: make([]v1.RelationAbsenceKey, driver.MaxRelationReadEnds+1)}
	for i := range many.Ends {
		many.Ends[i] = end
		many.Ends[i].Resource = v1.ResourceID(fmt.Sprintf("resource:end%d", i))
	}
	reject(t, read, many, v1.BoundsExceeded)
	many.Ends = many.Ends[:driver.MaxRelationReadEnds]
	if got, err := read.ReadRelations(ctx, many); err != nil || got.Cursor.Validate() != nil {
		t.Fatalf("read at end bound = %+v, %v", got, err)
	}

	cancellable, cancel := context.WithCancel(ctx)
	midRead := &cancelRelationRead{Context: cancellable, cancel: cancel, checks: 3}
	defer cancel()
	if got, err := read.ReadRelations(midRead, query); !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, driver.RelationRead{}) {
		t.Fatalf("cancelled scan = %+v, %v", got, err)
	}
	svc.hide("asset:unrestored")
	reject(t, read, query, v1.RevisionConflict)
	full.Fence()
	reject(t, read, query, v1.StaleDriverGeneration)
}

func TestRelationReadRejectsFailedPublisherRecovery(t *testing.T) {
	for _, test := range []struct {
		name   string
		folded bool
		damage bool
		locked bool
	}{
		{name: "healthy restart"},
		{name: "start refused with read-only control state", locked: true},
		{name: "damaged journal with assignment in tail", damage: true},
		{name: "damaged journal with assignment in checkpoint", folded: true, damage: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, state := context.Background(), t.TempDir()
			host := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
			publisher := &hostPublisher{session: sessionOf(t, host, evidenceDriver), rt: host}
			end := relationReadEnd()
			origin := v1.OriginRef{Kind: v1.OriginOperator, OriginID: "origin:read", Evidence: []v1.EvidenceRef{testEvidence("origin")}}
			basis := []v1.EvidenceRef{testEvidence("assignment")}
			resource := func(id v1.ResourceID, kind v1.DefinitionID, class v1.AnchorClass) v1.Resource {
				slot := string(id)
				return v1.Resource{ResourceID: id, Kind: kind, State: v1.ResourceCurrent, Revision: "1", Origin: origin,
					Anchor: v1.ResourceAnchor{Class: class, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: basis}}
			}
			zone := resource("resource:zone", "resource.zone", v1.AnchorFunction)
			detector := resource(end.Resource, "resource.detector", v1.AnchorEquipment)
			assignment := v1.RelationInstance{Definition: end.Definition, From: zone.ResourceID, To: detector.ResourceID,
				State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1"}
			tx, err := publisher.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := tx.Stage(v1.PublicationBatch{AssetID: ownedHomeA, SourceID: publisher.session.spec.Source,
				ResourceUpserts: []v1.Resource{detector, zone}, RelationUpserts: []v1.RelationInstance{assignment}}); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if test.folded {
				for range recoveryTail {
					driverTurn(t, host)
				}
			}
			storeChanged(t, host, state, func(env *diskEnv) {
				entries, _ := readTail(*env)
				inTail := slices.ContainsFunc(entries, func(entry *tailEntry) bool {
					return len(entry.record.Batch.RelationUpserts) != 0
				})
				if inTail == test.folded {
					t.Fatalf("assignment in journal tail = %t, want %t", inTail, !test.folded)
				}
				if test.damage {
					withDriverTail(json.RawMessage(`"unreadable"`))(env)
				}
			})
			if test.locked {
				store, err := life.OpenFileStore(filepath.Join(state, "lifecycle"))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					store.Close()
					store.Release()
				})
				if !store.Exclusive() {
					t.Fatal("could not hold the lifecycle store lock")
				}
			}
			clock := &relationReadStartupClock{testClock: newTestClock()}
			restarted, err := OpenHost(ctx, life.Installation{
				Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: clock,
				Instances: []life.InstanceConfig{{Driver: binderKind, Instance: "binder.one", Enabled: true, Asset: ownedHomeA,
					Config: driver.Config{Instance: "binder.one", Enabled: true}}},
			}, evidenceOptions(), binderFactory{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = restarted.Close(ctx) })
			reader := restarted.Tree().SemanticInput(driver.Filter{})
			query := driver.RelationQuery{Ends: []v1.RelationAbsenceKey{end}}
			checkUnavailable := func(phase string) {
				t.Helper()
				got, err := reader.ReadRelations(ctx, query)
				if v1.ErrorIdentifier(err) != v1.RevisionConflict || !reflect.DeepEqual(got, driver.RelationRead{}) {
					t.Errorf("read %s = %+v, %v, want revision conflict and no result", phase, got, err)
				}
			}
			checkUnavailable("before Start")
			if test.locked {
				catalog, err := restarted.control.Catalog()
				if err != nil || !catalog.ReadOnly || restarted.control.Recovery() == nil {
					t.Fatalf("expected readable, locked recovery state, got read-only=%t, %v", catalog.ReadOnly, err)
				}
				var refused *life.Refusal
				if err := restarted.Start(ctx); !errors.As(err, &refused) || refused.Code != life.RefusalFailedPrecondition {
					t.Fatalf("Start with a read-only control store = %v", err)
				}
				checkUnavailable("after Start refused read-only control state")
				return
			}

			duringInstall := make(chan struct{}, 1)
			if test.damage {
				clock.onNow = func() {
					// The clock is also sampled while the commit lock is held.
					if !restarted.svc.mu.TryLock() {
						return
					}
					detached := restarted.svc.recovery == nil
					restarted.svc.mu.Unlock()
					if detached {
						checkUnavailable("during installation after failed recovery")
						select {
						case duringInstall <- struct{}{}:
						default:
						}
					}
				}
			}
			var damaged *life.RestoreError
			if err := restarted.Start(ctx); err != nil && !errors.As(err, &damaged) {
				t.Fatal(err)
			}
			if err := restarted.WaitInitial(ctx); err != nil {
				t.Fatal(err)
			}
			if failed := driverFailed(restarted); failed != test.damage {
				t.Fatalf("publisher recovery failed = %t, want %t", failed, test.damage)
			}
			if test.damage {
				select {
				case <-duringInstall:
				default:
					t.Fatal("did not read while recovery was detached during installation")
				}
				checkUnavailable("after failed recovery")
				return
			}
			got, err := reader.ReadRelations(ctx, query)
			want := []driver.HeldRelation{{AssetID: ownedHomeA, Relation: assignment}}
			if err != nil || got.Cursor.Validate() != nil || !reflect.DeepEqual(got.Relations, want) || len(got.Absences) != 0 {
				t.Fatalf("read after healthy recovery = %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

type relationReadStartupClock struct {
	*testClock
	onNow func()
}

func (c *relationReadStartupClock) Now() time.Time {
	if c.onNow != nil {
		c.onNow()
	}
	return c.testClock.Now()
}

type cancelRelationRead struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (c *cancelRelationRead) Err() error {
	c.checks--
	if c.checks == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRelationReadRejectsTruncationAtCombinedRecordBound(t *testing.T) {
	ctx := context.Background()
	svc := openService(t, newTestClock())
	session := relationReadSession(t, svc, "asset")
	commit(t, session, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "source")}
	}, nil)
	end := relationReadEnd()
	end.Side, end.Resource = v1.AbsenceFrom, "resource:zone"
	origin := v1.OriginRef{Kind: v1.OriginOperator, OriginID: "origin:read", Evidence: []v1.EvidenceRef{testEvidence("origin")}}
	basis := []v1.EvidenceRef{testEvidence("assignment")}
	// Exercise the read boundary with detached synthetic rows behind the
	// committed snapshot handle. Kernel admission is covered by the real
	// commits in the session and concurrent read tests.
	held := svc.held[session.spec.Asset]
	snapshot := held.rest
	snapshot.Relations = make([]v1.RelationInstance, driver.MaxRelationReadRecords)
	for i := range snapshot.Relations {
		snapshot.Relations[i] = v1.RelationInstance{
			Definition: end.Definition, From: end.Resource, To: v1.ResourceID(fmt.Sprintf("resource:detector:%05d", i)),
			State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1",
		}
	}
	svc.held[session.spec.Asset] = holdSnapshot(snapshot, nil)
	reader := session.Input().(driver.RelationSemanticInput)
	query := driver.RelationQuery{Ends: []v1.RelationAbsenceKey{end}}
	got, err := reader.ReadRelations(ctx, query)
	if err != nil || len(got.Relations) != driver.MaxRelationReadRecords || len(got.Absences) != 0 {
		t.Fatalf("at record bound: got %d relations and %d absences, %v", len(got.Relations), len(got.Absences), err)
	}
	snapshot.RelationAbsences = []v1.RelationAbsence{{
		Definition: end.Definition, Resource: "resource:unassigned", Side: v1.AbsenceTo,
		State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1",
	}}
	svc.held[session.spec.Asset] = holdSnapshot(snapshot, nil)
	got, err = reader.ReadRelations(ctx, query)
	if err != nil || len(got.Relations) != driver.MaxRelationReadRecords || len(got.Absences) != 0 {
		t.Fatalf("unmatched absence used result capacity: %d relations and %d absences, %v", len(got.Relations), len(got.Absences), err)
	}
	query.Ends = append(query.Ends, v1.RelationAbsenceKey{Definition: end.Definition, Resource: "resource:unassigned", Side: v1.AbsenceTo})
	got, err = reader.ReadRelations(ctx, query)
	if v1.ErrorIdentifier(err) != v1.BoundsExceeded || !reflect.DeepEqual(got, driver.RelationRead{}) {
		t.Fatalf("overflow returned cursor %+v, %d relations, %d absences, %v", got.Cursor, len(got.Relations), len(got.Absences), err)
	}
}
