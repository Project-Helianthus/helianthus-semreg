package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/sources"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// manyFacts is one session that publishes n facts of one asset, each with a
// source of its own.
type manyFacts struct {
	svc     *Service
	session *Session
	node    driver.NodeRef
	facts   []v1.FactCandidate
}

func newManyFacts(t *testing.T, n int) *manyFacts {
	t.Helper()
	clock := newTestClock()
	svc := retainedService(t, clock, 4096)
	m := &manyFacts{svc: svc, node: memberNode(t, svc, "unit.one", "slot.one"), session: openPlain(t, svc, "unit.one", "asset:one", "source:one", "epoch:one", "1")}
	for i := 0; i < n; i++ {
		fact := keepFresh(observedFact(m.session.spec, fmt.Sprintf("candidate:n%04d", i), "binding:one", "1", "32165", clock.Now(), 100))
		zone := fmt.Sprintf("n%04d", i)
		fact.Key.Dimensions = []v1.Dimension{{ID: "thermal.dimension.zone", Value: v1.Value{Kind: v1.ValueText, Text: &zone}}}
		m.facts = append(m.facts, fact)
	}
	return m
}

func (m *manyFacts) source(i int) driver.Source {
	return declareFact(m.node, m.node, fmt.Sprintf("path.n%04d", i), 30, m.facts[i])
}

func (m *manyFacts) publishAll(t *testing.T) {
	t.Helper()
	commit(t, m.session, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(m.session.spec, "registry:one")}
		b.BindingUpserts = []v1.NativeBinding{bindingOf(m.session.spec, "binding:one", "native-resource:one")}
		b.IdentityLinkUpserts = []v1.IdentityLink{linkOf(m.session.spec, "binding:one", "basis:one", nil)}
		b.FactUpserts = m.facts
	}, func(tx *transaction) {
		for i := range m.facts {
			m.stage(t, tx, i)
		}
	})
}

// change publishes the next revision and another value of fact i alone.
func (m *manyFacts) change(t *testing.T, i int, revision, coefficient string) {
	t.Helper()
	value := kelvinQuantity(coefficient, -2)
	m.facts[i].Revision, m.facts[i].Value = v1.Uint64(revision), &v1.Value{Kind: v1.ValueQuantity, Quantity: &value}
	commit(t, m.session, func(b *v1.PublicationBatch) { b.FactUpserts = []v1.FactCandidate{m.facts[i]} },
		func(tx *transaction) { m.stage(t, tx, i) })
}

func (m *manyFacts) stage(t *testing.T, tx *transaction, i int) {
	t.Helper()
	if err := tx.DeclareSource(m.source(i)); err != nil {
		t.Fatal(err)
	}
	if err := tx.StageSample(driver.Sample{From: m.source(i), Candidate: m.facts[i]}); err != nil {
		t.Fatal(err)
	}
}

// publicationWork is what one publication did. The counts come from the
// allocation profile, so they cover the kernel, the host and the source table,
// whatever function they are in, and the product holds no counter for them.
type publicationWork struct {
	copies     int64 // deep copies of a snapshot
	hostCopies int64 // those the kernel did not make
	encodings  int64 // canonical encodings, those of the fact keys among them
}

func workOf(t *testing.T, publish func()) publicationWork {
	t.Helper()
	const project = "github.com/Project-Helianthus/helianthus-semreg/semreg/v1."
	rate := goruntime.MemProfileRate
	goruntime.MemProfileRate = 1
	defer func() { goruntime.MemProfileRate = rate }()
	// One program counter names the functions inlined there, the innermost first.
	names := map[uintptr][]string{}
	namesOf := func(pc uintptr) []string {
		if names[pc] == nil {
			frames := goruntime.CallersFrames([]uintptr{pc})
			for more := true; more; {
				var frame goruntime.Frame
				frame, more = frames.Next()
				names[pc] = append(names[pc], frame.Function)
			}
		}
		return names[pc]
	}
	count := func() (work publicationWork) {
		// A profile is complete after the second collection.
		goruntime.GC()
		goruntime.GC()
		records := make([]goruntime.MemProfileRecord, 4096)
		for {
			n, ok := goruntime.MemProfile(records, true)
			if ok {
				records = records[:n]
				break
			}
			records = make([]goruntime.MemProfileRecord, n+n/2)
		}
		for _, record := range records {
			var allocates string
			inKernel := false
			for _, pc := range record.Stack() {
				for _, name := range namesOf(pc) {
					if allocates == "" && !strings.HasPrefix(name, "runtime.") {
						allocates = name
					}
					inKernel = inKernel || name == project+"cloneSnapshot"
				}
			}
			// Each call of these two functions allocates one value itself: the
			// decoded snapshot, and the buffer of the canonical bytes.
			switch allocates {
			case project + "(*Snapshot).UnmarshalJSON":
				work.copies += record.AllocObjects
				if !inKernel {
					work.hostCopies += record.AllocObjects
				}
			case project + "canonicalize":
				work.encodings += record.AllocObjects
			}
		}
		return work
	}
	before := count()
	publish()
	after := count()
	return publicationWork{after.copies - before.copies, after.hostCopies - before.hostCopies, after.encodings - before.encodings}
}

// stagingWork is what the host does to hand the samples a driver staged for all
// facts to the transaction.
func stagingWork(t *testing.T, m *manyFacts) publicationWork {
	t.Helper()
	tx, err := m.session.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	host := &hostTransaction{PublicationTransaction: tx, session: m.session, facts: m.facts}
	for i := range m.facts {
		if err := host.StageSample(driver.Sample{From: m.source(i), Candidate: m.facts[i]}); err != nil {
			t.Fatal(err)
		}
	}
	work := workOf(t, func() {
		if err := host.stageSamples(); err != nil {
			t.Fatal(err)
		}
	})
	if samples := tx.(*transaction).samples; len(samples) != len(m.facts) {
		t.Fatalf("%d of %d samples are staged", len(samples), len(m.facts))
	}
	return work
}

// A publication copies the snapshot a fixed number of times and encodes fact
// keys once for each fact, not once for each pair of a source and a fact.
func TestPublicationWorkIsLinearInTheFacts(t *testing.T) {
	first, one, staged := map[int]publicationWork{}, map[int]publicationWork{}, map[int]publicationWork{}
	sizes := []int{10, 30, 200}
	for _, n := range sizes {
		m := newManyFacts(t, n)
		first[n] = workOf(t, func() { m.publishAll(t) })
		one[n] = workOf(t, func() { m.change(t, n/2, "2", "32265") })
		staged[n] = stagingWork(t, m)
		t.Logf("%3d facts: first publication %+v, one changed fact %+v, samples staged through the host %+v", n, first[n], one[n], staged[n])
	}
	if first[10].copies == 0 || first[10].encodings == 0 {
		t.Fatalf("the allocation profile shows no work of a publication: %+v", first[10])
	}
	for name, work := range map[string]map[int]publicationWork{"first publication": first, "one changed fact": one, "staging through the host": staged} {
		for _, n := range sizes {
			if work[n].copies != work[10].copies {
				t.Errorf("%s copies the snapshot %d times with %d facts and %d times with 10", name, work[n].copies, n, work[10].copies)
			}
			// The host and its source table hold the copy the kernel returns.
			if work[n].hostCopies != 0 {
				t.Errorf("%s with %d facts: the host copies the snapshot %d times more", name, n, work[n].hostCopies)
			}
		}
		// The line through 10 and 30 facts says how many 200 need.
		line := work[30].encodings + (work[30].encodings-work[10].encodings)*(200-30)/(30-10)
		if got := work[200].encodings; got > line+line/100 {
			t.Errorf("%s encodes %d keys and values with 200 facts, %d on the line through 10 and 30", name, got, line)
		}
	}
}

// When every fact changes in a publication of its own, each source and each
// replayed commit names another snapshot. Together they hold each version of a
// fact once.
func TestHeldSnapshotsShareUnchangedFacts(t *testing.T) {
	const n = 12
	m := newManyFacts(t, n)
	m.publishAll(t)
	for i := 0; i < n; i++ {
		m.change(t, i, "2", "32265")
	}
	m.svc.mu.Lock()
	defer m.svc.mu.Unlock()
	snapshots, facts := map[*heldSnapshot]bool{}, map[*heldFact]bool{}
	hold := func(held *heldSnapshot) {
		snapshots[held] = true
		for _, fact := range held.facts {
			facts[fact] = true
		}
	}
	for _, held := range m.svc.basis {
		hold(held)
	}
	for _, commit := range m.svc.history {
		for _, held := range commit.Snapshots {
			hold(held)
		}
	}
	if len(m.svc.basis) != n || len(snapshots) != n+1 {
		t.Fatalf("%d sources and %d snapshots, want %d and one for each of the %d commits", len(m.svc.basis), len(snapshots), n, n+1)
	}
	if len(facts) != 2*n {
		t.Fatalf("%d facts are held, want the %d versions published", len(facts), 2*n)
	}
	if len(m.session.sources) != n {
		t.Fatalf("the session holds %d declarations of %d sources", len(m.session.sources), n)
	}
}

// A restart from the stored state holds the same snapshots, and they share the
// versions of a fact as those of the host that published them do.
func TestRestoredSnapshotsShareUnchangedFacts(t *testing.T) {
	const n = 8
	m := newManyFacts(t, n)
	store := loadStore(t, m.session.id)
	m.svc.BindRecovery(store)
	m.publishAll(t)
	// The order differs from that of the source keys, which the state is stored in.
	for _, i := range []int{5, 2, 7, 0, 3, 6, 1, 4} {
		m.change(t, i, "2", "32265")
	}
	restarted := newManyFacts(t, n)
	if err := restarted.svc.BindRecovery(store).Restore(context.Background(), store.Recovery()); err != nil {
		t.Fatal(err)
	}
	if got, want := textOf(t, restarted.svc.basis), textOf(t, m.svc.basis); got != want {
		t.Fatalf("held after the restart %s\nheld before it %s", got, want)
	}
	versions := func(svc *Service) int {
		facts := map[*heldFact]bool{}
		for _, held := range svc.basis {
			for _, fact := range held.facts {
				facts[fact] = true
			}
		}
		return len(facts)
	}
	// No source holds the snapshot from before the first change any more, and
	// with it left the first version of the fact that changed first.
	if got, want := versions(restarted.svc), versions(m.svc); got != want || want != 2*n-1 {
		t.Fatalf("%d facts are held after the restart and %d before it, want %d", got, want, 2*n-1)
	}
}

// rewrite changes every text and number that value reaches.
func rewrite(value reflect.Value) {
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			rewrite(value.Elem())
		}
	case reflect.Struct:
		for i := 0; i < value.NumField(); i++ {
			rewrite(value.Field(i))
		}
	case reflect.Slice:
		for i := 0; i < value.Len(); i++ {
			rewrite(value.Index(i))
		}
	case reflect.String:
		if value.CanSet() {
			value.SetString("changed")
		}
	}
}

func textOf(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// readBack is everything a reader gets of the asset after its publications.
func readBack(t *testing.T, m *manyFacts, cursor driver.Cursor, from []driver.Source) string {
	t.Helper()
	view, err := m.svc.CaptureView(context.Background(), driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	changes, err := m.svc.Resume(context.Background(), cursor, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	parts := []any{view.Members, view.Sources, changes.Commits}
	for _, source := range from {
		key := sources.KeyOf(driver.SourceRef{For: source.For, Producer: source.Producer, PathKey: source.PathKey})
		member, ok := view.Evals[key]
		if !ok {
			t.Fatalf("%s has no member view", source.PathKey)
		}
		parts = append(parts, member, m.svc.Element(source.For, view))
	}
	return textOf(t, parts)
}

// No caller can change what the host holds: not through the batch, the
// candidate, the source or the sample it staged, and not through a snapshot it
// was given, of a running or of a stopped source.
func TestCallersCannotChangeWhatAPublicationHolds(t *testing.T) {
	for _, test := range []struct{ stopped, declares bool }{{false, true}, {true, true}, {false, false}, {true, false}} {
		t.Run(fmt.Sprintf("stopped %t declares %t", test.stopped, test.declares), func(t *testing.T) {
			m := newManyFacts(t, 3)
			start := m.svc.cursorAt(0)
			m.publishAll(t)
			// The second commit is the one whose parts are changed below, so the
			// first commit and the sources of the other facts share with it.
			value := kelvinQuantity("32265", -2)
			fact, err := cloneValue(m.facts[1])
			if err != nil {
				t.Fatal(err)
			}
			fact.Revision, fact.Value = "2", &v1.Value{Kind: v1.ValueQuantity, Quantity: &value}
			sample, err := cloneValue(driver.Sample{From: m.source(1), Candidate: fact})
			if err != nil {
				t.Fatal(err)
			}
			declared, err := cloneValue(sample.From)
			if err != nil {
				t.Fatal(err)
			}
			// A session that did not declare the source itself, as after a
			// restart, has only the one of the sample.
			writer := openPlain(t, m.svc, "unit.one", "asset:one", "source:one", "epoch:one", "1")
			var batch v1.PublicationBatch
			commit(t, writer, func(b *v1.PublicationBatch) {
				b.FactUpserts = []v1.FactCandidate{fact}
				batch = *b
			}, func(tx *transaction) {
				if test.declares {
					if err := tx.DeclareSource(declared); err != nil {
						t.Fatal(err)
					}
				}
				if err := tx.StageSample(sample); err != nil {
					t.Fatal(err)
				}
			})
			if test.stopped {
				m.session.Fence()
			}
			from := []driver.Source{m.source(0), m.source(1), m.source(2)}
			want := readBack(t, m, start, from)
			if !strings.Contains(want, "32265") {
				t.Fatal("the published value is not read")
			}

			view, err := m.svc.CaptureView(context.Background(), driver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			cut, err := m.svc.Capture(context.Background(), driver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			changes, err := m.svc.Resume(context.Background(), start, driver.Filter{})
			if err != nil {
				t.Fatal(err)
			}
			for name, given := range map[string]any{
				"batch": &batch, "candidate": &fact, "sample": &sample, "source": &declared,
				"captured snapshots": &cut.Snapshots, "replayed commits": &changes.Commits,
			} {
				rewrite(reflect.ValueOf(given))
				if got := readBack(t, m, start, from); got != want {
					t.Errorf("a change of the %s after the publication is read back", name)
				}
			}
			for key, member := range view.Evals {
				rewrite(reflect.ValueOf(&member.Member.Facts))
				view.Evals[key] = member
			}
			// The view the caller changed is retained under its own reference.
			// What the sources and the history hold is read past it.
			m.svc.mu.Lock()
			defer m.svc.mu.Unlock()
			for key, held := range m.svc.basis {
				if strings.Contains(textOf(t, held), "changed") {
					t.Errorf("a change of a member view reaches the snapshot held for %s", key)
				}
			}
			for _, commit := range m.svc.history {
				if strings.Contains(textOf(t, commit.Snapshots), "changed") {
					t.Error("a change of a member view reaches the replay history")
				}
			}
		})
	}
}

// A pending operator link is given to the driver, which may change it.
func TestCallersCannotChangeAPublishedOperatorLink(t *testing.T) {
	svc := openService(t, newTestClock())
	session, err := svc.OpenSession(SessionSpec{
		Driver: testKind, Instance: "unit.op", Asset: "asset:op", Source: "source:op", Epoch: "epoch:op",
		Generation: "1", Graph: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := svc.operatorResource("resource:selected", life.EquipmentKind, "slot.selected")
	if err != nil {
		t.Fatal(err)
	}
	native := testEvidence("native-resource:binding:a")
	commit(t, session, func(b *v1.PublicationBatch) {
		b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "registry:op")}
		b.BindingUpserts = []v1.NativeBinding{bindingOf(session.spec, "binding:a", "native-resource:binding:a")}
		b.ResourceUpserts = []v1.Resource{selected}
		b.IdentityLinkUpserts = []v1.IdentityLink{linkOf(session.spec, "binding:a", "basis:a", nil)}
	}, nil)
	session.DeclareOperator(operatorDecl(native, "resource:selected"))
	carryOperator(t, session, nil, operatorPending(t, session, nil))
	want := textOf(t, svc.held)
	session.WithdrawOperator(native)
	tx, err := session.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	pending := tx.(*transaction).OperatorLinks(nil)
	if len(pending) != 1 || pending[0].State != v1.LinkWithdrawn {
		t.Fatalf("pending links %+v, want the withdrawal", pending)
	}
	rewrite(reflect.ValueOf(&pending))
	if got := textOf(t, svc.held); got != want {
		t.Fatalf("a change of a pending link reaches the held snapshot: %s", got)
	}
}

// A source of the session with a staged sample of an upserted candidate is
// admitted at the revision the batch committed, also when the sample names
// another one.
func TestStagedSampleOfAnotherRevisionAdmitsTheCommittedOne(t *testing.T) {
	m := newManyFacts(t, 2)
	m.publishAll(t)
	stale := m.facts[1]
	value := kelvinQuantity("32265", -2)
	m.facts[1].Revision, m.facts[1].Value = "2", &v1.Value{Kind: v1.ValueQuantity, Quantity: &value}
	commit(t, m.session, func(b *v1.PublicationBatch) { b.FactUpserts = m.facts[1:] }, func(tx *transaction) {
		if err := tx.StageSample(driver.Sample{From: m.source(1), Candidate: stale}); err != nil {
			t.Fatal(err)
		}
	})
	for _, entry := range m.svc.table.Entries() {
		want := v1.Uint64("1")
		if entry.Source.PathKey == "path.n0001" {
			want = "2"
		}
		if entry.Sample == nil || entry.Sample.Revision != want {
			t.Errorf("%s holds %+v, want revision %s", entry.Source.PathKey, entry.Sample, want)
		}
	}
}
