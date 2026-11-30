package call

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

func TestEVSEPhaseOperationSelectsBooleanEffect(t *testing.T) {
	for _, role := range []string{"allocated", "recommended"} {
		t.Run(role, func(t *testing.T) {
			current := semreg.DefinitionID("evse.limit." + role + "_current_phase")
			active := current + "_active"
			ref := semreg.DefinitionRef{Pack: evse.New().Pack(), ID: semreg.DefinitionID("evse.operation.set_" + role + "_current_phase"), Version: "1.0.0"}
			sel, refusal := selectCase(driver.OperationRequest{Operation: ref, Arguments: []semreg.TypedField{
				{ID: current, Value: ampere("0")},
				{ID: active, Value: booleanValue(true)},
			}})
			if refusal != nil || sel.Release || sel.Operation.Argument.ID != active || !reflect.DeepEqual(sel.Value, booleanValue(true)) {
				t.Fatalf("selection %#v, refusal %#v", sel, refusal)
			}
		})
	}
}

type phaseTarget struct {
	Service  semreg.DefinitionRef
	Resource struct {
		AssetID string `json:"asset_id"`
		ID      string `json:"resource_id"`
	}
}

type phaseVector struct {
	ID        string
	Operation semreg.DefinitionID
	Input     struct {
		Target    phaseTarget
		Arguments json.RawMessage
		Readback  *struct {
			Target           phaseTarget
			QualifiedCurrent bool `json:"qualified_current"`
			Fields           []semreg.TypedField
		}
	}
	Expect struct {
		Error       string
		StateEffect string `json:"state_effect"`
	}
}

func phaseSpec(role string, current semreg.Value) publishSpec {
	return publishSpec{
		name: role, validator: evse.New(), operation: semreg.DefinitionID("evse.operation.set_" + role + "_current_phase"),
		resource: "resource:phase:1", asset: "asset:evse", value: booleanValue(false),
		constraints: []semreg.TypedField{{ID: semreg.DefinitionID("evse.limit." + role + "_current_phase"), Value: current}},
	}
}

func TestEVSEPhaseCurrentVectorsThroughScopedOwner(t *testing.T) {
	raw, err := os.ReadFile("../../../fixtures/v1/evse-pack-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Vectors []phaseVector `json:"phase_current_vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Vectors) != 38 {
		t.Fatalf("phase vectors = %d, want 38", len(fixture.Vectors))
	}
	for _, vector := range fixture.Vectors {
		t.Run(vector.ID, func(t *testing.T) {
			role, _, _ := strings.Cut(vector.ID, "-")
			spec := phaseSpec(role, ampere("16"))
			spec.resource = semreg.ResourceID("resource:" + vector.Input.Target.Resource.ID)
			spec.asset = semreg.AssetID("asset:" + vector.Input.Target.Resource.AssetID)
			phaseOperation := semreg.DefinitionRef{Pack: evse.New().Pack(), ID: vector.Operation, Version: "1.0.0"}
			stateID := spec.constraints[0].ID + "_active"
			var arguments []semreg.TypedField
			if err := json.Unmarshal(vector.Input.Arguments, &arguments); err != nil {
				if vector.Expect.Error != "phase state must be boolean" {
					t.Fatal(err)
				}
				return
			}
			sort.SliceStable(arguments, func(i, j int) bool { return arguments[i].ID < arguments[j].ID })
			args := indexArgs(arguments)
			state := args[stateID].Value
			current := args[spec.constraints[0].ID].Value
			if state.Boolean != nil && *state.Boolean && current.Quantity != nil && vector.Expect.Error == "" {
				spec.constraints[0].Value = current
			}
			if vector.Input.Target.Service.ID == "evse.service.connector" {
				spec = evseSpec(ampere("16"))
			}
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			before := rig.plant.snapshot
			request := rig.plant.request(arguments, 20*time.Second)
			request.Operation = phaseOperation
			var later semreg.Snapshot
			if read := vector.Input.Readback; read != nil {
				later = publishPhaseReadback(t, rig, read.Target, read.Fields, read.QualifiedCurrent)
				rig.use([]driver.SettingRoute{rig.plant.settingRoute(nil)}, before)
				rig.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
					index := len(read.Fields) - 1
					return readbackCompletion(dispatch, later, semreg.CandidateID("candidate:phase-readback:"+itoa(index)), "2",
						rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
				}
			}
			result, err := rig.router.ScopeOf(rig.scope).Invoke(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if vector.Expect.Error != "" {
				reasons := map[string]string{
					"phase service required":            ReasonRouteMismatch,
					"phase state required":              ReasonMissingPrimary,
					"active phase current required":     "semantic.operation.reason.admission:invalid_value",
					"phase state must be boolean":       "semantic.operation.reason.admission:invalid_value",
					"phase current outside field range": "semantic.operation.reason.admission:bounds_exceeded",
					"phase current must be in amperes":  "semantic.operation.reason.admission:invalid_value",
					"undeclared phase field":            ReasonUndeclaredParameter,
					"duplicate phase field":             ReasonDuplicateArgument,
				}
				assertIdle(t, rig.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, reasons[vector.Expect.Error])
				return
			}
			calls, sends := rig.exec.counts()
			dispatch := rig.exec.last
			wantEffect := operation.ExpectedEffect{
				Rule: semreg.DefinitionRef{Pack: phaseOperation.Pack, ID: semreg.DefinitionID("evse.effect.set_" + role + "_current_phase"), Version: "1.0.0"},
				Fact: semreg.FactKey{PackID: phaseOperation.Pack.ID, PackVersion: phaseOperation.Pack.Version,
					FactID: stateID, Dimensions: []semreg.Dimension{textDim("evse.dimension.phase", string(spec.resource))}},
				Operator: semreg.PredicateEqual, Expected: state,
			}
			if calls != 1 || sends != 1 || dispatch.Request.Operation != phaseOperation ||
				!reflect.DeepEqual(dispatch.Request.Arguments, arguments) ||
				dispatch.Route != rig.plant.settingRoute(nil).Route || !reflect.DeepEqual(dispatch.ExpectedEffect, wantEffect) {
				t.Fatalf("calls %d sends %d dispatch %#v", calls, sends, dispatch)
			}
			assertPhaseResult(t, result, vector.Expect.StateEffect)
		})
	}
}

func publishPhaseReadback(t *testing.T, rig *rig, target phaseTarget, fields []semreg.TypedField, qualified bool) semreg.Snapshot {
	t.Helper()
	p := rig.plant
	wall := rig.now.Add(3 * time.Second)
	resource := semreg.ResourceID("resource:" + target.Resource.ID)
	candidates := make([]semreg.FactCandidate, 0, len(fields))
	for index, field := range fields {
		key := p.argumentFact
		key.FactID = field.ID
		key.Dimensions = []semreg.Dimension{textDim("evse.dimension.phase", string(resource))}
		c := p.candidate(key, field.Value, wall, "9000", "candidate:phase-readback:"+itoa(index), "2")
		if !qualified {
			c.Quality.Qualification = semreg.QualificationCandidate
			c.Quality.Promotion = semreg.PromotionUnpromoted
		}
		candidates = append(candidates, c)
	}
	p.sequence++
	batch := p.batch("batch:phase-readback", itoa(p.sequence), string(p.snapshot.Revisions.Semantic), wall, "9000", candidates, semreg.ServiceInstance{}, semreg.CapabilityInstance{}, false)
	if resource != p.resource {
		other := p.resources[1]
		other.ResourceID = resource
		slot := string(resource)
		other.Anchor.Slot = &slot
		batch.ResourceUpserts = []semreg.Resource{other}
		relation := p.relations[0]
		relation.To = resource
		batch.RelationUpserts = []semreg.RelationInstance{relation}
	}
	for _, c := range candidates {
		if reflect.DeepEqual(c.Key, p.argumentFact) {
			batch.FactWithdrawals = []semreg.CandidateID{"candidate:primary"}
		}
	}
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	snapshot := p.apply(batch, "9000")
	for _, want := range candidates {
		got, _, found := findCandidate(snapshot, want.CandidateID)
		if !found || !reflect.DeepEqual(got, want) {
			t.Fatalf("readback observation %#v, want %#v", got, want)
		}
	}
	return snapshot
}

func assertPhaseResult(t *testing.T, result driver.OperationResult, effect string) {
	t.Helper()
	status, outcome := StatusProtocolAck, operation.OutcomeAcknowledgedUnverified
	var relation operation.ReadbackRelation
	switch effect {
	case "confirms":
		status, outcome, relation = StatusReadbackConfirmed, operation.OutcomeApplied, operation.ReadbackConfirms
	case "contradicts":
		status, outcome, relation = StatusFailed, operation.OutcomeConflict, operation.ReadbackContradicts
	case "unknown":
		if result.ReadbackRelation != "" && result.ReadbackRelation != operation.ReadbackInconclusive {
			t.Fatalf("unverified state reported readback relation %s", result.ReadbackRelation)
		}
	default:
		t.Fatalf("unknown vector effect %q", effect)
	}
	if result.Status != status || result.KernelOutcome != outcome || result.Delivery != operation.DeliverySent ||
		(relation != "" && result.ReadbackRelation != relation) {
		t.Fatalf("effect %s produced %#v", effect, result)
	}
}

func phaseArguments(role string, active bool, current semreg.Value) []semreg.TypedField {
	id := semreg.DefinitionID("evse.limit." + role + "_current_phase")
	return []semreg.TypedField{{ID: id, Value: current}, {ID: id + "_active", Value: booleanValue(active)}}
}

func TestEVSEPhaseRefusesUnqualifiedRoute(t *testing.T) {
	tests := []struct {
		name   string
		edit   func(*driver.OperationRequest, *driver.SettingRoute, *semreg.Snapshot)
		status driver.OperationStatus
		reason string
	}{
		{"missing capability", func(req *driver.OperationRequest, _ *driver.SettingRoute, _ *semreg.Snapshot) {
			req.CapabilityInstanceID = "cap:missing"
		}, StatusUnavailable, ReasonCapabilityMissing},
		{"wrong role capability", func(_ *driver.OperationRequest, _ *driver.SettingRoute, snap *semreg.Snapshot) {
			capability := &snap.Capabilities[0]
			capability.Definition.ID = "evse.capability.set_recommended_current_phase"
			capability.Constraints[0].ID = "evse.limit.recommended_current_phase"
		}, StatusFailed, "semantic.operation.reason.admission:ambiguous_route"},
		{"unqualified phase capability", func(_ *driver.OperationRequest, _ *driver.SettingRoute, snap *semreg.Snapshot) {
			snap.Capabilities[0].Qualification = semreg.QualificationCandidate
		}, StatusFailed, "semantic.operation.reason.admission:capability_not_qualified"},
		{"missing connector phase", func(_ *driver.OperationRequest, _ *driver.SettingRoute, snap *semreg.Snapshot) {
			snap.Relations = nil
		}, StatusFailed, ReasonRouteMismatch},
		{"wrong owner producer", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.Owner.Producer.ID = "resource:unrelated-owner"
		}, StatusFailed, ReasonRouteMismatch},
		{"wrong owner bridge", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.Owner.Producer.Bridge = "bridge:other"
		}, StatusFailed, ReasonRouteMismatch},
		{"wrong owner path", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.Owner.PathKey = "other-setting"
		}, StatusFailed, ReasonRouteMismatch},
		{"wrong subject", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Subject.ID = "resource:different-phase"
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
		{"wrong setting", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Key.FactID = "evse.limit.recommended_current_phase"
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
		{"wrong setting pack", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Key.PackID = "helianthus.pack.other"
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
		{"wrong setting pack version", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Key.PackVersion = "1.0.1"
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
		{"wrong dimension", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Key.Dimensions = []semreg.Dimension{textDim("evse.dimension.connector", "resource:phase:1")}
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
		{"wrong dimension value", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Key.Dimensions = []semreg.Dimension{textDim("evse.dimension.phase", "resource:different-phase")}
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
		{"extra dimension", func(_ *driver.OperationRequest, route *driver.SettingRoute, _ *semreg.Snapshot) {
			route.For.Key.Dimensions = append([]semreg.Dimension{textDim("evse.dimension.connector", "resource:connector")}, route.For.Key.Dimensions...)
			route.Owner.For = route.For
		}, StatusFailed, ReasonNoRoute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t, phaseSpec("allocated", ampere("16")))
			t.Cleanup(rig.unregister)
			req := rig.plant.request(phaseArguments("allocated", true, ampere("16")), 20*time.Second)
			route, snap := rig.plant.settingRoute(nil), rig.plant.snapshot
			tc.edit(&req, &route, &snap)
			raw, err := json.Marshal(snap)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := json.Unmarshal(raw, &document); err != nil {
				t.Fatal(err)
			}
			delete(document, "snapshot_id")
			canonical, err := json.Marshal(document)
			if err != nil {
				t.Fatal(err)
			}
			snap.SnapshotID = semreg.SnapshotID(digestOf(string(canonical)))
			rig.use([]driver.SettingRoute{route}, snap)
			result := rig.invoke(nil, req)
			assertIdle(t, rig.exec)
			assertRefusal(t, result, tc.status, operation.OutcomeRejected, operation.DeliveryNotSent, tc.reason)
		})
	}
}

func TestEVSEPhaseOwnerMustRemainCurrentThroughRecheck(t *testing.T) {
	rig := newRig(t, phaseSpec("allocated", ampere("16")))
	t.Cleanup(rig.unregister)
	route := rig.plant.settingRoute(nil)
	replacement := route
	replacement.Owner.PathKey = "replacement"
	rig.capture.reset([]driver.SemanticCut{
		rig.plant.cut([]driver.SettingRoute{route}, rig.plant.snapshot),
		rig.plant.cut([]driver.SettingRoute{replacement}, rig.plant.snapshot),
	})
	req := rig.plant.request(phaseArguments("allocated", true, ampere("16")), 20*time.Second)
	result := rig.invoke(nil, req)
	assertIdle(t, rig.exec)
	assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonGuardChanged)
}

func TestEVSEPhaseRegistryPartitionsSharedBinding(t *testing.T) {
	first := newRig(t, phaseSpec("allocated", ampere("16")))
	t.Cleanup(first.unregister)
	const timeout = 20 * time.Second
	testRoutes := []struct {
		name string
		edit func(*driver.SettingRoute)
	}{
		{"binding", func(r *driver.SettingRoute) { r.Route.BindingID = "binding:other" }},
		{"pack", func(r *driver.SettingRoute) { r.Operation.Pack.ID = "helianthus.pack.other" }},
		{"pack version", func(r *driver.SettingRoute) { r.Operation.Pack.Version = "1.0.1" }},
		{"definition version", func(r *driver.SettingRoute) { r.Operation.Version = "1.0.1" }},
		{"operation", func(r *driver.SettingRoute) { r.Operation.ID = "evse.operation.set_recommended_current_phase" }},
		{"capability", func(r *driver.SettingRoute) { r.Route.CapabilityInstance = "cap:2" }},
	}
	for _, tc := range testRoutes {
		t.Run(tc.name, func(t *testing.T) {
			original := first.plant.settingRoute(nil)
			// Changing the pack must isolate the owner even when neither key
			// includes a phase capability instance.
			if tc.name == "pack" {
				original.Operation.ID = "evse.operation.set_allocated_current"
				unregister, err := first.router.ScopeOf(first.scope).RegisterExecutor(original, &scriptExec{})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(unregister)
			}
			distinct := original
			tc.edit(&distinct)
			exec := &scriptExec{}
			unregister, err := first.router.ScopeOf(first.scope).RegisterExecutor(distinct, exec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unregister)
			if got, found, exact := first.router.registry.Lookup(distinct); got != exec || !found || !exact {
				t.Fatal("distinct route failed to resolve its executor")
			}
		})
	}

	spec := phaseSpec("allocated", ampere("16"))
	spec.resource, spec.serviceID, spec.capabilityID = "resource:phase:2", "service:2", "cap:2"
	second := publishPlant(t, spec)
	exec := &scriptExec{}
	scope := Scope{Instance: first.scope.Instance, Generation: first.scope.Generation, Producer: second.node()}
	unregister, err := first.router.ScopeOf(scope).RegisterExecutor(second.settingRoute(nil), exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unregister)
	request := first.plant.request(phaseArguments("allocated", true, ampere("16")), timeout)
	assertPhaseResult(t, first.invoke(nil, request), "unknown")
	assertIdle(t, exec)
	first.use([]driver.SettingRoute{second.settingRoute(nil)}, second.snapshot)
	request = second.request(phaseArguments("allocated", false, ampere("12")), timeout)
	assertPhaseResult(t, first.invoke(nil, request), "unknown")
	calls, sends := first.exec.counts()
	otherCalls, otherSends := exec.counts()
	if calls != 1 || sends != 1 || otherCalls != 1 || otherSends != 1 || exec.last.Route != second.settingRoute(nil).Route {
		t.Fatalf("first phase calls/sends %d/%d, second %d/%d, second route %#v", calls, sends, otherCalls, otherSends, exec.last.Route)
	}
}

func TestEVSEPhasePartialReadbackPreservesPriorMagnitude(t *testing.T) {
	rig := newRig(t, phaseSpec("recommended", ampere("16")))
	t.Cleanup(rig.unregister)
	p := rig.plant
	key := p.settingRoute(nil).For.Key
	before := p.laterFact(key, ampere("12"), rig.now, "candidate:prior-magnitude", "1")
	prior, _, found := findCandidate(before, "candidate:prior-magnitude")
	if !found {
		t.Fatal("initial magnitude missing")
	}
	var target phaseTarget
	target.Resource.ID = "phase:1"
	later := publishPhaseReadback(t, rig, target, []semreg.TypedField{{ID: p.argumentFact.FactID, Value: booleanValue(true)}}, true)
	retained, _, found := findCandidate(later, prior.CandidateID)
	if !found || !reflect.DeepEqual(retained, prior) {
		t.Fatalf("partial state observation altered prior magnitude %#v", retained)
	}
}

func TestEVSEPhaseStaleReadbackCannotConfirmState(t *testing.T) {
	spec := phaseSpec("allocated", ampere("16"))
	spec.freshFor = "1"
	rig := newRig(t, spec)
	t.Cleanup(rig.unregister)
	p := rig.plant
	request := p.request(phaseArguments("allocated", true, ampere("16")), 20*time.Second)
	var target phaseTarget
	target.Resource.ID = "phase:1"
	later := publishPhaseReadback(t, rig, target, []semreg.TypedField{{ID: p.argumentFact.FactID, Value: booleanValue(true)}}, true)
	rig.exec.complete = func(_ context.Context, dispatch driver.Dispatch) (driver.Completion, error) {
		return readbackCompletion(dispatch, later, "candidate:phase-readback:0", "2", rig.now.Add(4*time.Second), operation.OutcomeApplied), nil
	}
	assertPhaseResult(t, rig.invoke(nil, request), "unknown")
}

func TestEVSEPhaseSettingLimitsApplyOnlyWhileActive(t *testing.T) {
	for _, active := range []bool{true, false} {
		name := "inactive"
		if active {
			name = "active"
		}
		t.Run(name, func(t *testing.T) {
			spec := phaseSpec("recommended", ampere("16"))
			spec.skipRegister = true
			rig := newRig(t, spec)
			maximum := ampere("8")
			route := rig.plant.settingRoute(&driver.ValueLimits{Max: maximum.Quantity, Origin: driver.LimitDeviceQuery, Evidence: []semreg.EvidenceRef{pubEvidence("phase-limit")}})
			unregister, err := rig.router.ScopeOf(rig.scope).RegisterExecutor(route, rig.exec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unregister)
			rig.use([]driver.SettingRoute{route})
			request := rig.plant.request(phaseArguments("recommended", active, ampere("16")), 20*time.Second)
			result := rig.invoke(nil, request)
			if active {
				assertIdle(t, rig.exec)
				assertRefusal(t, result, StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, ReasonOutsideLimit)
				return
			}
			assertPhaseResult(t, result, "unknown")
			if !reflect.DeepEqual(rig.exec.last.Request.Arguments, request.Arguments) {
				t.Fatalf("inactive arguments %#v", rig.exec.last.Request.Arguments)
			}
		})
	}
}
