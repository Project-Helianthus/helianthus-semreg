package life_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	hostedKind  driver.DriverKind = "driver.hosted"
	hostedAsset v1.AssetID        = "asset:hosted"
)

var hostedNow = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

type hostedClock struct{}

func (hostedClock) Now() time.Time                         { return hostedNow }
func (hostedClock) Sample() (uint64, error)                { return 0, nil }
func (hostedClock) Anchor(sample uint64) ([]byte, error)   { return []byte(fmt.Sprint(sample)), nil }
func (hostedClock) Elapsed([]byte, uint64) (uint64, error) { return 0, nil }

// hostedDriver publishes one binding when it starts and withdraws its last
// publication when it stops.
type hostedDriver struct {
	session driver.Session
	stopTx  driver.PublicationTransaction
	stopErr error
	stops   int
}

func (d *hostedDriver) Descriptor() driver.Descriptor { return driver.Descriptor{} }
func (d *hostedDriver) Plan(c driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{Driver: hostedKind, Instance: driver.InstanceKey(c.Instance)}}, nil
}
func (d *hostedDriver) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return d, nil
}

func hostedEvidence(label string) v1.EvidenceRef {
	sum := sha256.Sum256([]byte(label))
	return v1.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: v1.Digest("sha256:" + hex.EncodeToString(sum[:])),
		Contract: "test.contract/v1", Access: v1.EvidenceAccessPublic, Redaction: v1.RedactionNone}
}

func (d *hostedDriver) Start(ctx context.Context, s driver.Session) error {
	d.session = s
	wall := v1.TimePoint{UnixNanoseconds: v1.Int64(strconv.FormatInt(hostedNow.UnixNano(), 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
	tx, err := s.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	if err := tx.Stage(v1.PublicationBatch{
		SourceUpserts: []v1.SourceDescriptor{{ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: hostedEvidence("registry"), StartedAt: wall, State: v1.SourceCurrent, Revision: "1"}},
		BindingUpserts: []v1.NativeBinding{{BindingID: "binding:hosted", NativeResource: hostedEvidence("native"), State: v1.BindingCurrent, Revision: "1"}},
		ObservedAt:     wall,
	}); err != nil {
		_ = tx.Abort(ctx)
		return err
	}
	return tx.Commit(ctx)
}

func (d *hostedDriver) FenceWithdrawal() {}
func (d *hostedDriver) Stop(ctx context.Context) driver.CloseReport {
	d.stops++
	d.stopTx, d.stopErr = d.session.Publisher().Begin(ctx)
	if v1.ErrorIdentifier(d.stopErr) != v1.StaleDriverGeneration {
		return driver.CloseReport{Err: d.stopErr}
	}
	return driver.CloseReport{Confirmed: true}
}

// The session of a real host names the ordinary fence during a managed stop,
// and the host itself withdraws what the generation published.
func TestHostStopIdentifiesTheFencedPublication(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	instance := &hostedDriver{}
	ref := life.Ref{Driver: hostedKind, Instance: "hosted.one"}
	host, err := runtime.OpenHost(ctx, life.Installation{
		Key: "installation.test", Bridge: "bridge.test", StateDir: t.TempDir(), Clock: hostedClock{},
		Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Asset: hostedAsset,
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
	}, runtime.HostOptions{}, instance)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	if err := host.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	current := func() int {
		t.Helper()
		cut, err := host.Tree().SemanticInput(driver.Filter{}).Capture(ctx, driver.Filter{Assets: []v1.AssetID{hostedAsset}})
		if err != nil || len(cut.Snapshots) != 1 {
			t.Fatalf("capture has %d members, %v", len(cut.Snapshots), err)
		}
		n := 0
		for _, binding := range cut.Snapshots[0].Bindings {
			if binding.State == v1.BindingCurrent {
				n++
			}
		}
		return n
	}
	if n := current(); n != 1 {
		t.Fatalf("%d current bindings after the start, want one", n)
	}
	status, err := host.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.SetDesired(ctx, ref, life.MethodStop, status.DesiredRevision); err != nil {
		t.Fatal(err)
	}
	for {
		var changed <-chan struct{}
		status, changed, err = host.Watch(ref)
		if err != nil {
			t.Fatal(err)
		}
		if status.ObservedState == life.ObservedStopped || status.SafetyQuarantined {
			break
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("the instance did not stop: %+v", status)
		}
	}
	if status.ObservedState != life.ObservedStopped || status.SafetyQuarantined || instance.stops != 1 {
		t.Fatalf("status after %d stops = %+v", instance.stops, status)
	}
	if instance.stopTx != nil || v1.ErrorIdentifier(instance.stopErr) != v1.StaleDriverGeneration {
		t.Fatalf("begin during the stop = %v, %v", instance.stopTx, instance.stopErr)
	}
	if n := current(); n != 0 {
		t.Fatalf("%d bindings stay current; the host did not withdraw the generation", n)
	}
}
