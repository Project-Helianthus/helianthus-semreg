package runtime

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type zoneExecutor func(context.Context, driver.Dispatch) (driver.Completion, error)

func (e zoneExecutor) Execute(ctx context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
	return e(ctx, dispatch)
}

func TestHostSessionAdmitsAndConfirmsSelectedZoneSetpoint(t *testing.T) {
	const (
		field      = "thermal.setpoint.temperature_setpoint"
		binding    = "binding:b"
		service    = "service:zone"
		capability = "cap:zone"
	)
	ctx := context.Background()
	rt, ref := openBinder(t, binderFactory{})
	status, err := rt.Snapshot(ref)
	if err != nil {
		t.Fatal(err)
	}
	session, err := rt.pub.OpenSession(ctx, life.LifecycleCorrelation{InstanceID: ref.ID(), Epoch: status.Epoch, Generation: status.Generation})
	if err != nil {
		t.Fatal(err)
	}
	host := session.(*hostSession)
	spec := host.spec
	zone := "resource:zone:binder"
	resource := v1.ResourceID(zone)
	pack := v1.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	definition := func(id v1.DefinitionID) v1.DefinitionRef {
		return v1.DefinitionRef{Pack: pack, ID: id, Version: pack.Version}
	}
	temperature := func(coefficient string) v1.Value {
		q := kelvinQuantity(coefficient, -2)
		return v1.Value{Kind: v1.ValueQuantity, Quantity: &q}
	}
	observed, selected := temperature("29315"), temperature("29465")
	step := kelvinQuantity("5", -1)
	evidence := []v1.EvidenceRef{testEvidence("zone configuration")}
	producer := host.native.(interface{ Root() driver.NodeRef }).Root()
	key := v1.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: field,
		Dimensions: []v1.Dimension{{ID: "thermal.dimension.zone", Value: v1.Value{Kind: v1.ValueText, Text: &zone}}}}
	element := driver.Element{Subject: driver.NodeRef{Bridge: producer.Bridge, ID: resource}, Key: key}
	route := driver.SettingRoute{
		For: element, Owner: driver.SourceRef{For: element, Producer: producer, PathKey: "configuration"},
		Operation: definition("thermal.operation.set_temperature"),
		Route: operation.Route{BindingID: binding, ServiceInstance: service, CapabilityInstance: capability,
			SourceID: spec.Source, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation},
		Limits: &driver.ValueLimits{Min: temperature("28815").Quantity, Max: temperature("29815").Quantity,
			Step: &step, Origin: driver.LimitDeviceQuery, Evidence: evidence},
	}
	publish := func(mutate func(*v1.PublicationBatch), setting *driver.SettingRoute) {
		t.Helper()
		batch, err := host.Prepare(mutate)
		if err != nil {
			t.Fatal(err)
		}
		tx, err := session.Publisher().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Stage(batch); err != nil {
			t.Fatal(err)
		}
		if setting != nil {
			if err := tx.DeclareSettingRoute(*setting); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	publish(func(batch *v1.PublicationBatch) {
		batch.ServiceUpserts = []v1.ServiceInstance{{
			InstanceID: service, AssetID: spec.Asset, Definition: definition("thermal.service.zone"),
			BindingID: binding, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			Resource: &resource, Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1",
		}}
		batch.CapabilityUpserts = []v1.CapabilityInstance{{
			InstanceID: capability, AssetID: spec.Asset, Definition: definition("thermal.capability.set_temperature"),
			ServiceInstance: service, BindingID: binding, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1",
			Constraints: []v1.TypedField{{ID: field, Value: observed}}, ActivationEvidence: evidence,
		}}
	}, &route)
	snap := assetSnap(t, rt.svc, spec.Asset)
	claims := stampRoute(spec, route).Route
	request := driver.OperationRequest{
		AssetID: spec.Asset, BindingID: claims.BindingID, CapabilityInstanceID: claims.CapabilityInstance, Operation: route.Operation,
		ExpectedSemanticRevision: snap.Revisions.Semantic, ExpectedCapabilityRevision: snap.Revisions.Capabilities,
		ExpectedCapabilityInstanceRevision: "1", ExpectedDriverGeneration: spec.Generation, ExpectedSourceEpochID: spec.Epoch,
		Preconditions: []operation.Precondition{}, Timeout: 10 * time.Second,
		Arguments: []v1.TypedField{{ID: field, Value: selected}},
	}
	calls := 0
	stop, err := host.RegisterExecutor(route, zoneExecutor(func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
		calls++
		wantEffect := operation.ExpectedEffect{Rule: definition("thermal.effect.set_temperature"),
			Fact: key, Operator: v1.PredicateEqual, Expected: selected}
		if dispatch.Route != claims || !reflect.DeepEqual(dispatch.Request, request) || !reflect.DeepEqual(dispatch.ExpectedEffect, wantEffect) {
			t.Fatalf("unexpected zone dispatch %+v", dispatch)
		}
		clock := rt.svc.clock.(*testClock)
		clock.advance(time.Second)
		received := clock.Now()
		candidate := observedFact(spec, "candidate:zone-readback", binding, "1", "29465", received, 100)
		candidate.Key = key
		publish(func(batch *v1.PublicationBatch) {
			batch.ObservedAt = wallPoint(received)
			batch.FactWithdrawals = []v1.CandidateID{"candidate:observed:1"}
			batch.FactUpserts = []v1.FactCandidate{candidate}
		}, nil)
		after := assetSnap(t, rt.svc, spec.Asset)
		dispatchTime := v1.EvaluationContext{EvaluatedAt: dispatch.AdmittedAt, EvaluateMonotonic: monoNS(99)}
		return driver.Completion{
			Outcome: operation.OutcomeApplied, OutcomeEvidence: evidence,
			Dispatch: &operation.DispatchEvidence{AttemptID: "attempt:zone", Started: dispatchTime, Completed: &dispatchTime,
				Delivery: operation.DeliverySent, PossibleSideEffect: true, Evidence: evidence},
			Acknowledgement:  &operation.Acknowledgement{State: operation.AckAccepted, At: dispatch.AdmittedAt, Evidence: evidence},
			ReadbackSnapshot: &after,
			Readback: &operation.Readback{SnapshotID: after.SnapshotID, Revisions: after.Revisions,
				CandidateID: v1.CandidateID(scopedID(spec, string(candidate.CandidateID))), CandidateRevision: candidate.Revision,
				BindingID: claims.BindingID, SourceID: spec.Source, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
				Relation:   operation.ReadbackConfirms,
				Evaluation: v1.EvaluationContext{EvaluatedAt: wallPoint(received), EvaluateMonotonic: monoNS(101)}, Evidence: evidence},
		}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	for _, tc := range []struct {
		name   string
		mutate func(*driver.OperationRequest)
	}{
		{"stale generation", func(r *driver.OperationRequest) { r.ExpectedDriverGeneration = "99" }},
		{"wrong field", func(r *driver.OperationRequest) { r.Arguments[0].ID = "thermal.setpoint.occupied_heating" }},
		{"wrong unit", func(r *driver.OperationRequest) {
			r.Arguments[0].Value = temperature("29465")
			r.Arguments[0].Value.Quantity.Unit = "unit.one"
		}},
		{"below minimum", func(r *driver.OperationRequest) { r.Arguments[0].Value = temperature("28765") }},
		{"above maximum", func(r *driver.OperationRequest) { r.Arguments[0].Value = temperature("29865") }},
		{"off step", func(r *driver.OperationRequest) { r.Arguments[0].Value = temperature("29466") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := request
			invalid.Arguments = append([]v1.TypedField(nil), request.Arguments...)
			tc.mutate(&invalid)
			result, err := session.ScopedOperations().Invoke(ctx, invalid)
			if err != nil || result.Delivery != operation.DeliveryNotSent || result.KernelOutcome != operation.OutcomeRejected || calls != 0 {
				t.Fatalf("expected refusal without dispatch, got %+v and %v, calls %d", result, err, calls)
			}
		})
	}
	result, err := session.ScopedOperations().Invoke(ctx, request)
	if err != nil || result.KernelOutcome != operation.OutcomeApplied || result.ReadbackRelation != operation.ReadbackConfirms || calls != 1 {
		t.Fatalf("expected applied with confirming readback, got %+v and %v, calls %d", result, err, calls)
	}
}
