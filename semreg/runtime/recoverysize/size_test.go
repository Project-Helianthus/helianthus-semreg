// Package recoverysize holds the long run of a host with the file store. It
// publishes 1000 times, which under the race detector takes many minutes, so it
// is a test package of its own with its own time limit and not part of the tests
// of semreg/runtime. It uses the host as any host process does.
package recoverysize

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

const (
	kind  driver.DriverKind = "driver.growth"
	asset v1.AssetID        = "asset:kept"
	// keptEntries is how many of the latest entries the recovery file holds
	// beside the accepted state.
	keptEntries = 3
)

var now = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

// fixedClock does not move, so nothing a publication carries goes stale.
type fixedClock struct{}

func (fixedClock) Now() time.Time                         { return now }
func (fixedClock) Sample() (uint64, error)                { return 0, nil }
func (fixedClock) Anchor(sample uint64) ([]byte, error)   { return []byte(fmt.Sprint(sample)), nil }
func (fixedClock) Elapsed([]byte, uint64) (uint64, error) { return 0, nil }

// publisher is a driver of one instance with one fact. Its start publishes the
// fact unless silent is set; the test publishes it again through the session.
type publisher struct {
	silent  bool
	session driver.Session
	// batch is the one the start staged.
	batch v1.PublicationBatch
}

func (p *publisher) Descriptor() driver.Descriptor { return driver.Descriptor{} }
func (p *publisher) Plan(c driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{Driver: kind, Instance: driver.InstanceKey(c.Instance)}}, nil
}
func (p *publisher) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return p, nil
}
func (p *publisher) FenceWithdrawal() {}
func (p *publisher) Stop(context.Context) driver.CloseReport {
	return driver.CloseReport{Confirmed: true}
}

func evidence(label string) []v1.EvidenceRef {
	sum := sha256.Sum256([]byte(label))
	return []v1.EvidenceRef{{Owner: "owner.test", Kind: "evidence.test", Digest: v1.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.contract/v1", Access: v1.EvidenceAccessPublic, Redaction: v1.RedactionNone}}
}

// valueOf is the coefficient, in hundredths of a kelvin, of publication n.
func valueOf(n int) string { return strconv.Itoa(28001 + 10*(n%97)) }

func (p *publisher) Start(ctx context.Context, s driver.Session) error {
	p.session = s
	if p.silent {
		return nil
	}
	meta := thermal.New().(v1.PackMetadataProvider).Metadata()
	var op v1.OperationMetadata
	for _, candidate := range meta.Operations {
		if candidate.Ref.ID == "thermal.operation.set_temperature" {
			op = candidate
		}
	}
	var dimension v1.DefinitionID
	for _, field := range meta.Fields {
		if field.Ref.ID == op.Argument.ID {
			dimension = field.Dimension.ID
		}
	}
	catalog, err := graph.Embedded()
	if err != nil {
		return err
	}
	resourceKind, _ := catalog.ServiceSubjectKind(op.Service)
	class, _ := catalog.ResourceKindClass(resourceKind)
	zone := "resource:zone:kept"
	resourceID := v1.ResourceID(zone)
	anchor := v1.ResourceAnchor{Class: class, Basis: v1.AnchorOperatorSlot, Slot: &zone, Evidence: evidence("anchor")}
	if class == v1.AnchorComponent || class == v1.AnchorEpisode {
		parent := v1.ResourceID("resource:parent:kept")
		anchor.Parent = &parent
	}
	key := v1.FactKey{PackID: op.Ref.Pack.ID, PackVersion: op.Ref.Pack.Version, FactID: op.Argument.ID,
		Dimensions: []v1.Dimension{{ID: dimension, Value: v1.Value{Kind: v1.ValueText, Text: &zone}}}}
	binding := v1.NativeBindingID("binding:kept")
	// The host stamps the source, its epoch and the generation over these.
	epoch, generation, source := v1.SourceEpochID("placeholder"), v1.Uint64("1"), v1.SourceID("placeholder")
	wall := v1.TimePoint{UnixNanoseconds: v1.Int64(strconv.FormatInt(now.UnixNano(), 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
	value := v1.Quantity{Number: v1.Decimal{Coefficient: valueOf(1), Exponent10: -2}, Unit: "unit.kelvin"}
	fact := v1.FactCandidate{
		CandidateID: "candidate:observed:1", Key: key, Value: &v1.Value{Kind: v1.ValueQuantity, Quantity: &value},
		Quality: v1.Quality{Assertion: v1.AssertionObserved, Qualification: v1.QualificationQualified, Promotion: v1.PromotionPromoted,
			Validity: v1.ValidityGood, Availability: v1.AvailabilityAvailable, Freshness: v1.FreshnessFresh, Reasons: []v1.DefinitionID{}},
		Times:           v1.Times{ReceivedAt: wall, EvaluatedAt: wall},
		FreshnessPolicy: v1.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000000000", RetainForNS: "120000000000", MaxWallUncertaintyNS: "0"},
		BindingID:       &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
		Origin:   v1.OriginRef{OriginID: "origin:native", Kind: v1.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: evidence("origin")},
		Evidence: evidence("fact"), Revision: "1",
	}
	p.batch = v1.PublicationBatch{
		SourceUpserts: []v1.SourceDescriptor{{ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: evidence("registry")[0], StartedAt: wall, State: v1.SourceCurrent, Revision: "1"}},
		BindingUpserts: []v1.NativeBinding{{BindingID: binding, NativeResource: evidence("native")[0], State: v1.BindingCurrent, Revision: "1"}},
		ResourceUpserts: []v1.Resource{{ResourceID: resourceID, Kind: resourceKind, Anchor: anchor, State: v1.ResourceCurrent,
			Origin: v1.OriginRef{OriginID: "origin:operator:kept", Kind: v1.OriginOperator, Evidence: evidence("origin-resource")}, Revision: "1"}},
		IdentityLinkUpserts: []v1.IdentityLink{{BindingID: binding, State: v1.LinkQualified, Basis: evidence("link"), Revision: "1", Resource: &resourceID}},
		FactUpserts:         []v1.FactCandidate{fact},
		ObservedAt:          wall,
	}
	producer := s.Native().(interface{ Root() driver.NodeRef }).Root()
	return p.publish(ctx, p.batch, &driver.Source{For: driver.Element{Subject: driver.NodeRef{Bridge: producer.Bridge, ID: resourceID}, Key: key},
		Producer: producer, PathKey: "configuration", Priority: 10})
}

func (p *publisher) publish(ctx context.Context, batch v1.PublicationBatch, declared *driver.Source) error {
	tx, err := p.session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(batch); err != nil {
		_ = tx.Abort(ctx)
		return err
	}
	if declared != nil {
		if err := tx.DeclareSource(*declared); err != nil {
			_ = tx.Abort(ctx)
			return err
		}
	}
	return tx.Commit(ctx)
}

// next is publication n: the one fact with its next revision and value, and
// nothing that did not change.
func (p *publisher) next(n int) v1.PublicationBatch {
	fact := p.batch.FactUpserts[0]
	fact.Revision = v1.Uint64(strconv.Itoa(n))
	quantity := *fact.Value.Quantity
	quantity.Number.Coefficient = valueOf(n)
	fact.Value = &v1.Value{Kind: v1.ValueQuantity, Quantity: &quantity}
	return v1.PublicationBatch{FactUpserts: []v1.FactCandidate{fact}, ObservedAt: p.batch.ObservedAt}
}

func start(t *testing.T, dir string, p *publisher) {
	t.Helper()
	ctx := context.Background()
	host, err := runtime.OpenHost(ctx, life.Installation{
		Key: "installation.test", Bridge: "bridge.test", StateDir: dir, Clock: fixedClock{},
		Instances: []life.InstanceConfig{{Driver: kind, Instance: "growth.one", Enabled: true,
			Config: driver.Config{Instance: "growth.one", Enabled: true}, Asset: asset}},
	}, runtime.HostOptions{}, p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(ctx) })
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	if p.session == nil {
		t.Fatal("the instance did not start")
	}
}

// held is the value of the one fact as the session reads it.
func held(t *testing.T, p *publisher) string {
	t.Helper()
	cut, err := p.session.SemanticInput().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{asset}})
	if err != nil {
		t.Fatal(err)
	}
	if len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Facts) != 1 || len(cut.Snapshots[0].Facts[0].Candidates) != 1 {
		t.Fatalf("the asset does not hold its one fact: %+v", cut.Snapshots)
	}
	return cut.Snapshots[0].Facts[0].Candidates[0].Value.Quantity.Number.Coefficient
}

func directorySize(t *testing.T, dir string) int64 {
	t.Helper()
	var total int64
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

// copyState copies a running host's state directory, which is what a process
// that ended without closing leaves behind.
func copyState(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(to, relative), 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, relative), data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// recoveryFile is the part of the stored recovery payload the test reads.
type recoveryFile struct {
	State *struct {
		Assets []struct {
			Lanes []struct {
				State json.RawMessage `json:"state"`
			} `json:"lanes"`
		} `json:"assets"`
	} `json:"state"`
	Owners []struct {
		Records []json.RawMessage `json:"records"`
	} `json:"owners"`
}

// kept reads the recovery file of a copy of the state directory, and returns it
// with the number of entries it holds and the bytes they take.
func kept(t *testing.T, dir string) (file recoveryFile, entries int, size int64) {
	t.Helper()
	store, err := life.OpenFileStore(filepath.Join(copyState(t, dir), "lifecycle"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		store.Close()
		store.Release()
	}()
	if err := json.Unmarshal(store.Recovery().Payload, &file); err != nil {
		t.Fatal(err)
	}
	for _, owner := range file.Owners {
		entries += len(owner.Records)
	}
	raw, err := json.Marshal(file.Owners)
	if err != nil {
		t.Fatal(err)
	}
	// The store encodes the payload in base64.
	return file, entries, int64(len(raw)) * 4 / 3
}

func TestRecoveryStateDirectoryKeepsItsSize(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	p := &publisher{}
	start(t, dir, p)

	// The start published once.
	var sizeAt100 int64
	since := time.Now()
	for n := 2; n <= 1000; n++ {
		if err := p.publish(ctx, p.next(n), nil); err != nil {
			t.Fatalf("publication %d: %v", n, err)
		}
		switch n {
		case 10, 100, 1000:
			from := map[int]int{10: 2, 100: 11, 1000: 101}[n]
			t.Logf("publications %d to %d: %v each", from, n, time.Since(since)/time.Duration(n-from+1))
			since = time.Now()
		}
		if n == 100 {
			sizeAt100 = directorySize(t, dir)
		}
	}
	sizeAt1000 := directorySize(t, dir)

	file, entries, tail := kept(t, dir)
	t.Logf("state directory: %d bytes after 100 publications, %d after 1000; the %d kept entries take %d bytes",
		sizeAt100, sizeAt1000, entries, tail)
	if sizeAt1000 > sizeAt100+tail {
		t.Fatalf("the state directory grew from %d to %d bytes, more than the kept entries", sizeAt100, sizeAt1000)
	}
	if entries != keptEntries || file.State == nil || len(file.State.Assets) != 1 {
		t.Fatalf("the file holds %d entries and state %+v", entries, file.State)
	}
	// The one publisher's asset holds one state; the lane without it is empty.
	if lanes := file.State.Assets[0].Lanes; len(lanes) != 1 || lanes[0].State != nil {
		t.Fatalf("lanes of an asset with one publisher: %d", len(lanes))
	}

	image := copyState(t, dir)
	again := &publisher{silent: true}
	since = time.Now()
	start(t, image, again)
	t.Logf("open and start after 1000 publications: %v", time.Since(since))
	if got := held(t, again); got != valueOf(1000) {
		t.Fatalf("the restarted host holds %s, want %s", got, valueOf(1000))
	}
}
