package call_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/thermal"
)

const (
	settingKind     driver.DriverKind = "synth.setting"
	settingResource v1.ResourceID     = "resource:setting:synthetic"
)

// What the test driver does with a dispatch.
const (
	replyAcknowledge = "acknowledge"
	replyOldValue    = "read back the previous value"
	replyNewValue    = "read back the requested value"
)

func TestHostAdmitsANewThermalSettingAndConfirmsItByReadbackOnly(t *testing.T) {
	kelvin := func(centi string) v1.Value {
		return v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: centi, Exponent10: -2}, Unit: "unit.kelvin"}}
	}
	seconds := v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: "36", Exponent10: 2}, Unit: "unit.second"}}
	symbol := func(namespace v1.DefinitionID, token string) v1.Value {
		return v1.Value{Kind: v1.ValueSymbol, Symbol: &v1.Symbol{Namespace: namespace, Token: token, Known: true}}
	}
	argument := func(id v1.DefinitionID, value v1.Value) v1.TypedField { return v1.TypedField{ID: id, Value: value} }

	for _, tc := range []struct {
		operation v1.DefinitionID
		observed  v1.Value
		arguments []v1.TypedField
		// limits are the setting route's; outside is one value beyond them.
		limits  *driver.ValueLimits
		outside v1.Value
	}{
		{
			operation: "thermal.operation.set_dhw_temperature", observed: kelvin("32315"),
			arguments: []v1.TypedField{argument("thermal.setpoint.dhw_temperature_setpoint", kelvin("32815"))},
			limits:    &driver.ValueLimits{Min: kelvin("30315").Quantity, Max: kelvin("33315").Quantity, Origin: driver.LimitDeviceQuery, Evidence: []v1.EvidenceRef{syntheticEvidence("limits")}},
			outside:   kelvin("34315"),
		},
		{
			operation: "thermal.operation.set_zone_mode", observed: symbol("thermal.mode.zone", "auto"),
			arguments: []v1.TypedField{argument("thermal.mode.zone", symbol("thermal.mode.zone", "eco"))},
		},
		{
			operation: "thermal.operation.set_hold", observed: symbol("thermal.hold.state", "off"),
			arguments: []v1.TypedField{
				argument("thermal.hold.duration", seconds),
				argument("thermal.hold.setpoint", kelvin("29415")),
				argument("thermal.hold.state", symbol("thermal.hold.state", "on")),
			},
		},
	} {
		t.Run(string(tc.operation), func(t *testing.T) {
			ctx := context.Background()
			driverUnderTest := newSettingDriver(t, tc.operation, tc.observed, tc.limits)
			state := "UTC"
			site, err := host.Open(ctx, host.Config{
				InstallationKey: "installation.test", BridgeID: "bridge.test", StateDir: t.TempDir(), Calendar: &state,
				Instances: []host.InstanceConfig{{Kind: settingKind, Instance: "setting.one", Enabled: true, Options: json.RawMessage(`{}`)}},
			}, driverUnderTest)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = site.Close(context.Background()) })
			if err := site.Start(ctx); err != nil {
				t.Fatal(err)
			}
			if err := site.WaitInitial(ctx); err != nil {
				t.Fatal(err)
			}
			if driverUnderTest.startErr != nil {
				t.Fatal(driverUnderTest.startErr)
			}

			if tc.limits != nil {
				outside := []v1.TypedField{argument(driverUnderTest.op.Argument.ID, tc.outside)}
				result := driverUnderTest.invoke(t, outside)
				if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent ||
					!strings.HasPrefix(result.Reason, call.ReasonOutsideLimit) || len(driverUnderTest.dispatched) != 0 {
					t.Fatalf("outside the route limits: %+v, dispatches %d", result, len(driverUnderTest.dispatched))
				}
			}

			for i, step := range []struct {
				reply   string
				status  driver.OperationStatus
				outcome operation.Outcome
			}{
				{replyAcknowledge, call.StatusProtocolAck, operation.OutcomeAcknowledgedUnverified},
				{replyOldValue, call.StatusFailed, operation.OutcomeConflict},
				{replyNewValue, call.StatusReadbackConfirmed, operation.OutcomeApplied},
			} {
				driverUnderTest.reply = step.reply
				result := driverUnderTest.invoke(t, tc.arguments)
				if result.Status != step.status || result.KernelOutcome != step.outcome || result.Delivery != operation.DeliverySent {
					t.Fatalf("%s: %+v", step.reply, result)
				}
				if len(driverUnderTest.dispatched) != i+1 {
					t.Fatalf("%s: %d dispatches", step.reply, len(driverUnderTest.dispatched))
				}
				got := driverUnderTest.dispatched[i]
				if !reflect.DeepEqual(got.Request.Arguments, tc.arguments) {
					t.Fatalf("%s: executor got %#v", step.reply, got.Request.Arguments)
				}
				index := slices.IndexFunc(tc.arguments, func(f v1.TypedField) bool { return f.ID == driverUnderTest.op.Argument.ID })
				if !reflect.DeepEqual(got.ExpectedEffect.Expected, tc.arguments[index].Value) {
					t.Fatalf("%s: expected effect %#v", step.reply, got.ExpectedEffect)
				}
			}
		})
	}
}

// settingDriver is a synthetic factory and its one instance. It publishes one
// setting with an observed value and executes requests for it.
type settingDriver struct {
	op       v1.OperationMetadata
	observed v1.Value
	limits   *driver.ValueLimits
	reply    string
	// unconstrained publishes the capability without a constraint.
	unconstrained bool
	// kind is the subject kind, where the catalog names none for the service.
	kind v1.DefinitionID

	mu         sync.Mutex
	session    driver.Session
	key        v1.FactKey
	current    v1.CandidateID
	sequence   int
	dispatched []driver.Dispatch
	startErr   error
	unregister func()
}

func newSettingDriver(t *testing.T, id v1.DefinitionID, observed v1.Value, limits *driver.ValueLimits) *settingDriver {
	t.Helper()
	d := &settingDriver{observed: observed, limits: limits}
	metadata := thermal.Metadata()
	for _, op := range metadata.Operations {
		if op.Ref.ID == id {
			d.op = op
		}
	}
	if d.op.Ref.ID == "" {
		t.Fatalf("no operation %s", id)
	}
	for _, field := range metadata.Fields {
		if field.Ref == d.op.Argument {
			text := string(settingResource)
			d.key = v1.FactKey{PackID: d.op.Ref.Pack.ID, PackVersion: d.op.Ref.Pack.Version, FactID: field.Ref.ID,
				Dimensions: []v1.Dimension{{ID: field.Dimension.ID, Value: v1.Value{Kind: v1.ValueText, Text: &text}}}}
		}
	}
	return d
}

func (d *settingDriver) Descriptor() driver.Descriptor {
	return driver.Descriptor{Kinds: []driver.DriverKind{settingKind}}
}

func (d *settingDriver) Plan(c driver.Config) ([]driver.InstancePlan, error) {
	return []driver.InstancePlan{{Driver: settingKind, Instance: driver.InstanceKey(c.Instance)}}, nil
}

func (d *settingDriver) Construct(context.Context, driver.InstancePlan) (driver.Instance, error) {
	return d, nil
}

func (d *settingDriver) Start(ctx context.Context, s driver.Session) error {
	d.session = s
	d.startErr = d.publishSetting(ctx)
	return d.startErr
}

func (d *settingDriver) FenceWithdrawal() {}

func (d *settingDriver) Stop(context.Context) driver.CloseReport {
	if d.unregister != nil {
		d.unregister()
	}
	return driver.CloseReport{Confirmed: true}
}

func (d *settingDriver) publishSetting(ctx context.Context) error {
	catalog, err := graph.Embedded()
	if err != nil {
		return err
	}
	kind, _ := catalog.ServiceSubjectKind(d.op.Service)
	if d.kind != "" {
		kind = d.kind
	}
	class, _ := catalog.ResourceKindClass(kind)
	slot, resource := string(settingResource), settingResource
	anchor := v1.ResourceAnchor{Class: class, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: []v1.EvidenceRef{syntheticEvidence("anchor")}}
	if class == v1.AnchorComponent || class == v1.AnchorEpisode {
		parent := v1.ResourceID("resource:parent:synthetic")
		anchor.Parent = &parent
	}
	producer := d.session.Native().(interface{ Root() driver.NodeRef }).Root()
	element := driver.Element{Subject: driver.NodeRef{Bridge: producer.Bridge, ID: settingResource}, Key: d.key}
	route := driver.SettingRoute{
		For: element, Operation: d.op.Ref, Owner: driver.SourceRef{For: element, Producer: producer, PathKey: "configuration"},
		Route:  operation.Route{CapabilityInstance: "cap:setting", ServiceInstance: "service:setting", BindingID: "binding:setting"},
		Limits: d.limits,
	}
	if d.unregister, err = d.session.RegisterExecutor(route, d); err != nil {
		return err
	}
	d.current = "candidate:setting:1"
	now := time.Now()
	tx, err := d.session.Publisher().Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Abort(ctx)
	if err := tx.Stage(v1.PublicationBatch{
		SourceUpserts: []v1.SourceDescriptor{{ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1",
			RegistryEvidence: syntheticEvidence("registry"), StartedAt: wallTime(now.Add(-time.Second)), State: v1.SourceCurrent, Revision: "1"}},
		BindingUpserts: []v1.NativeBinding{{BindingID: "binding:setting", NativeResource: syntheticEvidence("native"), State: v1.BindingCurrent, Revision: "1"}},
		ResourceUpserts: []v1.Resource{{ResourceID: settingResource, Kind: kind, Anchor: anchor, State: v1.ResourceCurrent, Revision: "1",
			Origin: v1.OriginRef{OriginID: "origin:operator:setting", Kind: v1.OriginOperator, Evidence: []v1.EvidenceRef{syntheticEvidence("origin")}}}},
		IdentityLinkUpserts: []v1.IdentityLink{{BindingID: "binding:setting", Resource: &resource, State: v1.LinkQualified, Basis: []v1.EvidenceRef{syntheticEvidence("link")}, Revision: "1"}},
		ServiceUpserts: []v1.ServiceInstance{{InstanceID: "service:setting", Definition: d.op.Service, BindingID: "binding:setting", Resource: &resource,
			Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1"}},
		CapabilityUpserts: []v1.CapabilityInstance{{InstanceID: "cap:setting", ServiceInstance: "service:setting", Definition: d.op.Capability, BindingID: "binding:setting",
			Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable,
			Constraints:        d.constraints(),
			ActivationEvidence: []v1.EvidenceRef{syntheticEvidence("activation")}, Revision: "1"}},
		FactUpserts: []v1.FactCandidate{d.fact(d.current, d.observed, now)},
		ObservedAt:  wallTime(now),
	}); err != nil {
		return err
	}
	if err := tx.DeclareSource(driver.Source{For: element, Producer: producer, PathKey: "configuration", Priority: 10}); err != nil {
		return err
	}
	if err := tx.DeclareSettingRoute(route); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (d *settingDriver) constraints() []v1.TypedField {
	if d.unconstrained {
		return []v1.TypedField{}
	}
	return []v1.TypedField{{ID: d.op.Argument.ID, Value: d.observed}}
}

func (d *settingDriver) fact(id v1.CandidateID, value v1.Value, at time.Time) v1.FactCandidate {
	binding, epoch, generation, source := v1.NativeBindingID("binding:setting"), v1.SourceEpochID("placeholder"), v1.Uint64("1"), v1.SourceID("placeholder")
	return v1.FactCandidate{
		CandidateID: id, Key: d.key, Value: &value,
		Quality:         v1.Quality{Assertion: v1.AssertionObserved, Qualification: v1.QualificationQualified, Promotion: v1.PromotionPromoted, Validity: v1.ValidityGood, Availability: v1.AvailabilityAvailable, Freshness: v1.FreshnessFresh, Reasons: []v1.DefinitionID{}},
		Times:           v1.Times{ReceivedAt: wallTime(at), EvaluatedAt: wallTime(at)},
		FreshnessPolicy: v1.FreshnessPolicy{PolicyID: "policy:fresh", Version: "1.0.0", FreshForNS: "30000000000", RetainForNS: "120000000000", MaxWallUncertaintyNS: "0"},
		BindingID:       &binding, SourceEpochID: &epoch, DriverGeneration: &generation,
		Origin:   v1.OriginRef{OriginID: "origin:native", Kind: v1.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []v1.EvidenceRef{syntheticEvidence("observation")}},
		Evidence: []v1.EvidenceRef{syntheticEvidence(string(id))}, Revision: "1",
	}
}

// invoke builds the request from a fresh capture and sends it through the
// instance's own operation scope.
func (d *settingDriver) invoke(t *testing.T, arguments []v1.TypedField) driver.OperationResult {
	t.Helper()
	ctx := context.Background()
	cut, err := d.session.SemanticInput().Capture(ctx, driver.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, snap := range cut.Snapshots {
		if len(snap.Capabilities) != 1 || len(snap.Bindings) != 1 {
			continue
		}
		capability, binding := snap.Capabilities[0], snap.Bindings[0]
		result, err := d.session.ScopedOperations().Invoke(ctx, driver.OperationRequest{
			AssetID: snap.AssetID, BindingID: binding.BindingID, CapabilityInstanceID: capability.InstanceID, Operation: d.op.Ref,
			Arguments:                          append([]v1.TypedField(nil), arguments...),
			ExpectedSemanticRevision:           snap.Revisions.Semantic,
			ExpectedCapabilityRevision:         snap.Revisions.Capabilities,
			ExpectedCapabilityInstanceRevision: capability.Revision,
			ExpectedDriverGeneration:           binding.DriverGeneration,
			ExpectedSourceEpochID:              binding.SourceEpochID,
			Preconditions:                      []operation.Precondition{}, Timeout: 20 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	t.Fatalf("the setting is not in the capture: %+v", cut.Snapshots)
	return driver.OperationResult{}
}

// Execute acknowledges, and in the readback replies also publishes a value and
// returns it as the readback. It always claims that the value was applied; the
// outcome is the router's to derive.
func (d *settingDriver) Execute(ctx context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.dispatched = append(d.dispatched, dispatch)
	evidence := []v1.EvidenceRef{syntheticEvidence("dispatch")}
	started := v1.EvaluationContext{EvaluatedAt: dispatch.AdmittedAt, EvaluateMonotonic: v1.MonotonicPoint{ClockEpochID: "clock-epoch:executor", Nanoseconds: "1"}}
	completion := driver.Completion{
		Outcome:         operation.OutcomeApplied,
		Dispatch:        &operation.DispatchEvidence{AttemptID: "attempt:setting", Started: started, Completed: &started, Delivery: operation.DeliverySent, PossibleSideEffect: true, Evidence: evidence},
		Acknowledgement: &operation.Acknowledgement{State: operation.AckAccepted, At: dispatch.AdmittedAt, Evidence: evidence},
		OutcomeEvidence: evidence,
	}
	if d.reply == replyAcknowledge {
		return completion, nil
	}
	value, relation := d.observed, operation.ReadbackContradicts
	if d.reply == replyNewValue {
		value, relation = dispatch.ExpectedEffect.Expected, operation.ReadbackConfirms
	}
	// The receipt has to follow the completion on the wall clock.
	time.Sleep(time.Millisecond)
	now := time.Now()
	old := d.current
	d.sequence++
	d.current = v1.CandidateID("candidate:setting:readback:" + strconv.Itoa(d.sequence))
	tx, err := d.session.Publisher().Begin(ctx)
	if err != nil {
		return driver.Completion{}, err
	}
	defer tx.Abort(ctx)
	if err := tx.Stage(v1.PublicationBatch{
		FactUpserts: []v1.FactCandidate{d.fact(d.current, value, now)}, FactWithdrawals: []v1.CandidateID{old}, ObservedAt: wallTime(now),
	}); err != nil {
		return driver.Completion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return driver.Completion{}, err
	}
	cut, err := d.session.SemanticInput().Capture(ctx, driver.Filter{})
	if err != nil {
		return driver.Completion{}, err
	}
	for _, snap := range cut.Snapshots {
		for _, envelope := range snap.Facts {
			for _, candidate := range envelope.Candidates {
				if !strings.HasPrefix(string(candidate.CandidateID), string(d.current)) {
					continue
				}
				completion.ReadbackSnapshot = &snap
				completion.Readback = &operation.Readback{
					SnapshotID: snap.SnapshotID, Revisions: snap.Revisions, CandidateID: candidate.CandidateID, CandidateRevision: candidate.Revision,
					BindingID: dispatch.Route.BindingID, SourceID: dispatch.Route.SourceID, SourceEpochID: dispatch.Route.SourceEpochID, DriverGeneration: dispatch.Route.DriverGeneration,
					Relation: relation, Evidence: evidence,
					Evaluation: v1.EvaluationContext{EvaluatedAt: snap.EvaluatedAt, EvaluateMonotonic: snap.EvaluateMonotonic},
				}
			}
		}
	}
	return completion, nil
}

func wallTime(at time.Time) v1.TimePoint {
	return v1.TimePoint{UnixNanoseconds: v1.Int64(strconv.FormatInt(at.UnixNano(), 10)), ClockID: "clock.utc", UncertaintyNS: "0"}
}

func syntheticEvidence(label string) v1.EvidenceRef {
	sum := sha256.Sum256([]byte("setting admission test " + label))
	return v1.EvidenceRef{Owner: "owner.test", Kind: "evidence.test", Digest: v1.Digest("sha256:" + hex.EncodeToString(sum[:])), Contract: "test.contract/v1", Access: v1.EvidenceAccessPublic, Redaction: v1.RedactionNone}
}
