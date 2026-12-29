package runtime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// withdrawalHost runs two managed drivers on one asset, which a granted host
// source may publish to as well. The first driver publishes a gate-rule
// relation when it starts, the second nothing.
type withdrawalHost struct {
	*testing.T
	rt          *Runtime
	state       string
	service     driver.Session
	driver      driver.Publisher
	peer        driver.Publisher
	peerSession *Session
	key         v1.RelationKey
}

// withdrawalFactory gives the drivers different publications at start and keeps
// the session that the host opened for each.
type withdrawalFactory struct {
	binderFactory
	silent   bool
	sessions *withdrawalSessions
}

type withdrawalInstance struct {
	*binderInstance
	key      driver.InstanceKey
	sessions *withdrawalSessions
}

// withdrawalSessions takes the sessions of instances that start side by side.
type withdrawalSessions struct {
	mu sync.Mutex
	of map[driver.InstanceKey]driver.Session
}

func (f withdrawalFactory) Construct(ctx context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	bind := f.binderFactory
	bind.relation = true
	if f.silent || plan.Instance != "binder.one" {
		bind.links = &linkPlan{silent: true}
	}
	instance, err := bind.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	return withdrawalInstance{binderInstance: instance.(*binderInstance), key: plan.Instance, sessions: f.sessions}, nil
}

func (i withdrawalInstance) Start(ctx context.Context, s driver.Session) error {
	i.sessions.mu.Lock()
	i.sessions.of[i.key] = s
	i.sessions.mu.Unlock()
	return i.binderInstance.Start(ctx, s)
}

func openWithdrawalHost(t *testing.T) *withdrawalHost {
	t.Helper()
	h := reopenWithdrawalHost(t, t.TempDir(), false)
	// The peer's first publication declares its source.
	h.must(publishThrough(h.peer, ownedVehicle(ownedHomeA, "source:stamped", "vehicle.peer")))
	relation := h.snapshot().Relations[0]
	if relation.BasisClass != v1.RelationGateRule {
		t.Fatalf("the driver started with %+v", relation)
	}
	h.key = v1.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To}
	return h
}

func reopenWithdrawalHost(t *testing.T, state string, silent bool) *withdrawalHost {
	t.Helper()
	ctx := context.Background()
	one, two := life.Ref{Driver: binderKind, Instance: "binder.one"}, life.Ref{Driver: binderKind, Instance: "binder.two"}
	var instances []life.InstanceConfig
	for _, ref := range []life.Ref{one, two} {
		instances = append(instances, life.InstanceConfig{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Asset: ownedHomeA,
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true}})
	}
	sessions := &withdrawalSessions{of: map[driver.InstanceKey]driver.Session{}}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: newTestClock(), Instances: instances,
	}, ownedOptions(), withdrawalFactory{silent: silent, sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	h := &withdrawalHost{T: t, rt: rt, state: state, service: sessions.of[one.Instance], peerSession: sessionOf(t, rt, two)}
	h.driver, h.peer = h.service.Publisher(), sessions.of[two.Instance].Publisher()
	return h
}

func (h *withdrawalHost) snapshot() v1.Snapshot {
	h.Helper()
	snapshot, err := cloneValue(assetSnap(h.T, h.rt.svc, ownedHomeA))
	if err != nil {
		h.Fatal(err)
	}
	return snapshot
}

func (h *withdrawalHost) relation() *v1.RelationInstance {
	h.Helper()
	for _, relation := range h.snapshot().Relations {
		if relationRecord(v1.RelationKey{Definition: relation.Definition, From: relation.From, To: relation.To}) == relationRecord(h.key) {
			return &relation
		}
	}
	return nil
}

// withdrawal is the driver's batch, prepared at the current revision. It also
// carries a new resource, which shows whether any part of the batch applied.
func (h *withdrawalHost) withdrawal() v1.PublicationBatch {
	h.Helper()
	batch, err := h.service.Prepare(func(b *v1.PublicationBatch) {
		b.RelationWithdrawals = []v1.RelationKey{h.key}
		b.ResourceUpserts = ownedVehicle(ownedHomeA, "", "vehicle.with-withdrawal").ResourceUpserts
	})
	if err != nil {
		h.Fatal(err)
	}
	return batch
}

func publishThrough(publisher driver.Publisher, batch v1.PublicationBatch) error {
	ctx := context.Background()
	tx, err := publisher.Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func (h *withdrawalHost) must(err error) {
	h.Helper()
	if err != nil {
		h.Fatal(err)
	}
}

// operatorRelation is an operator assignment at the driver's key.
func (h *withdrawalHost) operatorRelation(label, revision string) v1.RelationInstance {
	evidence := []v1.EvidenceRef{testEvidence(label)}
	return v1.RelationInstance{
		Definition: h.key.Definition, From: h.key.From, To: h.key.To, State: v1.LinkQualified,
		BasisClass: v1.RelationConfiguration, Basis: evidence, Revision: v1.Uint64(revision),
		Origin: v1.OriginRef{OriginID: v1.OriginID("origin:operator:" + label), Kind: v1.OriginOperator, Evidence: evidence},
	}
}

func (h *withdrawalHost) publishRelation(publisher driver.Publisher, relation v1.RelationInstance) {
	h.Helper()
	h.must(publishThrough(publisher, v1.PublicationBatch{RelationUpserts: []v1.RelationInstance{relation}}))
}

// withdrawOwn removes the driver's relation, so another publisher can take the
// key: the kernel lets no other source replace a current gate-rule relation.
func (h *withdrawalHost) withdrawOwn() {
	h.Helper()
	h.must(publishThrough(h.driver, v1.PublicationBatch{RelationWithdrawals: []v1.RelationKey{h.key}}))
}

// requireKept checks that the refused withdrawal left the whole snapshot as it
// was, with the operator relation and its provenance.
func (h *withdrawalHost) requireKept(before v1.Snapshot, want v1.RelationInstance) {
	h.Helper()
	if after := h.snapshot(); !reflect.DeepEqual(before, after) {
		h.Fatalf("the refused withdrawal changed the snapshot:\n%+v\n%+v", before, after)
	}
	if got := h.relation(); got == nil || !reflect.DeepEqual(*got, want) {
		h.Fatalf("relation = %+v, want %+v", got, want)
	}
	view, err := h.rt.svc.CaptureView(context.Background(), driver.Filter{Assets: []v1.AssetID{ownedHomeA}})
	if err != nil {
		h.Fatal(err)
	}
	if edge, found := view.Cut.Relation(h.key); !found || edge.AssetID != ownedHomeA || edge.State != want.State {
		h.Fatalf("graph relation = %+v, found %t, want state %s on %s", edge, found, want.State, ownedHomeA)
	}
}

// requireWithdrawn checks that the whole batch of the withdrawal applied.
func (h *withdrawalHost) requireWithdrawn() {
	h.Helper()
	if got := h.relation(); got != nil {
		h.Fatalf("the relation stayed: %+v", got)
	}
	if !slices.ContainsFunc(h.snapshot().Resources, func(r v1.Resource) bool { return r.ResourceID == "vehicle.with-withdrawal" }) {
		h.Fatal("the resource of the withdrawal batch is missing")
	}
}

func TestCompetingRelationSurvivesAnOlderWithdrawal(t *testing.T) {
	ctx := context.Background()
	for _, source := range []string{"gate rule", "operator"} {
		for _, publisher := range []string{"managed peer", "granted source"} {
			if source == "operator" && publisher == "granted source" {
				// A grant never replaces the record of another owner in place.
				continue
			}
			for _, moment := range []string{"before stage", "between stage and commit"} {
				t.Run(source+"/"+publisher+"/"+moment, func(t *testing.T) {
					h := openWithdrawalHost(t)
					revision := "1"
					stale := h.withdrawal()
					h.withdrawOwn()
					if source == "operator" {
						h.publishRelation(h.driver, h.operatorRelation("first", "1"))
						stale, revision = h.withdrawal(), "2"
					}
					want := h.operatorRelation("replacement", revision)
					replace := func() { h.publishRelation(h.peer, want) }
					if publisher == "granted source" {
						owned := openOwned(t, h.rt, ownedSource)
						replace = func() {
							batch := ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned")
							batch.RelationUpserts = []v1.RelationInstance{want}
							h.must(owned.Publish(ctx, batch))
						}
					}
					if moment == "before stage" {
						replace()
					}
					before := h.snapshot()
					tx, err := h.driver.Begin(ctx)
					h.must(err)
					err = tx.Stage(stale)
					if moment != "before stage" {
						h.must(err)
						replace()
						before = h.snapshot()
						err = tx.Commit(ctx)
					}
					conflict := v1.RevisionConflict
					if publisher == "granted source" && moment != "before stage" {
						// The owner check of the grant comes before the revision.
						conflict = v1.DuplicateIdentity
					}
					requireIdent(t, err, conflict)
					h.must(tx.Abort(ctx))
					h.requireKept(before, want)

					// The refused batch stays refused, and the driver goes on.
					requireIdent(t, publishThrough(h.driver, stale), v1.RevisionConflict)
					h.requireKept(before, want)
					var later v1.PublicationBatch
					addVehicle("vehicle.later")(&later)
					h.must(publishThrough(h.driver, later))
					// A withdrawal prepared from the operator relation follows the
					// existing authority: a grant's record stays with its owner.
					err = publishThrough(h.driver, h.withdrawal())
					if publisher == "granted source" {
						requireIdent(t, err, v1.DuplicateIdentity)
						return
					}
					h.must(err)
					h.requireWithdrawn()
				})
			}
		}
	}
}

func TestCurrentGateRuleIsNotReplacedByAnotherPublisher(t *testing.T) {
	h := openWithdrawalHost(t)
	before := h.snapshot()
	batch := v1.PublicationBatch{RelationUpserts: []v1.RelationInstance{h.operatorRelation("replacement", "2")}}
	requireIdent(t, publishThrough(h.peer, batch), v1.InvalidValue)
	owned := ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned")
	owned.RelationUpserts = batch.RelationUpserts
	requireIdent(t, openOwned(t, h.rt, ownedSource).Publish(context.Background(), owned), v1.DuplicateIdentity)
	if after := h.snapshot(); !reflect.DeepEqual(before, after) {
		t.Fatal("a refused replacement changed the snapshot")
	}
}

// The peer applies inside the driver's commit, where recovery holds the
// sequence lock, so it applies to the service as the stored commit would.
func (h *withdrawalHost) peerDuringCommit(steps ...func(*v1.PublicationBatch)) *int {
	attempts := 0
	h.rt.recovery.beforeApply = func() {
		attempts++
		if attempts > len(steps) {
			return
		}
		batch, err := h.peerSession.Prepare(steps[attempts-1])
		if err == nil {
			err = h.rt.svc.apply(context.Background(), h.peerSession, stagedCommit{batch: batch}, livePublication)
		}
		if err != nil {
			h.Errorf("peer commit %d: %v", attempts, err)
		}
	}
	h.Cleanup(func() { h.rt.recovery.beforeApply = nil })
	return &attempts
}

func addVehicle(name string) func(*v1.PublicationBatch) {
	return func(b *v1.PublicationBatch) {
		b.ResourceUpserts = ownedVehicle(ownedHomeA, "", name).ResourceUpserts
	}
}

func TestWithdrawalRetriesUntilItsRelationIsReplaced(t *testing.T) {
	h := openWithdrawalHost(t)
	h.withdrawOwn()
	h.publishRelation(h.driver, h.operatorRelation("first", "1"))
	want := h.operatorRelation("replacement", "2")
	var before v1.Snapshot
	attempts := h.peerDuringCommit(addVehicle("vehicle.n1"), addVehicle("vehicle.n2"),
		func(b *v1.PublicationBatch) { b.RelationUpserts = []v1.RelationInstance{want} })
	hook := h.rt.recovery.beforeApply
	h.rt.recovery.beforeApply = func() { hook(); before = h.snapshot() }
	requireIdent(t, publishThrough(h.driver, h.withdrawal()), v1.RevisionConflict)
	if *attempts != 3 {
		t.Fatalf("%d attempts, want two retries and the refusal", *attempts)
	}
	h.requireKept(before, want)
	h.rt.recovery.beforeApply = nil
	h.must(publishThrough(h.driver, h.withdrawal()))
	h.requireWithdrawn()
}

func TestWithdrawalOfAnUnchangedRelationFollowsTheRevision(t *testing.T) {
	ctx := context.Background()
	// A second zone with the same detector puts both relations in conflict.
	contend := func(h *withdrawalHost) func(*v1.PublicationBatch) {
		other := h.operatorRelation("other", "1")
		other.From = "resource:zone:other"
		return func(b *v1.PublicationBatch) {
			for _, resource := range h.snapshot().Resources {
				if resource.ResourceID == h.key.From {
					slot := string(other.From)
					resource.ResourceID, resource.Anchor.Slot, resource.Revision = other.From, &slot, "1"
					b.ResourceUpserts = []v1.Resource{resource}
				}
			}
			b.RelationUpserts = []v1.RelationInstance{other}
		}
	}
	for _, basis := range []v1.RelationBasis{v1.RelationGateRule, v1.RelationConfiguration} {
		for _, change := range []string{"resource", "derived conflict"} {
			t.Run(string(basis)+"/"+change, func(t *testing.T) {
				h := openWithdrawalHost(t)
				if basis == v1.RelationConfiguration {
					h.withdrawOwn()
					h.publishRelation(h.driver, h.operatorRelation("first", "1"))
				}
				advance := func(name string) func(*v1.PublicationBatch) { return addVehicle(name) }
				if change == "derived conflict" {
					advance = func(string) func(*v1.PublicationBatch) { return contend(h) }
				}
				prepared := h.withdrawal()
				var b v1.PublicationBatch
				advance("vehicle.m1")(&b)
				h.must(publishThrough(h.peer, b))
				if got := h.relation(); change == "derived conflict" && got.State != v1.LinkConflict {
					t.Fatalf("no derived conflict: %+v", got)
				}
				tx, err := h.driver.Begin(ctx)
				h.must(err)
				h.must(tx.Stage(prepared))
				h.must(publishThrough(h.peer, ownedVehicle(ownedHomeA, "", "vehicle.m2")))
				attempts := h.peerDuringCommit(func(*v1.PublicationBatch) {}, addVehicle("vehicle.m3"))
				h.must(tx.Commit(ctx))
				if *attempts != 3 {
					t.Fatalf("%d attempts, want 3", *attempts)
				}
				h.requireWithdrawn()
			})
		}
	}
}

func TestWithdrawalAfterItsOwnRelationChanged(t *testing.T) {
	h := openWithdrawalHost(t)
	gateRule := *h.relation()
	stale := h.withdrawal()
	// The driver states new evidence for the same relation. The stamping gives
	// the origin the identifiers of the session again.
	binding := v1.NativeBindingID("binding:b")
	gateRule.Origin.BindingID, gateRule.Revision = &binding, "2"
	gateRule.Basis = []v1.EvidenceRef{testEvidence("changed rule")}
	h.publishRelation(h.driver, gateRule)
	before := h.snapshot()
	requireIdent(t, publishThrough(h.driver, stale), v1.RevisionConflict)
	h.requireKept(before, *h.relation())
	h.must(publishThrough(h.driver, h.withdrawal()))
	h.requireWithdrawn()
}

// The same operator relation withdrawn and stated again is a new statement.
func TestWithdrawalAfterItsRelationWasStatedAgain(t *testing.T) {
	h := openWithdrawalHost(t)
	h.withdrawOwn()
	want := h.operatorRelation("same", "1")
	h.publishRelation(h.driver, want)
	stale := h.withdrawal()
	h.must(publishThrough(h.peer, v1.PublicationBatch{RelationWithdrawals: []v1.RelationKey{h.key}, ExpectedSemanticRevision: h.snapshot().Revisions.Semantic}))
	h.publishRelation(h.peer, want)
	before := h.snapshot()
	requireIdent(t, publishThrough(h.driver, stale), v1.RevisionConflict)
	h.requireKept(before, want)
}

func TestWithdrawalWithoutAnEstablishedRevision(t *testing.T) {
	t.Run("no revision", func(t *testing.T) {
		h := openWithdrawalHost(t)
		h.withdrawOwn() // its batch names no revision, and the relation is the driver's
		want := h.operatorRelation("replacement", "1")
		h.publishRelation(h.peer, want)
		before := h.snapshot()
		requireIdent(t, publishThrough(h.driver, v1.PublicationBatch{RelationWithdrawals: []v1.RelationKey{h.key}}), v1.RevisionConflict)
		h.requireKept(before, want)
	})
	t.Run("foreign gate rule", func(t *testing.T) {
		h := openWithdrawalHost(t)
		before := h.snapshot()
		requireIdent(t, publishThrough(h.peer, v1.PublicationBatch{RelationWithdrawals: []v1.RelationKey{h.key}}), v1.InvalidValue)
		h.requireKept(before, before.Relations[0])
	})
	t.Run("revision older than the history", func(t *testing.T) {
		h := openWithdrawalHost(t)
		h.rt.svc.mu.Lock()
		h.rt.svc.historyBudget = 2
		h.rt.svc.mu.Unlock()
		gateRule, stale := *h.relation(), h.withdrawal()
		for i := range 3 {
			h.must(publishThrough(h.peer, ownedVehicle(ownedHomeA, "", fmt.Sprint("vehicle.h", i))))
		}
		before := h.snapshot()
		requireIdent(t, publishThrough(h.driver, stale), v1.RevisionConflict)
		h.requireKept(before, gateRule)
		h.must(publishThrough(h.driver, h.withdrawal()))
		h.requireWithdrawn()
	})
	t.Run("relation not current", func(t *testing.T) {
		h := openWithdrawalHost(t)
		stale := h.withdrawal()
		h.withdrawOwn()
		requireIdent(t, publishThrough(h.driver, stale), v1.DanglingReference)
	})
}

func TestCancelledWithdrawalCanBeRepeated(t *testing.T) {
	h := openWithdrawalHost(t)
	gateRule, prepared := *h.relation(), h.withdrawal()
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := h.driver.Begin(ctx)
	h.must(err)
	h.must(tx.Stage(prepared))
	var before v1.Snapshot
	h.peerDuringCommit(addVehicle("vehicle.n1"))
	hook := h.rt.recovery.beforeApply
	h.rt.recovery.beforeApply = func() { hook(); before = h.snapshot(); cancel() }
	if err := tx.Commit(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled commit returned %v", err)
	}
	h.requireKept(before, gateRule)
	h.rt.recovery.beforeApply = nil
	h.must(tx.Abort(context.Background()))
	h.must(publishThrough(h.driver, prepared))
	h.requireWithdrawn()
}

func TestRestartKeepsTheReplacementAndItsWithdrawal(t *testing.T) {
	ctx := context.Background()
	h := openWithdrawalHost(t)
	stale := h.withdrawal()
	h.withdrawOwn()
	want := h.operatorRelation("replacement", "1")
	h.publishRelation(h.peer, want)
	requireIdent(t, publishThrough(h.driver, stale), v1.RevisionConflict)
	h.must(h.rt.Close(ctx))

	key := h.key
	h = reopenWithdrawalHost(t, h.state, true)
	h.key = key
	h.requireKept(h.snapshot(), want)
	// The host has the restored state in its history, so a publication of the
	// peer does not make the driver's withdrawal of it a conflict.
	prepared := h.withdrawal()
	prepared.SourceUpserts = ownedVehicle(ownedHomeA, "source:stamped", "").SourceUpserts
	h.must(publishThrough(h.peer, ownedVehicle(ownedHomeA, "source:stamped", "vehicle.restarted")))
	h.must(publishThrough(h.driver, prepared))
	h.requireWithdrawn()
}

// The replacement commits before, during or after the withdrawal. In each order
// the operator relation is the one that stays.
func TestConcurrentReplacementAlwaysStays(t *testing.T) {
	h := openWithdrawalHost(t)
	h.withdrawOwn()
	refused := 0
	for round := range 8 {
		h.publishRelation(h.driver, h.operatorRelation(fmt.Sprint("first", round), "1"))
		prepared := h.withdrawal()
		prepared.ResourceUpserts = nil
		want := h.operatorRelation(fmt.Sprint("replacement", round), "2")
		start, done := make(chan struct{}), make(chan error, 1)
		go func() {
			<-start
			err := publishThrough(h.peer, ownedVehicle(ownedHomeA, "", fmt.Sprint("vehicle.c", round)))
			if err == nil {
				err = publishThrough(h.peer, v1.PublicationBatch{RelationUpserts: []v1.RelationInstance{want}})
			}
			done <- err
		}()
		close(start)
		if err := publishThrough(h.driver, prepared); err != nil {
			requireIdent(t, err, v1.RevisionConflict)
			refused++
		}
		h.must(<-done)
		if got := h.relation(); got == nil || !reflect.DeepEqual(*got, want) {
			t.Fatalf("round %d: relation = %+v, want %+v", round, got, want)
		}
		h.must(publishThrough(h.peer, v1.PublicationBatch{RelationWithdrawals: []v1.RelationKey{h.key}, ExpectedSemanticRevision: h.snapshot().Revisions.Semantic}))
	}
	t.Logf("%d of 8 withdrawals were refused", refused)
}

func TestPublishedRelationNamesOneRecord(t *testing.T) {
	pack := v1.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	source, epoch, binding := v1.SourceID("source:a"), v1.SourceEpochID("epoch:a"), v1.NativeBindingID("binding:a")
	base := v1.RelationInstance{
		Definition: v1.PackElement(v1.DefinitionRef{Pack: pack, ID: "thermal.relation.detector_member", Version: "1.0.0"}),
		From:       "resource:from", To: "resource:to", State: v1.LinkQualified, BasisClass: v1.RelationGateRule,
		Basis: []v1.EvidenceRef{testEvidence("basis")}, Revision: "1",
		Origin: v1.OriginRef{OriginID: "origin:a", Kind: v1.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch,
			BindingID: &binding, Evidence: []v1.EvidenceRef{testEvidence("origin")}},
	}
	key := v1.RelationKey{Definition: base.Definition, From: base.From, To: base.To}
	read := func(relations ...v1.RelationInstance) (v1.RelationInstance, bool) {
		return publishedRelation(&heldSnapshot{rest: v1.Snapshot{Relations: relations}}, key)
	}
	want, _ := read(base)
	for name, edit := range map[string]func(*v1.RelationInstance){
		"definition owner kind":   func(r *v1.RelationInstance) { r.Definition.Owner.Kind = v1.OwnerCore },
		"definition owner pack":   func(r *v1.RelationInstance) { r.Definition.Owner.Pack.ID = "helianthus.pack.pv" },
		"definition pack version": func(r *v1.RelationInstance) { r.Definition.Owner.Pack.Version = "2.0.0" },
		"definition contract":     func(r *v1.RelationInstance) { r.Definition.Owner.Contract = "helianthus.other/v1" },
		"definition repository":   func(r *v1.RelationInstance) { r.Definition.Owner.Repository = "other" },
		"definition ID":           func(r *v1.RelationInstance) { r.Definition.ID = "thermal.relation.other" },
		"definition version":      func(r *v1.RelationInstance) { r.Definition.Version = "2.0.0" },
		"from":                    func(r *v1.RelationInstance) { r.From = "resource:other" },
		"to":                      func(r *v1.RelationInstance) { r.To = "resource:other" },
	} {
		t.Run("key/"+name, func(t *testing.T) {
			other := base
			other.Basis = []v1.EvidenceRef{testEvidence("other relation")}
			edit(&other)
			if got, ok := read(other, base); !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("read %+v, %v", got, ok)
			}
			if _, ok := read(other); ok {
				t.Fatal("another key was read as the relation")
			}
		})
	}
	otherSource, otherEpoch, otherBinding := v1.SourceID("source:b"), v1.SourceEpochID("epoch:b"), v1.NativeBindingID("binding:b")
	for name, edit := range map[string]func(*v1.RelationInstance){
		"state":           func(r *v1.RelationInstance) { r.State = v1.LinkCandidate },
		"basis class":     func(r *v1.RelationInstance) { r.BasisClass = v1.RelationConfiguration },
		"basis":           func(r *v1.RelationInstance) { r.Basis = []v1.EvidenceRef{testEvidence("other basis")} },
		"origin ID":       func(r *v1.RelationInstance) { r.Origin.OriginID = "origin:b" },
		"origin kind":     func(r *v1.RelationInstance) { r.Origin.Kind = v1.OriginOperator },
		"origin source":   func(r *v1.RelationInstance) { r.Origin.SourceID = &otherSource },
		"origin epoch":    func(r *v1.RelationInstance) { r.Origin.SourceEpochID = &otherEpoch },
		"origin binding":  func(r *v1.RelationInstance) { r.Origin.BindingID = &otherBinding },
		"origin evidence": func(r *v1.RelationInstance) { r.Origin.Evidence = []v1.EvidenceRef{testEvidence("other origin")} },
	} {
		t.Run("record/"+name, func(t *testing.T) {
			changed := base
			edit(&changed)
			if got, ok := read(changed); !ok || reflect.DeepEqual(got, want) {
				t.Fatalf("a replaced relation reads as the same one: %+v, %v", got, ok)
			}
		})
	}
	derived := base
	derived.State, derived.Revision = v1.LinkConflict, "2"
	if got, ok := read(derived); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("a derived conflict reads as a replacement: %+v, %v", got, ok)
	}
}
