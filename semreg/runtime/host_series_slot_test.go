package runtime

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

type seriesSlotExecutor struct {
	dispatches []driver.Dispatch
}

func (e *seriesSlotExecutor) Execute(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
	e.dispatches = append(e.dispatches, dispatch)
	return driver.Completion{}, nil
}

func TestHostSessionModifiesSeriesSlot(t *testing.T) {
	const (
		maximum    = "energy.series.slot_power_maximum"
		nominal    = "energy.series.slot_power_nominal"
		binding    = "binding:series"
		service    = "service:series"
		capability = "cap:series"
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
	pack := v1.PackRef{ID: "helianthus.pack.energy_management", Version: "1.0.0"}
	definition := func(id v1.DefinitionID) v1.DefinitionRef {
		return v1.DefinitionRef{Pack: pack, ID: id, Version: pack.Version}
	}
	quantity := func(value string, unit v1.DefinitionID) v1.Value {
		coefficient := strings.TrimRight(value, "0")
		return v1.Value{Kind: v1.ValueQuantity, Quantity: &v1.Quantity{Number: v1.Decimal{Coefficient: coefficient, Exponent10: int32(len(value) - len(coefficient))}, Unit: unit}}
	}
	producer := host.native.(interface{ Root() driver.NodeRef }).Root()
	resource := v1.ResourceID("resource:series:terminal")
	resourceText := string(resource)
	subject := driver.NodeRef{Bridge: producer.Bridge, ID: resource}
	evidence := []v1.EvidenceRef{testEvidence("series topology")}
	op := definition("energy.operation.modify_series_slot")
	route := func(field v1.DefinitionID, series, slot string) driver.SettingRoute {
		element := driver.Element{Subject: subject, Key: v1.FactKey{
			PackID: pack.ID, PackVersion: pack.Version, FactID: field,
			Dimensions: []v1.Dimension{
				{ID: "energy.dimension.series", Value: v1.Value{Kind: v1.ValueSymbol, Symbol: &v1.Symbol{Namespace: "energy.dimension.series", Token: series, Known: true}}},
				{ID: "energy.dimension.slot", Value: quantity(slot, "unit.one")},
				{ID: "energy.dimension.subject", Value: v1.Value{Kind: v1.ValueText, Text: &resourceText}},
			},
		}}
		return driver.SettingRoute{
			For: element, Owner: driver.SourceRef{For: element, Producer: producer, PathKey: "slot:" + slot},
			Operation: op, Route: operation.Route{
				BindingID: binding, ServiceInstance: service, CapabilityInstance: capability,
				SourceID: spec.Source, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			},
		}
	}
	maximumRoute := route(maximum, "consumption_limit_curve", "3")
	nominalRoute := route(nominal, "forecast", "7")
	batch, err := host.Prepare(func(batch *v1.PublicationBatch) {
		batch.BindingUpserts = []v1.NativeBinding{bindingOf(spec, binding, "series binding")}
		batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(spec, binding, "series identity", &resource)}
		batch.ResourceUpserts = []v1.Resource{{
			ResourceID: resource, Kind: "resource.terminal_unit", State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &resourceText, Evidence: evidence},
			Origin: v1.OriginRef{OriginID: "origin:test:series", Kind: v1.OriginOperator, Evidence: evidence},
		}}
		batch.ServiceUpserts = []v1.ServiceInstance{{
			InstanceID: service, AssetID: spec.Asset, Definition: definition("energy.service.subject"),
			BindingID: binding, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			Resource: &resource, Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1",
		}}
		batch.CapabilityUpserts = []v1.CapabilityInstance{{
			InstanceID: capability, AssetID: spec.Asset, Definition: definition("energy.capability.modify_series_slot"),
			ServiceInstance: service, BindingID: binding, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1",
			Constraints: []v1.TypedField{}, ActivationEvidence: evidence,
		}}
	})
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
	for _, owned := range []driver.SettingRoute{maximumRoute, nominalRoute} {
		if err := tx.DeclareSettingRoute(owned); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	maxOwner, nominalOwner := &seriesSlotExecutor{}, &seriesSlotExecutor{}
	for _, pair := range []struct {
		route driver.SettingRoute
		owner *seriesSlotExecutor
	}{{maximumRoute, maxOwner}, {nominalRoute, nominalOwner}} {
		stop, err := host.RegisterExecutor(pair.route, pair.owner)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
	}
	snap := assetSnap(t, rt.svc, spec.Asset)
	claims := stampRoute(spec, maximumRoute).Route
	request := driver.OperationRequest{
		AssetID: spec.Asset, BindingID: claims.BindingID, CapabilityInstanceID: claims.CapabilityInstance, Operation: op,
		ExpectedSemanticRevision: snap.Revisions.Semantic, ExpectedCapabilityRevision: snap.Revisions.Capabilities,
		ExpectedCapabilityInstanceRevision: "1", ExpectedDriverGeneration: spec.Generation, ExpectedSourceEpochID: spec.Epoch,
		Preconditions: []operation.Precondition{}, Timeout: 10 * time.Second,
	}
	duration := v1.TypedField{ID: "energy.series.slot_duration", Value: quantity("300", "unit.second")}
	maximumPower := v1.TypedField{ID: maximum, Value: quantity("2400", "unit.watt")}
	nominalPower := v1.TypedField{ID: nominal, Value: quantity("1200", "unit.watt")}
	ops := session.ScopedOperations()
	for _, tc := range []struct {
		name      string
		arguments []v1.TypedField
		selected  driver.SettingRoute
		value     v1.Value
		owner     *seriesSlotExecutor
	}{
		{"maximum", []v1.TypedField{duration, maximumPower}, maximumRoute, maximumPower.Value, maxOwner},
		{"nominal", []v1.TypedField{nominalPower}, nominalRoute, nominalPower.Value, nominalOwner},
		{"combined", []v1.TypedField{duration, maximumPower, nominalPower}, nominalRoute, nominalPower.Value, nominalOwner},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request.Arguments = tc.arguments
			if err := request.Validate(); err != nil {
				t.Fatal(err)
			}
			before := len(tc.owner.dispatches)
			total := len(maxOwner.dispatches) + len(nominalOwner.dispatches)
			result, err := ops.Invoke(ctx, request)
			if err != nil || len(tc.owner.dispatches) != before+1 || len(maxOwner.dispatches)+len(nominalOwner.dispatches) != total+1 {
				t.Fatalf("expected one dispatch to selected owner, result %+v, error %v", result, err)
			}
			got := tc.owner.dispatches[before]
			wantEffect := operation.ExpectedEffect{Rule: definition("energy.effect.modify_series_slot"),
				Fact: tc.selected.For.Key, Operator: v1.PredicateEqual, Expected: tc.value}
			if !reflect.DeepEqual(got.Request, request) || got.Route != claims || !reflect.DeepEqual(got.ExpectedEffect, wantEffect) {
				t.Fatalf("unexpected dispatch %+v, want request %+v route %+v effect %+v", got, request, claims, wantEffect)
			}
		})
	}
	wrongUnit := maximumPower
	wrongUnit.Value = quantity("2400", "unit.ampere")
	for _, tc := range []struct {
		name   string
		args   []v1.TypedField
		change func(*driver.OperationRequest)
		reason string
	}{
		{"missing power", []v1.TypedField{duration}, nil, call.ReasonMissingPrimary},
		{"wrong power unit", []v1.TypedField{duration, wrongUnit}, nil, "semantic.operation.reason.admission:invalid_value"},
		{"foreign asset", []v1.TypedField{duration, maximumPower}, func(r *driver.OperationRequest) { r.AssetID = "asset:foreign" }, call.ReasonUnavailable},
		{"foreign binding", []v1.TypedField{duration, maximumPower}, func(r *driver.OperationRequest) { r.BindingID = "binding:foreign" }, call.ReasonNoRoute},
		{"foreign capability", []v1.TypedField{duration, maximumPower}, func(r *driver.OperationRequest) { r.CapabilityInstanceID = "cap:foreign" }, call.ReasonCapabilityMissing},
		{"stale epoch", []v1.TypedField{duration, maximumPower}, func(r *driver.OperationRequest) { r.ExpectedSourceEpochID = "epoch:stale" }, "semantic.operation.reason.admission:stale_source_epoch"},
		{"stale generation", []v1.TypedField{duration, maximumPower}, func(r *driver.OperationRequest) { r.ExpectedDriverGeneration = "99" }, "semantic.operation.reason.admission:stale_driver_generation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := request
			req.Arguments = tc.args
			if tc.change != nil {
				tc.change(&req)
			}
			before := len(maxOwner.dispatches) + len(nominalOwner.dispatches)
			result, err := ops.Invoke(ctx, req)
			if err != nil || result.Delivery != operation.DeliveryNotSent || result.Reason != tc.reason ||
				len(maxOwner.dispatches)+len(nominalOwner.dispatches) != before {
				t.Fatalf("expected refusal %s without dispatch, result %+v, error %v", tc.reason, result, err)
			}
		})
	}
}
