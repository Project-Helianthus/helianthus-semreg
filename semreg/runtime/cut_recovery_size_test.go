package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

// keptBinders is binderFactory with each instance's own start batch, which the
// tests publish again with another value.
type keptBinders struct {
	binderFactory
	mu      *sync.Mutex
	batches map[driver.InstanceKey]*v1.PublicationBatch
}

func newKeptBinders(factory binderFactory) keptBinders {
	return keptBinders{binderFactory: factory, mu: &sync.Mutex{}, batches: map[driver.InstanceKey]*v1.PublicationBatch{}}
}

func (f keptBinders) Construct(ctx context.Context, plan driver.InstancePlan) (driver.Instance, error) {
	instance, err := f.binderFactory.Construct(ctx, plan)
	if err != nil {
		return nil, err
	}
	batch := &v1.PublicationBatch{}
	instance.(*binderInstance).record = batch
	f.mu.Lock()
	f.batches[plan.Instance] = batch
	f.mu.Unlock()
	return instance, nil
}

// entryLog keeps every accepted entry any recovery file has held, under its
// instance: what a file that is never shortened holds.
type entryLog struct {
	mu     sync.Mutex
	seen   map[string]bool
	owners map[life.InstanceID][]json.RawMessage
}

func newEntryLog() *entryLog {
	return &entryLog{seen: map[string]bool{}, owners: map[life.InstanceID][]json.RawMessage{}}
}

type loggingStore struct {
	life.Store
	log *entryLog
}

func (s loggingStore) CommitRecovery(ctx context.Context, material *life.RecoveryMaterial) error {
	if err := s.Store.CommitRecovery(ctx, material); err != nil {
		return err
	}
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	for _, owner := range decodeEnv(material.Payload).Owners {
		var raws []json.RawMessage
		if err := json.Unmarshal(owner.Records, &raws); err != nil {
			return err
		}
		for _, raw := range raws {
			var record journalRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				return err
			}
			if record.Outcome == "accepted" && record.Applied && !s.log.seen[string(raw)] {
				s.log.seen[string(raw)] = true
				s.log.owners[owner.Instance] = append(s.log.owners[owner.Instance], raw)
			}
		}
	}
	return nil
}

func (l *entryLog) records(t *testing.T) []journalRecord {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []journalRecord
	for _, raws := range l.owners {
		for _, raw := range raws {
			var record journalRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			out = append(out, record)
		}
	}
	return out
}

// everyEntry is kept with no state and every logged entry, so a restore of it
// replays all of them.
func (l *entryLog) everyEntry(t *testing.T, kept []byte) ([]byte, []life.InstanceID) {
	t.Helper()
	env := decodeEnv(kept)
	env.State, env.Owners = nil, nil
	l.mu.Lock()
	defer l.mu.Unlock()
	var ids []life.InstanceID
	for _, id := range sortedKeys(l.owners) {
		raw, err := json.Marshal(l.owners[id])
		if err != nil {
			t.Fatal(err)
		}
		env.Owners = append(env.Owners, ownerBlob{Instance: id, Records: raw})
		ids = append(ids, id)
	}
	payload, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return payload, ids
}

// without is a log that leaves out the entries an instance made on an asset.
func (l *entryLog) without(t *testing.T, owner life.InstanceID, asset v1.AssetID) *entryLog {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	out := newEntryLog()
	for id, raws := range l.owners {
		for _, raw := range raws {
			var record journalRecord
			if err := json.Unmarshal(raw, &record); err != nil {
				t.Fatal(err)
			}
			if id != owner || record.Asset != asset {
				out.owners[id] = append(out.owners[id], raw)
			}
		}
	}
	return out
}

// unshortened replaces the recovery payload of the copied state directory with
// one that holds every entry.
func (l *entryLog) unshortened(t *testing.T, dir string) {
	t.Helper()
	store, err := life.OpenFileStore(filepath.Join(dir, "lifecycle"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		store.Close()
		store.Release()
	}()
	payload, ids := l.everyEntry(t, store.Recovery().Payload)
	if err := store.CommitRecovery(context.Background(), &life.RecoveryMaterial{DriverIDs: ids, Payload: payload}); err != nil {
		t.Fatal(err)
	}
}

type keptHost struct {
	rt      *Runtime
	factory keptBinders
}

// openKept opens a host of one instance per name, on the asset given for it,
// and does not start it. log, when set, keeps every accepted entry.
//
// The first publication of a host whose file holds every entry folds all of them,
// which under the race detector can outlast the default budget of a start. A
// start that runs out of budget publishes nothing, so the budget is a long one.
func openKept(t *testing.T, dir string, clock *testClock, log *entryLog, factory binderFactory, assets map[string]v1.AssetID) keptHost {
	t.Helper()
	ctx := context.Background()
	var instances []life.InstanceConfig
	for _, name := range sortedKeys(assets) {
		instances = append(instances, life.InstanceConfig{Driver: binderKind, Instance: driver.InstanceKey(name), Enabled: true,
			Config: driver.Config{Instance: name, Enabled: true}, Asset: assets[name]})
	}
	binders := newKeptBinders(factory)
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.test", Bridge: "bridge.test", StateDir: dir, Clock: clock, Instances: instances,
	}, HostOptions{StartupBudget: 10 * time.Minute}, binders)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	if log != nil {
		rt.recovery.store = loggingStore{Store: rt.recovery.store, log: log}
	}
	return keptHost{rt: rt, factory: binders}
}

func (h keptHost) start(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := h.rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
}

// writer publishes new values of one instance's fact through a host session.
type writer struct {
	host     keptHost
	name     string
	session  *hostSession
	template v1.PublicationBatch
	// turn is the revision of the fact published last. The start published 1.
	turn int
}

func (h keptHost) writer(t *testing.T, name string) *writer {
	t.Helper()
	ref := life.Ref{Driver: binderKind, Instance: driver.InstanceKey(name)}
	status, err := h.rt.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	session, err := h.rt.pub.OpenSession(context.Background(), life.LifecycleCorrelation{InstanceID: ref.ID(), Epoch: status.Epoch, Generation: status.Generation})
	if err != nil {
		t.Fatal(err)
	}
	h.factory.mu.Lock()
	defer h.factory.mu.Unlock()
	return &writer{host: h, name: name, session: session.(*hostSession), template: *h.factory.batches[driver.InstanceKey(name)], turn: 1}
}

// valueOf is the coefficient, in hundredths of a kelvin, of turn n.
func valueOf(n int) string { return strconv.Itoa(28001 + 10*(n%97)) }

// publish commits the next revision and value of the fact. stage, when set,
// adds to the transaction.
func (w *writer) publish(t *testing.T, stage func(tx driver.PublicationTransaction, batch v1.PublicationBatch)) {
	t.Helper()
	ctx := context.Background()
	raw, err := json.Marshal(w.template)
	if err != nil {
		t.Fatal(err)
	}
	var batch v1.PublicationBatch
	if err := json.Unmarshal(raw, &batch); err != nil {
		t.Fatal(err)
	}
	w.turn++
	fact := &batch.FactUpserts[0]
	fact.Revision = v1.Uint64(strconv.Itoa(w.turn))
	fact.Value.Quantity.Number.Coefficient = valueOf(w.turn)
	tx, err := w.session.Publisher().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Stage(batch); err != nil {
		t.Fatal(err)
	}
	if stage != nil {
		stage(tx, batch)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s publication %d: %v", w.name, w.turn, err)
	}
}

// withRoutesAndClaims stages what a publication can carry beside its batch: a
// declared source with its sample, a setting route, a link claim and a serial.
func (w *writer) withRoutesAndClaims(t *testing.T) func(driver.PublicationTransaction, v1.PublicationBatch) {
	t.Helper()
	return func(tx driver.PublicationTransaction, batch v1.PublicationBatch) {
		root := w.session.native.(interface{ Root() driver.NodeRef }).Root()
		member, err := w.host.rt.svc.ledger.ManagedNode(root.Bridge, driver.NodeKey{
			Installation: "installation.test", Driver: binderKind, Instance: driver.InstanceKey(w.name),
			Kind: "resource.equipment", Anchor: driver.AnchorKey{Slot: "kept." + w.name},
		}, w.host.rt.writeCheckpoint)
		if err != nil {
			t.Fatal(err)
		}
		fact := batch.FactUpserts[0]
		element := driver.Element{Subject: driver.NodeRef{Bridge: root.Bridge, ID: batch.ResourceUpserts[0].ResourceID}, Key: fact.Key}
		source := driver.Source{For: element, Producer: root, PathKey: "configuration", Priority: 10}
		var op v1.DefinitionRef
		for _, candidate := range thermal.New().(v1.PackMetadataProvider).Metadata().Operations {
			if candidate.Ref.ID == "thermal.operation.set_temperature" {
				op = candidate.Ref
			}
		}
		relation := v1.DefinitionRef{ID: "relation.test_reach", Version: "1.0.0", Pack: v1.PackRef{ID: "pack.test", Version: "1.0.0"}}
		for _, err := range []error{
			tx.DeclareSource(source),
			tx.StageSample(driver.Sample{From: source, Candidate: fact}),
			tx.DeclareSettingRoute(driver.SettingRoute{
				For: element, Owner: driver.SourceRef{For: element, Producer: root, PathKey: "configuration"}, Operation: op,
				Route: operation.Route{BindingID: "binding:b", ServiceInstance: "service:kept", CapabilityInstance: "cap:kept",
					SourceID: w.session.spec.Source, SourceEpochID: w.session.spec.Epoch, DriverGeneration: w.session.spec.Generation},
			}),
			tx.(interface{ StageLink(driver.LinkClaim) error }).StageLink(driver.LinkClaim{
				Key: driver.LinkKey{Type: relation, From: member, To: element.Subject}, Basis: []v1.EvidenceRef{testEvidence("link " + w.name)}}),
			tx.(interface {
				AdmitManufacturerSerial(driver.ManufacturerSerialClaim) error
			}).AdmitManufacturerSerial(driver.ManufacturerSerialClaim{
				Member: member, Manufacturer: "maker.synthetic", Serial: "token." + w.name, Proof: []v1.EvidenceRef{testEvidence("serial " + w.name)}}),
		} {
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// restoredForm is everything a restore builds, in one text per part.
func restoredForm(t *testing.T, rt *Runtime) map[string]string {
	t.Helper()
	view, err := rt.svc.CaptureView(context.Background(), driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	parts := map[string]any{
		"view members": view.Members, "view routes": view.Routes, "view sources": view.Sources,
		"view omissions": view.Omissions, "view overlay": view.Overlay, "view position": view.Cursor.Position,
		"links": rt.svc.ledger.Links(), "ledger sources": rt.svc.ledger.Sources(),
	}
	rt.svc.mu.Lock()
	defer rt.svc.mu.Unlock()
	kernels := map[v1.AssetID]v1.AcceptedState{}
	for asset, kernel := range rt.svc.kernels {
		if state, ok := kernel.AcceptedState(); ok {
			kernels[asset] = state
		}
	}
	retirements := map[v1.Digest]*journalRetirement{}
	for digest, replay := range rt.svc.declaredReplays {
		retirements[digest] = journalRetirementOf(replay)
	}
	parts["kernels"] = kernels
	parts["position"] = rt.svc.position
	parts["declared"] = rt.svc.declared
	parts["stopped"] = rt.svc.stopped
	parts["asset of source"] = rt.svc.assetOf
	parts["fact owners"] = rt.svc.owners
	parts["member basis"] = rt.svc.basis
	parts["source table"] = rt.svc.table.Entries()
	parts["asset owners"] = rt.svc.ownerOf
	parts["hidden"] = rt.svc.hidden
	parts["failed"] = rt.svc.failed
	parts["declared issuers"] = rt.svc.declaredIssuers
	parts["declared retirements"] = retirements
	form := map[string]string{}
	for name, part := range parts {
		raw, err := json.Marshal(part)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		form[name] = string(raw)
	}
	return form
}

// acceptedBatch is the batch a cursor accepted. A restore of an asset that left
// entries out stamps a batch against its own revision, so the journaled batch is
// stamped until it has the cursor's digest.
func acceptedBatch(t *testing.T, records []journalRecord, cursor v1.PublicationCursor, latest uint64) v1.PublicationBatch {
	t.Helper()
	for _, record := range records {
		batch := record.Batch
		if batch.SourceID != cursor.SourceID || batch.SourceEpochID != cursor.SourceEpochID ||
			batch.DriverGeneration != cursor.DriverGeneration || batch.Sequence != cursor.LastSequence {
			continue
		}
		for revision := uint64(0); batch.BatchDigest != cursor.LastBatchDigest && revision <= latest; revision++ {
			batch.ExpectedSemanticRevision = v1.Uint64(strconv.FormatUint(revision, 10))
			digest, err := batch.ComputedDigest()
			if err != nil {
				t.Fatal(err)
			}
			batch.BatchDigest = digest
		}
		if batch.BatchDigest == cursor.LastBatchDigest {
			return batch
		}
	}
	t.Fatalf("no accepted batch of %s sequence %s has digest %s", cursor.SourceID, cursor.LastSequence, cursor.LastBatchDigest)
	return v1.PublicationBatch{}
}

// repeated applies every cursor's accepted batch again and returns what each
// asset answers with.
func repeated(t *testing.T, rt *Runtime, records []journalRecord) map[string]string {
	t.Helper()
	rt.svc.mu.Lock()
	defer rt.svc.mu.Unlock()
	out := map[string]string{}
	for asset, kernel := range rt.svc.kernels {
		current, _, ok := kernel.Current()
		if !ok {
			continue
		}
		for _, cursor := range current.Cursors {
			latest, err := strconv.ParseUint(string(current.Revisions.Semantic), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			batch := acceptedBatch(t, records, cursor, latest)
			fork, err := kernel.Fork()
			if err != nil {
				t.Fatal(err)
			}
			snapshot, _, err := fork.Apply(batch, v1.MonotonicPoint{ClockEpochID: rt.svc.eval.ClockEpochID, Nanoseconds: rt.svc.eval.Nanoseconds})
			if err != nil {
				t.Fatalf("repeating the accepted batch of %s: %v", asset, err)
			}
			raw, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			out[string(asset)+" "+string(cursor.SourceID)+" "+string(cursor.SourceEpochID)] = string(raw)
		}
	}
	return out
}

func sameForm(t *testing.T, kept, replayed map[string]string) {
	t.Helper()
	for _, name := range sortedKeys(replayed) {
		if kept[name] != replayed[name] {
			t.Errorf("%s differs:\nfrom the kept state %s\nfrom every entry    %s", name, kept[name], replayed[name])
		}
	}
	if len(kept) != len(replayed) {
		t.Errorf("%d parts from the kept state, %d from every entry", len(kept), len(replayed))
	}
}

// dropRevisions removes what follows from how many changes an asset has seen:
// each snapshot's revision vector and the identifier computed over it, the
// revision of each fact envelope, which publishers share, and the digest of a
// cursor's batch, which covers the revision the batch was stamped against.
// repeated checks that the digest is that of an accepted batch.
func dropRevisions(value any) {
	switch value := value.(type) {
	case map[string]any:
		delete(value, "revisions")
		delete(value, "snapshot_id")
		delete(value, "last_batch_digest")
		if _, envelope := value["candidates"]; envelope {
			delete(value, "revision")
		}
		for _, member := range value {
			dropRevisions(member)
		}
	case []any:
		for _, member := range value {
			dropRevisions(member)
		}
	}
}

// sameBesideRevisions compares what a restart with moved instances built. A
// withdrawal counts as a change, so the kept state can be at a higher revision
// than a replay of every entry, which never counted the moved instance;
// everything else is equal.
func sameBesideRevisions(t *testing.T, kept, replayed map[string]string) {
	t.Helper()
	unrevised := func(form map[string]string) map[string]string {
		out := map[string]string{}
		for name, text := range form {
			var value any
			if err := json.Unmarshal([]byte(text), &value); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			dropRevisions(value)
			raw, err := json.Marshal(value)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			out[name] = string(raw)
		}
		return out
	}
	sameForm(t, unrevised(kept), unrevised(replayed))
}

// neverLower checks that no revision of the kept state, of the asset or of a
// fact envelope, is below the one a replay of every entry reaches.
func neverLower(t *testing.T, kept, replayed *Service) {
	t.Helper()
	revisions := func(svc *Service) map[v1.AssetID]v1.RevisionVector {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		out := map[v1.AssetID]v1.RevisionVector{}
		for asset, kernel := range svc.kernels {
			if current, _, ok := kernel.Current(); ok {
				out[asset] = current.Revisions
			}
		}
		return out
	}
	number := func(value v1.Uint64) uint64 {
		n, _ := strconv.ParseUint(string(value), 10, 64)
		return n
	}
	envelopes := func(svc *Service) map[string]uint64 {
		svc.mu.Lock()
		defer svc.mu.Unlock()
		out := map[string]uint64{}
		for asset, kernel := range svc.kernels {
			current, _, ok := kernel.Current()
			if !ok {
				continue
			}
			for _, envelope := range current.Facts {
				out[string(asset)+" "+canonicalFactKey(envelope.Key)] = number(envelope.Revision)
			}
		}
		return out
	}
	held := envelopes(kept)
	for key, want := range envelopes(replayed) {
		if held[key] < want {
			t.Errorf("fact envelope %s is at revision %d, below %d", key, held[key], want)
		}
	}
	got := revisions(kept)
	for asset, want := range revisions(replayed) {
		have := got[asset]
		for _, pair := range [][2]v1.Uint64{{have.Semantic, want.Semantic}, {have.Identity, want.Identity}, {have.Facts, want.Facts},
			{have.Services, want.Services}, {have.Capabilities, want.Capabilities}, {have.Structure, want.Structure}} {
			if number(pair[0]) < number(pair[1]) {
				t.Errorf("%s: revisions %+v are below %+v", asset, have, want)
			}
		}
	}
}

func holdsState(env diskEnv) bool {
	return env.State != nil && slices.ContainsFunc(env.State.Assets, func(asset *assetRecovery) bool {
		return len(asset.State) != 0 || len(asset.Publishers) != 0
	})
}

// markWithdrawn marks in the copied state directory that a publisher has left
// the asset.
func markWithdrawn(t *testing.T, dir string, asset v1.AssetID) {
	t.Helper()
	store, err := life.OpenFileStore(filepath.Join(dir, "lifecycle"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		store.Close()
		store.Release()
	}()
	material := store.Recovery()
	env := decodeEnv(material.Payload)
	env.State = &recoveryState{Assets: []*assetRecovery{{Asset: asset, Withdrawn: true}}}
	if material.Payload, err = json.Marshal(env); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitRecovery(context.Background(), material); err != nil {
		t.Fatal(err)
	}
}

// Each case runs one host, restarts it and publishes more, then restarts twice
// from the same directory: once as it is, and once with a recovery file that
// holds every accepted entry and no state.
func TestRestartFromKeptStateEqualsAReplayOfEveryEntry(t *testing.T) {
	t.Parallel()
	const own v1.AssetID = "asset:own"
	const moved v1.AssetID = "asset:moved"
	shared := map[string]v1.AssetID{"binder.one": sharedTestAsset, "binder.two": sharedTestAsset, "binder.three": own}
	twoMoved := map[string]v1.AssetID{"binder.one": sharedTestAsset, "binder.two": moved, "binder.three": own}
	oneMoved := map[string]v1.AssetID{"binder.one": moved, "binder.two": sharedTestAsset, "binder.three": own}
	all := map[string]v1.AssetID{"binder.one": sharedTestAsset, "binder.two": sharedTestAsset, "binder.three": sharedTestAsset}
	twoOfThreeMoved := map[string]v1.AssetID{"binder.one": moved, "binder.two": sharedTestAsset, "binder.three": own}
	for _, tc := range []struct {
		name string
		// runs are the assets of each process that publishes; the last are
		// those of the two restarts that are compared.
		runs []map[string]v1.AssetID
		last map[string]v1.AssetID
		// withdraw ends one instance's publication in the first process.
		withdraw bool
		// closed ends the last publishing process with a close, which fences
		// every generation; without it the process ends where it is.
		closed bool
		// bare is set when a replay of every entry builds no source either.
		bare bool
		// moved is set when an asset keeps publishers after one has left it, so
		// that only the revisions can differ.
		moved bool
		// movedBack is set when binder.two left the shared asset and returned:
		// it starts there as a new publisher, so the replay it is compared with
		// leaves out what it published there before.
		movedBack bool
		// started also starts both restarted hosts and compares what they
		// publish and answer.
		started bool
	}{
		{name: "shared and own assets", runs: []map[string]v1.AssetID{shared, shared}, last: shared, started: true},
		{name: "a withdrawn instance", runs: []map[string]v1.AssetID{shared}, last: shared, withdraw: true},
		{name: "the first instance moves at the restart", runs: []map[string]v1.AssetID{shared}, last: oneMoved, moved: true},
		{name: "a moved instance after more publications", runs: []map[string]v1.AssetID{shared, twoMoved}, last: twoMoved, moved: true},
		{name: "a moved instance moves back", runs: []map[string]v1.AssetID{shared, twoMoved}, last: shared, moved: true, movedBack: true, started: true},
		{name: "two of three instances move", runs: []map[string]v1.AssetID{all}, last: twoOfThreeMoved, moved: true},
		{name: "every publisher of an asset moves", runs: []map[string]v1.AssetID{shared}, last: map[string]v1.AssetID{
			"binder.one": moved, "binder.two": moved, "binder.three": sharedTestAsset}, bare: true},
		{name: "after a clean close", runs: []map[string]v1.AssetID{shared}, last: shared, closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dir, clock, log := t.TempDir(), newTestClock(), newEntryLog()
			factory := binderFactory{ownZone: true, supplier: "configuration"}
			// left is the state directory the publishing processes leave.
			left := dir
			for run, assets := range tc.runs {
				host := openKept(t, dir, clock, log, factory, assets)
				host.start(t)
				var writers []*writer
				for _, name := range sortedKeys(assets) {
					w := host.writer(t, name)
					w.publish(t, w.withRoutesAndClaims(t))
					writers = append(writers, w)
				}
				// With the first round this is more than the file keeps as entries.
				for round := 1; round < recoveryTail; round++ {
					for _, w := range writers {
						w.publish(t, nil)
					}
				}
				if run == 0 && tc.withdraw {
					ref := life.Ref{Driver: binderKind, Instance: "binder.two"}
					status, err := host.rt.Snapshot(ref)
					if err != nil {
						t.Fatal(err)
					}
					if err := host.rt.pub.Withdraw(ctx, life.LifecycleCorrelation{InstanceID: ref.ID(), Epoch: status.Epoch, Generation: status.Generation}); err != nil {
						t.Fatal(err)
					}
				}
				if run == len(tc.runs)-1 && !tc.closed {
					left = t.TempDir()
					copyState(t, dir, left)
					host.rt.recovery.store = host.rt.recovery.store.(loggingStore).Store
				}
				if err := host.rt.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
			records := log.records(t)
			compared := log
			if tc.movedBack {
				compared = log.without(t, life.Ref{Driver: binderKind, Instance: "binder.two"}.ID(), sharedTestAsset)
			}
			replayDir := t.TempDir()
			copyState(t, left, replayDir)
			compared.unshortened(t, replayDir)
			if tc.movedBack {
				// Entries are left out here too, so the revisions the others
				// were stamped against are not reached again.
				markWithdrawn(t, replayDir, sharedTestAsset)
			}
			keptImage, replayImage := t.TempDir(), t.TempDir()
			copyState(t, left, keptImage)
			copyState(t, replayDir, replayImage)

			kept := openKept(t, left, clock, nil, factory, tc.last)
			replayed := openKept(t, replayDir, clock, nil, factory, tc.last)
			for name, host := range map[string]keptHost{"kept": kept, "replayed": replayed} {
				if err := host.rt.recovery.Restore(ctx, host.rt.recovery.store.Recovery()); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			env := decodeEnv(kept.rt.recovery.store.Recovery().Payload)
			if env.State == nil || len(journalOf(t, kept.rt.recovery.store.Recovery().Payload)) != recoveryTail || len(records) < 2*recoveryTail {
				t.Fatalf("the case does not compare a kept state with %d entries", len(records))
			}
			if full := decodeEnv(replayed.rt.recovery.store.Recovery().Payload); holdsState(full) ||
				len(journalOf(t, replayed.rt.recovery.store.Recovery().Payload)) != len(compared.records(t)) {
				t.Fatal("the replayed file does not hold every entry and no state")
			}
			same := sameForm
			if tc.moved {
				same = sameBesideRevisions
				neverLower(t, kept.rt.svc, replayed.rt.svc)
			}
			want := restoredForm(t, replayed.rt)
			same(t, restoredForm(t, kept.rt), want)
			same(t, repeated(t, kept.rt, records), repeated(t, replayed.rt, records))
			for part, empty := range map[string]string{"view members": "null", "view routes": "null", "view sources": "null", "links": "null", "source table": "[]", "declared": "{}"} {
				if want[part] == empty && !tc.bare && !(tc.closed && part == "view routes") {
					t.Errorf("the case compares no %s", part)
				}
			}

			if !tc.started {
				return
			}
			// Started, both hosts publish again and answer alike.
			results := map[string][]string{}
			for name, dir := range map[string]string{"kept": keptImage, "replayed": replayImage} {
				host := openKept(t, dir, clock, nil, factory, tc.last)
				host.start(t)
				w := host.writer(t, "binder.three")
				w.publish(t, w.withRoutesAndClaims(t))
				var held []string
				view, err := host.rt.svc.CaptureView(ctx, driver.Filter{})
				if err != nil {
					t.Fatal(err)
				}
				for _, member := range view.Members {
					for _, resource := range member.Resources {
						held = append(held, string(member.AssetID)+" resource "+string(resource.ResourceID)+" "+string(resource.State))
					}
					for _, envelope := range member.Facts {
						for _, candidate := range envelope.Candidates {
							// The suffix of a candidate's identifier is the process's own.
							id, _, _ := strings.Cut(string(candidate.CandidateID), "@")
							held = append(held, string(member.AssetID)+" fact "+id+" "+candidate.Value.Quantity.Number.Coefficient)
						}
					}
					for _, cursor := range member.Cursors {
						held = append(held, string(member.AssetID)+" cursor "+string(cursor.SourceID)+" "+string(cursor.LastSequence))
					}
				}
				slices.Sort(held)
				result, err := w.session.ScopedOperations().Invoke(ctx, keptRequest(t, host, w))
				if err != nil {
					t.Fatal(err)
				}
				held = append(held, "operation "+string(result.Status)+" "+string(result.Delivery)+" "+result.Reason)
				results[name] = held
			}
			if !slices.Equal(results["kept"], results["replayed"]) {
				t.Fatalf("after the start:\nfrom the kept state %q\nfrom every entry    %q", results["kept"], results["replayed"])
			}
		})
	}
}

func keptRequest(t *testing.T, host keptHost, w *writer) driver.OperationRequest {
	t.Helper()
	var op v1.DefinitionRef
	for _, candidate := range thermal.New().(v1.PackMetadataProvider).Metadata().Operations {
		if candidate.Ref.ID == "thermal.operation.set_temperature" {
			op = candidate.Ref
		}
	}
	spec := w.session.spec
	snapshot := assetSnap(t, host.rt.svc, spec.Asset)
	claims := stampRoute(spec, driver.SettingRoute{Route: operation.Route{BindingID: "binding:b", CapabilityInstance: "cap:kept", ServiceInstance: "service:kept"}}).Route
	value := kelvinQuantity("29315", -2)
	return driver.OperationRequest{
		AssetID: spec.Asset, BindingID: claims.BindingID, CapabilityInstanceID: claims.CapabilityInstance, Operation: op,
		Arguments:                []v1.TypedField{{ID: "thermal.argument.temperature", Value: v1.Value{Kind: v1.ValueQuantity, Quantity: &value}}},
		ExpectedSemanticRevision: snapshot.Revisions.Semantic, ExpectedCapabilityRevision: snapshot.Revisions.Capabilities,
		ExpectedCapabilityInstanceRevision: "1", ExpectedDriverGeneration: spec.Generation, ExpectedSourceEpochID: spec.Epoch,
		Preconditions: []operation.Precondition{}, Timeout: 10 * time.Second,
	}
}

// publishTurns publishes turns of one fact on a service session, the first with
// its binding and source.
func publishTurns(t *testing.T, session *Session, node driver.NodeRef, name string, from, to int) {
	t.Helper()
	for n := from; n <= to; n++ {
		fact := keepFresh(observedFact(session.spec, "candidate:"+name, "binding:"+name, strconv.Itoa(n), valueOf(n), newTestClock().Now(), 100))
		source := declareFact(node, node, "path."+name, 30, fact)
		if n == 1 {
			publishFact(t, session, "binding:"+name, source, fact)
			continue
		}
		commit(t, session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{fact} }, func(tx *transaction) {
			if err := tx.StageSample(driver.Sample{From: source, Candidate: fact}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// restoreAlone restores material into a new service whose sessions name the
// same instances.
func restoreAlone(t *testing.T, clock *testClock, material *life.RecoveryMaterial, names ...string) (*Service, map[string]*Session, error) {
	t.Helper()
	svc := openService(t, clock)
	sessions := map[string]*Session{}
	for _, name := range names {
		memberNode(t, svc, "unit."+name, "slot."+name)
		sessions[name] = openPlain(t, svc, "unit."+name, "asset:"+name, "source:"+name, "epoch:"+name, "1")
	}
	err := svc.BindRecovery(life.NewMemoryStore()).Restore(context.Background(), material)
	return svc, sessions, err
}

// A process that ends between the intent and the outcome leaves a state and an
// intent. The next start applies the state and not the intent.
func TestWriteInterruptedBetweenIntentAndOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	dir, image := t.TempDir(), t.TempDir()
	store, err := life.OpenFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		store.Release()
	})
	registerIDs(t, store, false, instanceOf("unit.cut"))
	recovery := svc.BindRecovery(store)
	node := memberNode(t, svc, "unit.cut", "slot.cut")
	session := openPlain(t, svc, "unit.cut", "asset:cut", "source:cut", "epoch:cut", "1")
	publishTurns(t, session, node, "cut", 1, 3*recoveryTail)
	before := assetSnap(t, svc, "asset:cut")
	recovery.beforeApply = func() { copyState(t, dir, image) }
	publishTurns(t, session, node, "cut", 3*recoveryTail+1, 3*recoveryTail+1)
	recovery.beforeApply = nil

	interrupted, err := life.OpenFileStore(image)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		interrupted.Close()
		interrupted.Release()
	})
	entries := journalOf(t, interrupted.Recovery().Payload)
	if decodeEnv(interrupted.Recovery().Payload).State == nil || len(entries) != recoveryTail+1 || entries[len(entries)-1].Outcome != "" {
		t.Fatalf("the interrupted file holds %d entries, the last %+v", len(entries), entries[len(entries)-1].Outcome)
	}
	restored := openService(t, clock)
	memberNode(t, restored, "unit.cut", "slot.cut")
	again := openPlain(t, restored, "unit.cut", "asset:cut", "source:cut", "epoch:cut", "1")
	next := restored.BindRecovery(interrupted)
	if err := next.Restore(ctx, interrupted.Recovery()); err != nil {
		t.Fatal(err)
	}
	if got := assetSnap(t, restored, "asset:cut"); got.SnapshotID != before.SnapshotID {
		t.Fatalf("restored revisions %+v, want those before the interrupted write %+v", got.Revisions, before.Revisions)
	}
	publishTurns(t, again, node, "cut", 3*recoveryTail+1, 3*recoveryTail+1)
	entries = journalOf(t, interrupted.Recovery().Payload)
	if len(entries) != recoveryTail {
		t.Fatalf("%d entries after the next publication", len(entries))
	}
	for _, entry := range entries {
		if entry.Outcome != "accepted" || !entry.Applied {
			t.Fatalf("an intent without a publication stayed: %+v", entry)
		}
	}
	if got := coefficientOf(assetSnap(t, restored, "asset:cut"), "candidate:cut"); got != valueOf(3*recoveryTail+1) {
		t.Fatalf("value %s after the next publication", got)
	}
}

// An outcome write in doubt is settled from the stored bytes, with a state in
// them, whether or not it reached the store.
func TestAmbiguousOutcomeWriteOverAKeptState(t *testing.T) {
	t.Parallel()
	for _, persisted := range []bool{true, false} {
		t.Run(map[bool]string{true: "persisted", false: "lost"}[persisted], func(t *testing.T) {
			ctx := context.Background()
			clock := newTestClock()
			svc := openService(t, clock)
			inner := life.NewMemoryStore()
			registerIDs(t, inner, false, instanceOf("unit.doubt"))
			gate := &gateStore{MemoryStore: inner}
			recovery := svc.BindRecovery(gate)
			node := memberNode(t, svc, "unit.doubt", "slot.doubt")
			session := openPlain(t, svc, "unit.doubt", "asset:doubt", "source:doubt", "epoch:doubt", "1")
			publishTurns(t, session, node, "doubt", 1, 3*recoveryTail)
			var release chan struct{}
			recovery.beforeApply = func() { _, release = gate.arm(persisted) }
			n := 3*recoveryTail + 1
			fact := keepFresh(observedFact(session.spec, "candidate:doubt", "binding:doubt", strconv.Itoa(n), valueOf(n), newTestClock().Now(), 100))
			requireRetryable(t, "outcome", commitErr(session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{fact} }, nil))
			recovery.beforeApply = nil
			close(release)
			if err := gate.ResolveReadback(ctx); err != nil {
				t.Fatal(err)
			}
			recovery.ReadbackResolved()
			publishTurns(t, session, node, "doubt", n+1, n+1)

			restored, _, err := restoreAlone(t, clock, gate.Recovery(), "doubt")
			if err != nil {
				t.Fatal(err)
			}
			want, got := assetSnap(t, svc, "asset:doubt"), assetSnap(t, restored, "asset:doubt")
			if got.Revisions != want.Revisions || coefficientOf(got, "candidate:doubt") != valueOf(n+1) {
				t.Fatalf("restored revisions %+v, want %+v", got.Revisions, want.Revisions)
			}
			if entries := journalOf(t, gate.Recovery().Payload); len(entries) != recoveryTail {
				t.Fatalf("%d entries are kept", len(entries))
			}
		})
	}
}

// A stored state that cannot be restored fails the instance of its asset, and
// the other asset restores with its entries.
func TestOneUnrestorableStateDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	svc := openService(t, clock)
	inner := life.NewMemoryStore()
	registerIDs(t, inner, false, instanceOf("unit.alpha"), instanceOf("unit.beta"))
	svc.BindRecovery(inner)
	nodes, sessions := map[string]driver.NodeRef{}, map[string]*Session{}
	for _, name := range []string{"alpha", "beta"} {
		nodes[name] = memberNode(t, svc, "unit."+name, "slot."+name)
		sessions[name] = openPlain(t, svc, "unit."+name, "asset:"+name, "source:"+name, "epoch:"+name, "1")
	}
	// Alpha publishes last, so entries of it are in the tail too.
	publishTurns(t, sessions["beta"], nodes["beta"], "beta", 1, 2*recoveryTail)
	publishTurns(t, sessions["alpha"], nodes["alpha"], "alpha", 1, 2*recoveryTail)
	publishTurns(t, sessions["beta"], nodes["beta"], "beta", 2*recoveryTail+1, 2*recoveryTail+2)
	want := assetSnap(t, svc, "asset:beta")

	for name, damage := range map[string]func(*replayedState){
		"a snapshot it does not hold": func(s *replayedState) { *s.Current = len(s.Snapshots) },
		"a record it does not hold": func(s *replayedState) {
			for _, list := range s.Snapshots[*s.Current].Lists {
				if len(list) > 0 {
					list[0] = len(s.Records)
				}
			}
		},
		"a changed record": func(s *replayedState) {
			s.Records[s.Snapshots[*s.Current].Lists["facts"][0]] = json.RawMessage(`{}`)
		},
		"a cursor without its result": func(s *replayedState) { s.Results = nil },
		"a sample without a receipt": func(s *replayedState) {
			for i := range s.Table {
				s.Table[i].Acquisition = nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := decodeEnv(inner.Recovery().Payload)
			asset := env.State.Assets[0]
			if asset.Asset != "asset:alpha" {
				t.Fatalf("the first stored asset is %s", asset.Asset)
			}
			var state replayedState
			if err := json.Unmarshal(asset.State, &state); err != nil {
				t.Fatal(err)
			}
			damage(&state)
			var err error
			if asset.State, err = json.Marshal(state); err != nil {
				t.Fatal(err)
			}
			payload, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			restored, _, err := restoreAlone(t, clock, &life.RecoveryMaterial{Payload: payload}, "alpha", "beta")
			var refused *life.RestoreError
			if !errors.As(err, &refused) || !slices.Equal(refused.Drivers, []life.InstanceID{instanceOf("unit.alpha")}) {
				t.Fatalf("restore = %v", err)
			}
			if got := assetSnap(t, restored, "asset:beta"); got.SnapshotID != want.SnapshotID {
				t.Fatalf("beta restored revisions %+v, want %+v", got.Revisions, want.Revisions)
			}
			view, err := restored.CaptureView(context.Background(), driver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := snapOf(view.Members, "asset:alpha"); ok {
				t.Fatal("part of the asset that cannot be restored is visible")
			}
		})
	}
}

// restoreMoved restores payload into a new service whose plan has the moved
// instances on other assets, each instance with a session of the given epoch.
func restoreMoved(t *testing.T, clock *testClock, store life.Store, payload []byte, epoch, generation string, names []string, moved ...string) (*Service, *Recovery, map[string]*Session) {
	t.Helper()
	svc := openService(t, clock)
	sessions := map[string]*Session{}
	assets := map[life.InstanceID]v1.AssetID{}
	for _, name := range names {
		memberNode(t, svc, "unit."+name, "slot."+name)
		asset := "asset:joint"
		if slices.Contains(moved, name) {
			asset = "asset:" + name
		}
		assets[instanceOf("unit."+name)] = v1.AssetID(asset)
		sessions[name] = openPlain(t, svc, "unit."+name, asset, "source:"+name, epoch+name, generation)
	}
	recovery := svc.BindRecovery(store)
	recovery.assets = assets
	if err := recovery.Restore(context.Background(), &life.RecoveryMaterial{Payload: payload}); err != nil {
		t.Fatalf("restore with %v moved: %v", moved, err)
	}
	return svc, recovery, sessions
}

func jointSnapshot(svc *Service) (v1.Snapshot, bool) {
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if kernel := svc.kernels["asset:joint"]; kernel != nil {
		snapshot, _, ok := kernel.Current()
		return snapshot, ok
	}
	return v1.Snapshot{}, false
}

// An asset four instances publish on is kept once. With any of them moved off,
// the ones that stayed restore what a replay of every entry gives them, and go on
// to publish.
func TestRestartWithPublishersMovedOffAnAssetOfFour(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	names := []string{"north", "east", "south", "west"}
	inner, log := life.NewMemoryStore(), newEntryLog()
	svc := openService(t, clock)
	var ids []life.InstanceID
	for _, name := range names {
		ids = append(ids, instanceOf("unit."+name))
	}
	slices.Sort(ids)
	registerIDs(t, inner, false, ids...)
	svc.BindRecovery(loggingStore{Store: inner, log: log})
	nodes, sessions := map[string]driver.NodeRef{}, map[string]*Session{}
	for _, name := range names {
		nodes[name] = memberNode(t, svc, "unit."+name, "slot."+name)
		sessions[name] = openPlain(t, svc, "unit."+name, "asset:joint", "source:"+name, "epoch:"+name, "1")
	}
	// In turns, so that every instance has entries in the kept state.
	for turn := 1; turn <= recoveryTail; turn++ {
		for _, name := range names {
			publishTurns(t, sessions[name], nodes[name], name, turn, turn)
		}
	}
	kept := inner.Recovery().Payload
	every, _ := log.everyEntry(t, kept)

	// same compares what a restore of the kept state and one of every entry
	// build, with each choice of the instances moved off. Moving some of the
	// four withdraws them, which counts as a change: the revisions of the kept
	// state can then be higher than after a full replay, which never counted
	// them, and the rest is compared without them. With none or all moved there
	// is no withdrawal to count and everything is equal.
	same := func(kept, every []byte, epoch, generation string, moved []string) {
		t.Helper()
		state, _, _ := restoreMoved(t, clock, life.NewMemoryStore(), kept, epoch, generation, names, moved...)
		replay, _, _ := restoreMoved(t, clock, life.NewMemoryStore(), every, epoch, generation, names, moved...)
		_, ok := jointSnapshot(state)
		_, wanted := jointSnapshot(replay)
		if ok != wanted {
			t.Fatalf("with %v moved the kept state restores the asset = %v, every entry = %v", moved, ok, wanted)
		}
		compare := sameForm
		if len(moved) > 0 {
			compare = sameBesideRevisions
			neverLower(t, state, replay)
		}
		compare(t, restoredForm(t, &Runtime{svc: state}), restoredForm(t, &Runtime{svc: replay}))
		compare(t, repeated(t, &Runtime{svc: state}, log.records(t)), repeated(t, &Runtime{svc: replay}, log.records(t)))
	}
	for choice := range 1 << len(names) {
		var moved []string
		for i, name := range names {
			if choice&(1<<i) != 0 {
				moved = append(moved, name)
			}
		}
		same(kept, every, "epoch:", "1", moved)
	}

	next := life.NewMemoryStore()
	registerIDs(t, next, false, ids...)
	if err := next.CommitRecovery(context.Background(), &life.RecoveryMaterial{DriverIDs: ids, Payload: kept}); err != nil {
		t.Fatal(err)
	}
	gate := &gateStore{MemoryStore: next}
	again, recovery, reopened := restoreMoved(t, clock, loggingStore{Store: gate, log: log}, kept, "epoch:", "1", names, "east", "west")
	stayed, ok := jointSnapshot(again)
	if !ok || coefficientOf(stayed, "candidate:north") != valueOf(recoveryTail) || coefficientOf(stayed, "candidate:south") != valueOf(recoveryTail) {
		t.Fatalf("with two of four moved the ones that stayed lost what they published: %+v", stayed.Revisions)
	}
	// The first write after the start is in doubt and lost: it is settled from
	// the bytes the store holds.
	_, release := gate.arm(false)
	fact := keepFresh(observedFact(reopened["north"].spec, "candidate:north", "binding:north", strconv.Itoa(recoveryTail+1), valueOf(recoveryTail+1), newTestClock().Now(), 100))
	requireRetryable(t, "intent", commitErr(reopened["north"], func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{fact} }, nil))
	close(release)
	if err := gate.ResolveReadback(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovery.ReadbackResolved()
	// The publication the store refused left the session's sequence behind.
	reopened["north"] = openPlain(t, again, "unit.north", "asset:joint", "source:north", "epoch:north", "1")
	for _, name := range []string{"north", "south"} {
		publishTurns(t, reopened[name], nodes[name], name, recoveryTail+1, 2*recoveryTail)
	}
	published, ok := jointSnapshot(again)
	if !ok || coefficientOf(published, "candidate:north") != valueOf(2*recoveryTail) || coefficientOf(published, "candidate:south") != valueOf(2*recoveryTail) {
		t.Fatalf("the instances that stayed did not publish the asset again: %+v", published.Revisions)
	}

	// The same plan restores what was published, as a replay of every entry
	// does.
	after := next.Recovery().Payload
	restored, _, _ := restoreMoved(t, clock, life.NewMemoryStore(), after, "epoch:", "1", names, "east", "west")
	if snapshot, ok := jointSnapshot(restored); !ok || snapshot.SnapshotID != published.SnapshotID {
		t.Fatalf("after the asset was published again: %+v, want %+v", snapshot.Revisions, published.Revisions)
	}
	every, _ = log.everyEntry(t, after)
	same(after, every, "epoch:", "1", []string{"east", "west"})

	// The withdrawal is stored now. An instance that moves back starts on the
	// asset as a new publisher.
	backStore := life.NewMemoryStore()
	registerIDs(t, backStore, false, ids...)
	if err := backStore.CommitRecovery(context.Background(), &life.RecoveryMaterial{DriverIDs: ids, Payload: after}); err != nil {
		t.Fatal(err)
	}
	back, _, sessionsBack := restoreMoved(t, clock, backStore, after, "epoch:", "1", names)
	returned, ok := jointSnapshot(back)
	if !ok || returned.SnapshotID != published.SnapshotID {
		t.Fatalf("with the instances back the asset is %+v, want %+v", returned.Revisions, published.Revisions)
	}
	for _, source := range returned.Sources {
		if source.SourceID == "source:east" || source.SourceID == "source:west" {
			t.Fatalf("a withdrawn instance is back with what it had: %+v", source)
		}
	}
	publishTurns(t, sessionsBack["east"], nodes["east"], "east", 1, 1)
	returned, _ = jointSnapshot(back)
	if got := publicationCursor(returned, v1.PublicationBatch{SourceID: "source:east", SourceEpochID: "epoch:east", DriverGeneration: "1"}); got.LastSequence != "1" ||
		coefficientOf(returned, "candidate:east") != valueOf(1) {
		t.Fatalf("the returned instance did not publish as a new one: %+v", got)
	}
}

// Eight instances on one asset are kept in one state, which is about what eight
// assets of one instance each take.
func TestEightPublishersOfOneAssetAreKeptOnce(t *testing.T) {
	t.Parallel()
	clock := newTestClock()
	names := []string{"one", "two", "three", "four", "five", "six", "seven", "eight"}
	// run publishes in turns until every instance has entries in the state.
	run := func(names []string) []byte {
		inner := life.NewMemoryStore()
		svc := openService(t, clock)
		var ids []life.InstanceID
		for _, name := range names {
			ids = append(ids, instanceOf("unit."+name))
		}
		slices.Sort(ids)
		registerIDs(t, inner, false, ids...)
		svc.BindRecovery(inner)
		nodes, sessions := map[string]driver.NodeRef{}, map[string]*Session{}
		for _, name := range names {
			nodes[name] = memberNode(t, svc, "unit."+name, "slot."+name)
			sessions[name] = openPlain(t, svc, "unit."+name, "asset:joint", "source:"+name, "epoch:"+name, "1")
		}
		for turn := 1; turn <= recoveryTail+1; turn++ {
			for _, name := range names {
				publishTurns(t, sessions[name], nodes[name], name, turn, turn)
			}
		}
		return inner.Recovery().Payload
	}
	joint := run(names)
	var alone int
	for _, name := range names {
		alone += len(run([]string{name}))
	}
	env := decodeEnv(joint)
	// Each stored state lists its snapshots once.
	if states := bytes.Count(joint, []byte(`"snapshots":`)); states != 1 || len(env.State.Assets) != 1 || len(env.State.Assets[0].Publishers) != len(names) {
		t.Fatalf("%d stored states of %d assets", states, len(env.State.Assets))
	}
	t.Logf("eight publishers on one asset: %d bytes; eight assets of one publisher: %d bytes", len(joint), alone)
	if len(joint) > 2*alone {
		t.Fatalf("eight publishers of one asset take %d bytes, more than twice %d", len(joint), alone)
	}
}

// An instance that has moved stays away over further restarts, ended by a close
// or not, and starts as a new publisher when it moves back.
func TestAMovedInstanceStaysAwayAndReturnsAsANewOne(t *testing.T) {
	t.Parallel()
	const other v1.AssetID = "asset:other"
	shared := map[string]v1.AssetID{"binder.one": sharedTestAsset, "binder.two": sharedTestAsset}
	moved := map[string]v1.AssetID{"binder.one": sharedTestAsset, "binder.two": other}
	two := life.Ref{Driver: binderKind, Instance: "binder.two"}
	const zone = "resource:zone:binder:binder.two"
	for _, ending := range []string{"clean close", "crash"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dir, clock := t.TempDir(), newTestClock()
			factory := binderFactory{ownZone: true, derived: true, supplier: "configuration"}
			end := func(host keptHost) {
				t.Helper()
				if ending == "crash" {
					image := t.TempDir()
					copyState(t, dir, image)
					dir = image
				}
				if err := host.rt.Close(ctx); err != nil {
					t.Fatal(err)
				}
			}
			publishAll := func(host keptHost) {
				t.Helper()
				for _, name := range []string{"binder.one", "binder.two"} {
					w := host.writer(t, name)
					w.publish(t, w.withRoutesAndClaims(t))
					for round := 1; round < recoveryTail; round++ {
						w.publish(t, nil)
					}
				}
			}
			// gone checks that nothing of binder.two is left on the shared asset.
			gone := func(step string, rt *Runtime) {
				t.Helper()
				source := rt.specFor(two, life.LifecycleCorrelation{InstanceID: two.ID(), Epoch: "epoch.pending", Generation: 1}).Source
				snapshot := assetSnap(t, rt.svc, sharedTestAsset)
				raw, err := json.Marshal(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				for _, trace := range []string{zone, string(source)} {
					if strings.Contains(string(raw), trace) {
						t.Fatalf("%s: the shared asset still holds %s: %s", step, trace, raw)
					}
				}
				rt.svc.mu.Lock()
				defer rt.svc.mu.Unlock()
				for _, route := range rt.svc.routes {
					if route.Asset == sharedTestAsset && route.Source == source {
						t.Fatalf("%s: a route of the moved instance is left: %+v", step, route)
					}
				}
				for key, asset := range rt.svc.assetOf {
					if asset == sharedTestAsset && strings.Contains(key, zone) {
						t.Fatalf("%s: a declaration of the moved instance is left: %s", step, key)
					}
				}
				for candidate, issuer := range rt.svc.declaredIssuers[sharedTestAsset] {
					if issuer == two.ID() {
						t.Fatalf("%s: the moved instance is still the issuer of %s", step, candidate)
					}
				}
				if recovery := rt.recovery; recovery.applied[publisherSource{asset: sharedTestAsset, source: source}] != 0 {
					t.Fatalf("%s: a position of the moved instance is left", step)
				}
			}

			host := openKept(t, dir, clock, nil, factory, shared)
			host.start(t)
			publishAll(host)
			end(host)

			// Two restarts with the new plan and no publication between them.
			var restored []string
			for _, step := range []string{"first restart", "second restart"} {
				host = openKept(t, dir, clock, nil, factory, moved)
				if err := host.rt.recovery.Restore(ctx, host.rt.recovery.store.Recovery()); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				gone(step, host.rt)
				restored = append(restored, string(assetSnap(t, host.rt.svc, sharedTestAsset).SnapshotID))
				end(host)
			}
			if restored[0] != restored[1] {
				t.Fatalf("the second restart restored %s, the first %s", restored[1], restored[0])
			}

			// Started, it publishes, which stores the state without the instance.
			host = openKept(t, dir, clock, nil, factory, moved)
			host.start(t)
			w := host.writer(t, "binder.one")
			for round := 0; round <= recoveryTail; round++ {
				w.publish(t, nil)
			}
			gone("after the start", host.rt)
			for _, asset := range decodeEnv(host.rt.recovery.store.Recovery().Payload).State.Assets {
				if asset.Asset == sharedTestAsset && (slices.Contains(asset.Publishers, two.ID()) || strings.Contains(string(asset.State), zone)) {
					t.Fatalf("the stored state still holds the moved instance: %s", asset.State)
				}
			}
			end(host)

			host = openKept(t, dir, clock, nil, factory, shared)
			host.start(t)
			if status, err := host.rt.Snapshot(two); err != nil || status.ObservedState != life.ObservedRunning {
				t.Fatalf("the returned instance = %+v, %v", status, err)
			}
			source := host.writer(t, "binder.two").session.spec.Source
			var held, cursors []string
			snapshot := assetSnap(t, host.rt.svc, sharedTestAsset)
			for _, resource := range snapshot.Resources {
				if resource.ResourceID == zone && resource.State == v1.ResourceCurrent {
					held = append(held, string(resource.Revision))
				}
			}
			for _, cursor := range snapshot.Cursors {
				if cursor.SourceID == source {
					cursors = append(cursors, string(cursor.LastSequence))
				}
			}
			if !slices.Equal(held, []string{"1"}) || !slices.Equal(cursors, []string{"1"}) {
				t.Fatalf("the returned instance is not a new publisher: zone revisions %v, sequences %v", held, cursors)
			}
		})
	}
}

// The accepted entries of an asset whose stored state cannot be read stay in the
// file, and the other assets go on.
func TestEntriesOfAnUnreadableStateStayInTheFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clock := newTestClock()
	svc := openService(t, clock)
	inner := life.NewMemoryStore()
	registerIDs(t, inner, false, instanceOf("unit.alpha"), instanceOf("unit.beta"))
	svc.BindRecovery(inner)
	nodes, sessions := map[string]driver.NodeRef{}, map[string]*Session{}
	for _, name := range []string{"alpha", "beta"} {
		nodes[name] = memberNode(t, svc, "unit."+name, "slot."+name)
		sessions[name] = openPlain(t, svc, "unit."+name, "asset:"+name, "source:"+name, "epoch:"+name, "1")
	}
	// Alpha publishes last, so its latest entries are those the file keeps.
	publishTurns(t, sessions["beta"], nodes["beta"], "beta", 1, 2)
	publishTurns(t, sessions["alpha"], nodes["alpha"], "alpha", 1, 2*recoveryTail)
	want := assetSnap(t, svc, "asset:alpha")
	entriesOfAlpha := func(payload []byte) (count int) {
		for _, entry := range journalOf(t, payload) {
			if entry.Asset == "asset:alpha" {
				count++
			}
		}
		return count
	}

	env := decodeEnv(inner.Recovery().Payload)
	whole := env.State.Assets[0].State
	env.State.Assets[0].State = json.RawMessage(`{"snapshots":[],"current":0}`)
	damaged, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	next := life.NewMemoryStore()
	registerIDs(t, next, false, instanceOf("unit.alpha"), instanceOf("unit.beta"))
	restored := openService(t, clock)
	beta := openPlain(t, restored, "unit.beta", "asset:beta", "source:beta", "epoch:beta", "1")
	memberNode(t, restored, "unit.beta", "slot.beta")
	openPlain(t, restored, "unit.alpha", "asset:alpha", "source:alpha", "epoch:alpha", "1")
	var refused *life.RestoreError
	if err := restored.BindRecovery(next).Restore(ctx, &life.RecoveryMaterial{Payload: damaged}); !errors.As(err, &refused) {
		t.Fatalf("restore = %v", err)
	}
	publishTurns(t, beta, nodes["beta"], "beta", 3, 3+2*recoveryTail)

	after := next.Recovery().Payload
	if got := entriesOfAlpha(after); got != recoveryTail {
		t.Fatalf("%d entries of the unreadable asset are left, want %d", got, recoveryTail)
	}
	if got := len(journalOf(t, after)) - entriesOfAlpha(after); got != recoveryTail {
		t.Fatalf("%d entries of the other asset are left, want %d", got, recoveryTail)
	}
	// Readable again, the asset restores with its latest publications.
	env = decodeEnv(after)
	env.State.Assets[0].State = whole
	repaired, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	again, _, err := restoreAlone(t, clock, &life.RecoveryMaterial{Payload: repaired}, "alpha", "beta")
	if err != nil {
		t.Fatal(err)
	}
	if got := assetSnap(t, again, "asset:alpha"); got.SnapshotID != want.SnapshotID {
		t.Fatalf("alpha restored revisions %+v, want %+v", got.Revisions, want.Revisions)
	}
}
