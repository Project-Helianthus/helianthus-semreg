package thermal

import (
	"bytes"
	"reflect"
	"sort"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	operation "github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestBothOperationsEffectsAndReadback(t *testing.T) {
	validator := New().(operation.OperationPackValidator)
	for _, operationID := range []semreg.DefinitionID{"thermal.operation.set_temperature", "thermal.operation.set_mode"} {
		t.Run(string(operationID), func(t *testing.T) {
			intent := validIntent(operationID)
			if err := validator.ValidateIntent(intent); err != nil {
				t.Fatal(err)
			}
			kernel, err := operation.NewKernel(validator)
			if err != nil {
				t.Fatal(err)
			}
			if err := kernel.ValidateIntent(intent); err != nil {
				t.Fatal(err)
			}
			candidate := validCandidate(intent.ExpectedEffect.Fact, intent.ExpectedEffect.Expected)
			relation, err := validator.EvaluateReadback(intent, candidate)
			if err != nil || relation != operation.ReadbackConfirms {
				t.Fatalf("confirm: %s %v", relation, err)
			}
			other := alternativeValue(intent.ExpectedEffect.Expected)
			candidate.Value = &other
			relation, err = validator.EvaluateReadback(intent, candidate)
			if err != nil || relation != operation.ReadbackContradicts {
				t.Fatalf("contradiction: %s %v", relation, err)
			}
			candidate.Key.FactID = "thermal.status.fault"
			relation, err = validator.EvaluateReadback(intent, candidate)
			if err != nil || relation != operation.ReadbackInconclusive {
				t.Fatalf("inconclusive: %s %v", relation, err)
			}
		})
	}
}

func TestBoilerCeilingEffectsAreIndependent(t *testing.T) {
	validator := New().(operation.OperationPackValidator)
	const heating = "heat_generator_heating_flow_temperature_maximum"
	const dhw = "heat_generator_dhw_charging_flow_temperature_maximum"
	for setting, other := range map[string]string{heating: dhw, dhw: heating} {
		t.Run(setting, func(t *testing.T) {
			id := semreg.DefinitionID("thermal.operation.set_" + setting)
			if _, ok := operations[id]; !ok {
				t.Fatalf("operation %s is missing", id)
			}
			fixture := newThermalFixture(t, id)
			intent := fixture.intent
			requested := semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
				Number: semreg.Decimal{Coefficient: "3282125", Exponent10: -4}, Unit: kelvin,
			}}
			intent.Arguments[0].Value = requested
			intent.ExpectedEffect.Expected = requested
			fact := semreg.DefinitionID("thermal.limit." + setting)
			if len(intent.Arguments) != 1 || intent.Arguments[0].ID != fact ||
				intent.ExpectedEffect.Fact.FactID != fact ||
				intent.ExpectedEffect.Rule != definition(semreg.DefinitionID("thermal.effect.set_"+setting)) ||
				intent.RequiredCapability.DefinitionID != semreg.DefinitionID("thermal.capability.set_"+setting) {
				t.Fatalf("unexpected operation definition: %+v", intent)
			}
			kernel, err := operation.NewKernel(New())
			if err != nil {
				t.Fatal(err)
			}
			if err := kernel.ValidateIntent(intent); err != nil {
				t.Fatal(err)
			}
			fixture.intent = intent
			admitThermal(t, fixture)
			unqualified := validCapability(intent.RequiredCapability.DefinitionID)
			unqualified.Qualification = semreg.QualificationCandidate
			requireID(t, New().MatchConstraints(unqualified, intent.Arguments), semreg.CapabilityNotQualified)
			candidate := validCandidate(intent.ExpectedEffect.Fact, intent.ExpectedEffect.Expected)
			for _, check := range []struct {
				fact semreg.DefinitionID
				want operation.ReadbackRelation
			}{
				{fact, operation.ReadbackConfirms},
				{semreg.DefinitionID("thermal.limit." + other), operation.ReadbackInconclusive},
				{"thermal.setpoint.heat_generator_flow_temperature", operation.ReadbackInconclusive},
			} {
				candidate.Key.FactID = check.fact
				got, err := validator.EvaluateReadback(intent, candidate)
				if err != nil || got != check.want {
					t.Fatalf("readback of %s: %s, %v; want %s", check.fact, got, err, check.want)
				}
			}
			for _, c := range []struct {
				name   string
				mutate func(*semreg.FactKey)
			}{
				{"pack", func(key *semreg.FactKey) { key.PackID = "helianthus.pack.equipment" }},
				{"version", func(key *semreg.FactKey) { key.PackVersion = "1.0.1" }},
				{"dimension", func(key *semreg.FactKey) { key.Dimensions[0].ID = circuitDimension }},
				{"owner", func(key *semreg.FactKey) {
					other := "another-generator"
					key.Dimensions[0].Value.Text = &other
				}},
			} {
				t.Run(c.name, func(t *testing.T) {
					key := intent.ExpectedEffect.Fact
					key.Dimensions = append([]semreg.Dimension(nil), key.Dimensions...)
					c.mutate(&key)
					got, err := validator.EvaluateReadback(intent, validCandidate(key, requested))
					if err != nil || got != operation.ReadbackInconclusive {
						t.Fatalf("readback: %s, %v; want inconclusive", got, err)
					}
				})
			}
			intent.ExpectedEffect.Fact.FactID = semreg.DefinitionID("thermal.limit." + other)
			requireID(t, kernel.ValidateIntent(intent), semreg.InvalidValue)
			intent.ExpectedEffect.Fact.FactID = fact
			intent.Arguments[0].Value = semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
				Number: semreg.Decimal{Coefficient: "3282125", Exponent10: -4}, Unit: "unit.one",
			}}
			if err := kernel.ValidateIntent(intent); err == nil {
				t.Fatal("dimensionless request accepted")
			}
		})
	}
}

func TestOperationRejectsIncorrectEffectAndArguments(t *testing.T) {
	validator := New().(operation.OperationPackValidator)
	cases := []struct {
		name   string
		mutate func(*operation.Intent)
		want   semreg.ErrorID
	}{
		{"wrong kind", func(v *operation.Intent) { v.Kind.ID = "thermal.operation.set_mode" }, semreg.InvalidValue},
		{"wrong operation pack", func(v *operation.Intent) { v.Kind.Pack.ID = "helianthus.pack.evse" }, semreg.InvalidValue},
		{"wrong operation version", func(v *operation.Intent) { v.Kind.Version = "1.0.1" }, semreg.DefinitionOwnerMissing},
		{"no arguments", func(v *operation.Intent) { v.Arguments = []semreg.TypedField{} }, semreg.InvalidValue},
		{"extra arguments", func(v *operation.Intent) { v.Arguments = append(v.Arguments, v.Arguments[0]) }, semreg.DuplicateKey},
		{"wrong argument field", func(v *operation.Intent) {
			v.Arguments[0] = semreg.TypedField{ID: "thermal.mode.system", Value: validValue(mustField("thermal.mode.system"))}
		}, semreg.InvalidValue},
		{"wrong argument value", func(v *operation.Intent) {
			v.Arguments[0].Value.Quantity.Number = above(mustField("thermal.setpoint.temperature_setpoint").maximum.decimal())
		}, semreg.BoundsExceeded},
		{"wrong effect rule", func(v *operation.Intent) { v.ExpectedEffect.Rule = definition("thermal.effect.set_mode") }, semreg.InvalidValue},
		{"wrong effect fact", func(v *operation.Intent) { v.ExpectedEffect.Fact.FactID = "thermal.setpoint.dhw_temperature_setpoint" }, semreg.InvalidValue},
		{"wrong effect operator", func(v *operation.Intent) { v.ExpectedEffect.Operator = semreg.PredicateNotEqual }, semreg.InvalidValue},
		{"wrong effect value", func(v *operation.Intent) {
			// A fresh quantity: the argument and the expected effect share one.
			v.ExpectedEffect.Expected.Quantity = &semreg.Quantity{Number: mustField("thermal.setpoint.temperature_setpoint").maximum.decimal(), Unit: v.ExpectedEffect.Expected.Quantity.Unit}
		}, semreg.InvalidValue},
		{"wrong required capability", func(v *operation.Intent) { v.RequiredCapability.DefinitionID = "thermal.capability.set_mode" }, semreg.InvalidValue},
		{"wrong required capability pack", func(v *operation.Intent) { v.RequiredCapability.Pack.ID = "helianthus.pack.evse" }, semreg.InvalidValue},
		{"wrong required capability version", func(v *operation.Intent) { v.RequiredCapability.Versions.Minimum = "1.0.1" }, semreg.InvalidValue},
		{"unsupported operation", func(v *operation.Intent) { v.Kind = definition("thermal.operation.unknown") }, semreg.DefinitionOwnerMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			candidate := validIntent("thermal.operation.set_temperature")
			tc.mutate(&candidate)
			requireID(t, validator.ValidateIntent(candidate), tc.want)
		})
	}
}

func TestOperationKernelDetachesThermalHookInput(t *testing.T) {
	hook := mutatingThermalHook{}
	kernel, err := operation.NewKernel(hook)
	if err != nil {
		t.Fatal(err)
	}
	intent := validIntent("thermal.operation.set_temperature")
	before := intent
	before.Arguments = append([]semreg.TypedField(nil), intent.Arguments...)
	if err := kernel.ValidateIntent(intent); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(intent, before) {
		t.Fatal("operation hook mutated caller intent")
	}
}

type mutatingThermalHook struct{ validator }

func (m mutatingThermalHook) ValidateIntent(intent operation.Intent) error {
	err := m.validator.ValidateIntent(intent)
	intent.Arguments[0].ID = "thermal.mutated.argument"
	return err
}

func TestEveryThermalTerminalOutcomeThroughKernel(t *testing.T) {
	for _, operationID := range []semreg.DefinitionID{"thermal.operation.set_temperature", "thermal.operation.set_mode"} {
		t.Run(string(operationID), func(t *testing.T) {
			fixture := newThermalFixture(t, operationID)
			first, err := fixture.kernel.RecordRejection(fixture.intent, semreg.AuthorityMissing, []semreg.EvidenceRef{})
			if err != nil || first.Outcome != operation.OutcomeRejected {
				t.Fatalf("rejected: %+v %v", first, err)
			}
		})
		for _, tc := range []struct {
			name     string
			outcome  operation.Outcome
			delivery operation.DeliveryState
			ack      *operation.Acknowledgement
			readback operation.ReadbackRelation
		}{
			{"failed_no_contact", operation.OutcomeFailedNoContact, operation.DeliveryNotSent, nil, ""},
			{"acknowledged_unverified", operation.OutcomeAcknowledgedUnverified, operation.DeliverySent, acceptedAck(), ""},
			{"applied", operation.OutcomeApplied, operation.DeliverySent, acceptedAck(), operation.ReadbackConfirms},
			{"no_effect", operation.OutcomeNoEffect, operation.DeliverySent, rejectedAck(), ""},
			{"conflict", operation.OutcomeConflict, operation.DeliverySent, nil, operation.ReadbackContradicts},
			{"indeterminate", operation.OutcomeIndeterminate, operation.DeliveryUnknown, nil, ""},
		} {
			t.Run(string(operationID)+"/"+tc.name, func(t *testing.T) {
				fixture := newThermalFixture(t, operationID)
				admission := admitThermal(t, fixture)
				record := thermalRecord(admission)
				record.Outcome, record.Dispatch, record.Acknowledgement = tc.outcome, thermalDispatch(tc.delivery), tc.ack
				var later *semreg.Snapshot
				if tc.readback != "" {
					value := fixture.intent.ExpectedEffect.Expected
					if tc.readback == operation.ReadbackContradicts {
						value = alternativeValue(value)
					}
					snapshot := updateThermalReadback(t, fixture, value)
					before, _ := semreg.CanonicalJSON(snapshot)
					fixture.hook.mutateReadback = true
					record.Readback = thermalReadback(snapshot, tc.readback)
					later = &snapshot
					defer func() {
						after, _ := semreg.CanonicalJSON(snapshot)
						if !bytes.Equal(before, after) {
							t.Error("readback hook mutated snapshot input")
						}
					}()
				}
				stored, err := fixture.kernel.Record(admission, record, later)
				if err != nil || stored.Outcome != tc.outcome {
					t.Fatalf("record %s: %+v %v", tc.name, stored, err)
				}
				if tc.readback != "" && fixture.hook.readbackCalls != 1 {
					t.Fatalf("readback calls = %d", fixture.hook.readbackCalls)
				}
				if tc.outcome == operation.OutcomeIndeterminate {
					requireID(t, operation.ValidateRetry(stored, true), semreg.RetryForbidden)
					rewrite := stored
					rewrite.Outcome = operation.OutcomeFailedNoContact
					rewrite.Dispatch = thermalDispatch(operation.DeliveryNotSent)
					_, err := fixture.kernel.Record(admission, rewrite, nil)
					requireID(t, err, semreg.SequenceConflict)
				}
			})
		}
	}
}

func TestPublishedThermalConstraintsGateOperationAdmission(t *testing.T) {
	for _, operationID := range []semreg.DefinitionID{"thermal.operation.set_temperature", "thermal.operation.set_mode"} {
		t.Run(string(operationID)+"/matching", func(t *testing.T) {
			fixture := newThermalFixture(t, operationID)
			calls := 0
			_, err := fixture.kernel.Admit(fixture.snapshot, fixture.current, fixture.intent, operation.AuthorityResolverFunc(func(operation.Intent, operation.Route, semreg.EvaluationContext) error { calls++; return nil }))
			if err != nil || calls != 1 {
				t.Fatalf("matching constraint admission: %v authority calls %d", err, calls)
			}
		})
		t.Run(string(operationID)+"/different-published-value", func(t *testing.T) {
			fixture := newThermalFixtureWith(t, operationID, func(capability *semreg.CapabilityInstance) {
				capability.Constraints[0].Value = alternativeValue(capability.Constraints[0].Value)
			})
			calls := 0
			_, err := fixture.kernel.Admit(fixture.snapshot, fixture.current, fixture.intent, operation.AuthorityResolverFunc(func(operation.Intent, operation.Route, semreg.EvaluationContext) error { calls++; return nil }))
			if operationID == "thermal.operation.set_temperature" {
				if err != nil || calls != 1 {
					t.Fatalf("changed zone target admission: %v authority calls %d", err, calls)
				}
				return
			}
			requireID(t, err, semreg.AmbiguousRoute)
			if calls != 0 {
				t.Fatalf("authority called before constraint route rejection: %d", calls)
			}
		})
	}
}

func TestDirectRoomSetpointAdmitsValueDifferentFromObservedConstraint(t *testing.T) {
	fixture := newThermalFixtureWith(t, directRoomSetpointOperation, func(capability *semreg.CapabilityInstance) {
		capability.Constraints[0].Value = alternativeValue(capability.Constraints[0].Value)
	})
	admitThermal(t, fixture)
}

// A restarted thermal source retires its epoch and republishes its service and
// capability under new instance IDs; the retired capability stays in the
// snapshot as a withdrawn tombstone, which the shipped capability hook refuses
// as unavailable. Admission must route the successor regardless, and keep
// refusing an intent that names the retired epoch.
func TestThermalOperationAdmitsTheSuccessorAfterSourceRestart(t *testing.T) {
	for _, operationID := range []semreg.DefinitionID{"thermal.operation.set_temperature", "thermal.operation.set_mode"} {
		t.Run(string(operationID), func(t *testing.T) {
			fixture := newThermalFixture(t, operationID)
			definitionID := operations[operationID].capability
			service := semreg.ServiceInstance{InstanceID: "service:2", AssetID: "asset:1", Definition: definition(capabilities[definitionID].service), BindingID: "binding:2", SourceEpochID: "epoch:2", DriverGeneration: "1", Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1"}
			successor := validCapability(definitionID)
			successor.InstanceID, successor.ServiceInstance, successor.BindingID, successor.SourceEpochID = "capability:2", "service:2", "binding:2", "epoch:2"
			batch := semreg.PublicationBatch{Contract: semreg.ContractKernelV1, BatchID: "batch:thermal:restart", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:2", DriverGeneration: "1", Sequence: "1", ExpectedSemanticRevision: fixture.snapshot.Revisions.Semantic, ObservedAt: thermalTime("120"),
				SourceUpserts:     []semreg.SourceDescriptor{{SourceID: "source:1", SourceEpochID: "epoch:2", ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1", RegistryEvidence: evidence(), StartedAt: thermalTime("110"), State: semreg.SourceCurrent, Revision: "1"}},
				SourceRetirements: []semreg.SourceEpochID{"epoch:1"}, BindingUpserts: []semreg.NativeBinding{{BindingID: "binding:2", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:2", DriverGeneration: "1", NativeResource: evidence(), State: semreg.BindingCurrent, Revision: "1"}},
				IdentityLinkUpserts: []semreg.IdentityLink{{AssetID: "asset:1", BindingID: "binding:2", State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{evidence()}, Revision: "1"}}, FactUpserts: []semreg.FactCandidate{}, FactWithdrawals: []semreg.CandidateID{},
				ServiceUpserts: []semreg.ServiceInstance{service}, ServiceWithdrawals: []semreg.ServiceInstanceID{}, CapabilityUpserts: []semreg.CapabilityInstance{successor}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{}, GenerationFences: []semreg.GenerationFence{}}
			digest, err := batch.ComputedDigest()
			if err != nil {
				t.Fatal(err)
			}
			batch.BatchDigest = digest
			restarted, _, err := fixture.publication.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "120"})
			if err != nil {
				t.Fatal(err)
			}
			tombstone := false
			for _, capability := range restarted.Capabilities {
				if capability.InstanceID == "capability:1" {
					tombstone = capability.Availability == semreg.AvailabilityWithdrawn
					requireID(t, fixture.hook.ValidateCapability(capability), semreg.CapabilityUnavailable)
				}
			}
			if !tombstone || len(restarted.Capabilities) != 2 {
				t.Fatalf("restart did not retain the retired capability tombstone: %+v", restarted.Capabilities)
			}

			authorize := operation.AuthorityResolverFunc(func(operation.Intent, operation.Route, semreg.EvaluationContext) error { return nil })
			intent := fixture.intent
			intent.ExpectedSemanticRevision, intent.ExpectedCapabilityRevision = restarted.Revisions.Semantic, restarted.Revisions.Capabilities
			intent.IntentID, intent.IdempotencyKey, intent.ExpectedSourceEpochID = "intent:2", "idempotency:2", "epoch:2"
			admission, err := fixture.kernel.Admit(restarted, fixture.current, intent, authorize)
			if err != nil {
				t.Fatalf("successor admission after restart: %v", err)
			}
			want := operation.Route{CapabilityInstance: "capability:2", ServiceInstance: "service:2", BindingID: "binding:2", SourceID: "source:1", SourceEpochID: "epoch:2", DriverGeneration: "1"}
			if route, _ := admission.Route(); !reflect.DeepEqual(route, want) {
				t.Fatalf("successor route %+v; want %+v", route, want)
			}

			retired := intent
			retired.IntentID, retired.IdempotencyKey, retired.ExpectedSourceEpochID = "intent:3", "idempotency:3", "epoch:1"
			_, err = fixture.kernel.Admit(restarted, fixture.current, retired, authorize)
			requireID(t, err, semreg.StaleSourceEpoch)
		})
	}
}

type thermalRecordHook struct {
	validator
	readbackCalls  int
	mutateReadback bool
}

func (h *thermalRecordHook) EvaluateReadback(intent operation.Intent, candidate semreg.FactCandidate) (operation.ReadbackRelation, error) {
	h.readbackCalls++
	relation, err := h.validator.EvaluateReadback(intent, candidate)
	if h.mutateReadback && candidate.Value != nil {
		candidate.Value.Quantity = nil
		candidate.Value.Symbol = nil
	}
	return relation, err
}

type thermalFixture struct {
	hook        *thermalRecordHook
	publication *semreg.PublicationKernel
	kernel      *operation.Kernel
	snapshot    semreg.Snapshot
	intent      operation.Intent
	current     semreg.EvaluationContext
}

func newThermalFixture(t *testing.T, operationID semreg.DefinitionID) thermalFixture {
	return newThermalFixtureWith(t, operationID, nil)
}

func newThermalFixtureWith(t *testing.T, operationID semreg.DefinitionID, mutateCapability func(*semreg.CapabilityInstance)) thermalFixture {
	t.Helper()
	hook := &thermalRecordHook{}
	publication, err := semreg.NewPublicationKernel("asset:1", hook)
	if err != nil {
		t.Fatal(err)
	}
	kernel, err := operation.NewKernel(hook)
	if err != nil {
		t.Fatal(err)
	}
	intent := validIntent(operationID)
	intent.Causal.FirstSeenAt, intent.Causal.ExpiresAt, intent.Deadline = thermalTime("100"), thermalTime("400"), thermalTime("300")
	capability := capabilities[operations[operationID].capability]
	service := semreg.ServiceInstance{InstanceID: "service:1", AssetID: "asset:1", Definition: definition(capability.service), BindingID: "binding:1", SourceEpochID: "epoch:1", DriverGeneration: "1", Qualification: semreg.QualificationQualified, Availability: semreg.AvailabilityAvailable, Revision: "1"}
	cap := validCapability(operations[operationID].capability)
	if mutateCapability != nil {
		mutateCapability(&cap)
	}
	batch := semreg.PublicationBatch{Contract: semreg.ContractKernelV1, BatchID: "batch:thermal:1", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:1", DriverGeneration: "1", Sequence: "1", ExpectedSemanticRevision: "0", ObservedAt: thermalTime("100"), SourceUpserts: []semreg.SourceDescriptor{{SourceID: "source:1", SourceEpochID: "epoch:1", ProtocolID: "protocol.test", ProfileID: "profile.test", ProfileVersion: "1", RegistryEvidence: evidence(), StartedAt: thermalTime("90"), State: semreg.SourceCurrent, Revision: "1"}}, SourceRetirements: []semreg.SourceEpochID{}, BindingUpserts: []semreg.NativeBinding{{BindingID: "binding:1", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:1", DriverGeneration: "1", NativeResource: evidence(), State: semreg.BindingCurrent, Revision: "1"}}, IdentityLinkUpserts: []semreg.IdentityLink{{AssetID: "asset:1", BindingID: "binding:1", State: semreg.LinkQualified, Basis: []semreg.EvidenceRef{evidence()}, Revision: "1"}}, FactUpserts: []semreg.FactCandidate{thermalFact(intent.ExpectedEffect.Fact, intent.ExpectedEffect.Expected, "100", "100", "1")}, FactWithdrawals: []semreg.CandidateID{}, ServiceUpserts: []semreg.ServiceInstance{service}, ServiceWithdrawals: []semreg.ServiceInstanceID{}, CapabilityUpserts: []semreg.CapabilityInstance{cap}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{}, GenerationFences: []semreg.GenerationFence{}}
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	snapshot, _, err := publication.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "100"})
	if err != nil {
		t.Fatal(err)
	}
	return thermalFixture{hook: hook, publication: publication, kernel: kernel, snapshot: snapshot, intent: intent, current: semreg.EvaluationContext{EvaluatedAt: thermalTime("150"), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "150"}}}
}
func thermalTime(ns string) semreg.TimePoint {
	return semreg.TimePoint{UnixNanoseconds: semreg.Int64(ns), ClockID: "clock.utc", UncertaintyNS: "0"}
}
func thermalFact(key semreg.FactKey, value semreg.Value, wall, ticks, revision string) semreg.FactCandidate {
	candidate := validCandidate(key, value)
	candidate.CandidateID = "candidate:thermal"
	candidate.Revision = semreg.Uint64(revision)
	candidate.Times = semreg.Times{ReceivedAt: thermalTime(wall), ReceiptMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: semreg.Uint64(ticks)}, EvaluatedAt: thermalTime(wall), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: semreg.Uint64(ticks)}}
	candidate.FreshnessPolicy = semreg.FreshnessPolicy{PolicyID: "policy:1", Version: "1.0.0", FreshForNS: "1000", RetainForNS: "2000", MaxWallUncertaintyNS: "0"}
	return candidate
}
func admitThermal(t *testing.T, fixture thermalFixture) *operation.Admission {
	t.Helper()
	admission, err := fixture.kernel.Admit(fixture.snapshot, fixture.current, fixture.intent, operation.AuthorityResolverFunc(func(operation.Intent, operation.Route, semreg.EvaluationContext) error { return nil }))
	if err != nil {
		t.Fatal(err)
	}
	return admission
}
func thermalRecord(admission *operation.Admission) operation.ExecutionRecord {
	intent := admission.Intent()
	route, _ := admission.Route()
	at, revisions, _ := admission.AdmittedAt()
	return operation.ExecutionRecord{Contract: operation.ContractOperationV1, Intent: intent, AdmittedAt: &at, AdmittedRevision: &revisions, Route: &route, OutcomeEvidence: []semreg.EvidenceRef{evidence()}}
}
func thermalDispatch(delivery operation.DeliveryState) *operation.DispatchEvidence {
	completed := semreg.EvaluationContext{EvaluatedAt: thermalTime("200"), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "200"}}
	return &operation.DispatchEvidence{AttemptID: "attempt:1", Started: semreg.EvaluationContext{EvaluatedAt: thermalTime("180"), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "180"}}, Completed: &completed, Delivery: delivery, PossibleSideEffect: delivery != operation.DeliveryNotSent, Evidence: []semreg.EvidenceRef{evidence()}}
}
func acceptedAck() *operation.Acknowledgement {
	return &operation.Acknowledgement{State: operation.AckAccepted, At: thermalTime("210"), Evidence: []semreg.EvidenceRef{evidence()}}
}
func rejectedAck() *operation.Acknowledgement {
	return &operation.Acknowledgement{State: operation.AckRejected, At: thermalTime("210"), Evidence: []semreg.EvidenceRef{evidence()}}
}
func updateThermalReadback(t *testing.T, fixture thermalFixture, value semreg.Value) semreg.Snapshot {
	t.Helper()
	batch := semreg.PublicationBatch{Contract: semreg.ContractKernelV1, BatchID: "batch:thermal:2", AssetID: "asset:1", SourceID: "source:1", SourceEpochID: "epoch:1", DriverGeneration: "1", Sequence: "2", ExpectedSemanticRevision: fixture.snapshot.Revisions.Semantic, ObservedAt: thermalTime("220"), SourceUpserts: []semreg.SourceDescriptor{}, SourceRetirements: []semreg.SourceEpochID{}, BindingUpserts: []semreg.NativeBinding{}, IdentityLinkUpserts: []semreg.IdentityLink{}, FactUpserts: []semreg.FactCandidate{thermalFact(fixture.intent.ExpectedEffect.Fact, value, "220", "220", "2")}, FactWithdrawals: []semreg.CandidateID{}, ServiceUpserts: []semreg.ServiceInstance{}, ServiceWithdrawals: []semreg.ServiceInstanceID{}, CapabilityUpserts: []semreg.CapabilityInstance{}, CapabilityWithdrawals: []semreg.CapabilityInstanceID{}, GenerationFences: []semreg.GenerationFence{}}
	digest, err := batch.ComputedDigest()
	if err != nil {
		t.Fatal(err)
	}
	batch.BatchDigest = digest
	snapshot, _, err := fixture.publication.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "220"})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
func thermalReadback(snapshot semreg.Snapshot, relation operation.ReadbackRelation) *operation.Readback {
	return &operation.Readback{SnapshotID: snapshot.SnapshotID, Revisions: snapshot.Revisions, CandidateID: "candidate:thermal", CandidateRevision: "2", BindingID: "binding:1", SourceID: "source:1", SourceEpochID: "epoch:1", DriverGeneration: "1", Relation: relation, Evaluation: semreg.EvaluationContext{EvaluatedAt: thermalTime("240"), EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "240"}}, Evidence: []semreg.EvidenceRef{evidence()}}
}

// alternativeValue returns another valid value of an operation argument. The
// only quantity argument is the zone temperature setpoint, so a quantity moves
// between the setpoint's bounds in kelvin.
func alternativeValue(value semreg.Value) semreg.Value {
	result := value
	if result.Quantity != nil {
		setpoint := mustField(operations["thermal.operation.set_temperature"].argument)
		result.Quantity = &semreg.Quantity{Number: setpoint.maximum.decimal(), Unit: result.Quantity.Unit}
		if reflect.DeepEqual(result, value) {
			result.Quantity = &semreg.Quantity{Number: setpoint.minimum.decimal(), Unit: result.Quantity.Unit}
		}
	} else {
		result.Symbol = &semreg.Symbol{Namespace: value.Symbol.Namespace, Token: "off", Known: true}
		if reflect.DeepEqual(result, value) {
			result.Symbol.Token = "auto"
		}
	}
	return result
}

func validIntent(operationID semreg.DefinitionID) operation.Intent {
	spec := operations[operationID]
	field := mustField(spec.argument)
	value := validValue(field)
	effectKey := validKey(field)
	return operation.Intent{Contract: operation.ContractOperationV1, IntentID: "intent:1", Kind: definition(operationID), ExpectedEffect: operation.ExpectedEffect{Rule: definition(spec.effect), Fact: effectKey, Operator: semreg.PredicateEqual, Expected: value}, AssetID: "asset:1", Arguments: []semreg.TypedField{{ID: spec.argument, Value: value}}, RequiredCapability: operation.CapabilityRequirement{Pack: pack, DefinitionID: spec.capability, Versions: semreg.VersionRange{Minimum: "1.0.0", MaximumExclusive: "2.0.0"}}, Authority: evidence(), Causal: semreg.CausalContext{Origin: semreg.OriginRef{OriginID: "origin:1", Kind: semreg.OriginOperator, Evidence: []semreg.EvidenceRef{evidence()}}, CorrelationID: "correlation:1", HopCount: 0, MaxHops: 1, FirstSeenAt: semreg.TimePoint{UnixNanoseconds: "1", ClockID: "clock.utc", UncertaintyNS: "0"}, ExpiresAt: semreg.TimePoint{UnixNanoseconds: "2", ClockID: "clock.utc", UncertaintyNS: "0"}, Path: []semreg.TargetID{}}, ExpectedSemanticRevision: "1", ExpectedCapabilityRevision: "1", ExpectedCapabilityInstanceRevision: "1", ExpectedSourceEpochID: "epoch:1", ExpectedDriverGeneration: "1", Preconditions: []operation.Precondition{}, IdempotencyKey: "idempotency:1", Deadline: semreg.TimePoint{UnixNanoseconds: "3", ClockID: "clock.utc", UncertaintyNS: "0"}}
}
func validCandidate(key semreg.FactKey, value semreg.Value) semreg.FactCandidate {
	binding, epoch, generation := semreg.NativeBindingID("binding:1"), semreg.SourceEpochID("epoch:1"), semreg.Uint64("1")
	source := semreg.SourceID("source:1")
	return semreg.FactCandidate{CandidateID: "candidate:1", Key: key, Value: &value, Quality: semreg.Quality{Assertion: semreg.AssertionObserved, Qualification: semreg.QualificationQualified, Promotion: semreg.PromotionPromoted, Validity: semreg.ValidityGood, Availability: semreg.AvailabilityAvailable, Freshness: semreg.FreshnessFresh, Reasons: []semreg.DefinitionID{}}, Times: semreg.Times{ReceivedAt: semreg.TimePoint{UnixNanoseconds: "1", ClockID: "clock.utc", UncertaintyNS: "0"}, ReceiptMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "1"}, EvaluatedAt: semreg.TimePoint{UnixNanoseconds: "1", ClockID: "clock.utc", UncertaintyNS: "0"}, EvaluateMonotonic: semreg.MonotonicPoint{ClockEpochID: "clock-epoch:1", Nanoseconds: "1"}}, FreshnessPolicy: semreg.FreshnessPolicy{PolicyID: "policy:1", Version: "1.0.0", FreshForNS: "1", RetainForNS: "2", MaxWallUncertaintyNS: "0"}, BindingID: &binding, SourceEpochID: &epoch, DriverGeneration: &generation, Origin: semreg.OriginRef{OriginID: "origin:1", Kind: semreg.OriginNativeObservation, SourceID: &source, SourceEpochID: &epoch, BindingID: &binding, Evidence: []semreg.EvidenceRef{evidence()}}, Evidence: []semreg.EvidenceRef{evidence()}, Revision: "1"}
}
func mustField(id semreg.DefinitionID) fieldSpec {
	field, ok := findField(id)
	if !ok {
		panic(id)
	}
	return field
}

func TestSetPresetParameters(t *testing.T) {
	validator := New().(operation.OperationPackValidator)
	complete := validIntent("thermal.operation.set_preset")
	for _, id := range []semreg.DefinitionID{"thermal.preset.cooling_setpoint", "thermal.preset.name", "thermal.preset.scenario"} {
		complete.Arguments = append(complete.Arguments, semreg.TypedField{ID: id, Value: validValue(mustField(id))})
	}
	sort.Slice(complete.Arguments, func(i, j int) bool { return complete.Arguments[i].ID < complete.Arguments[j].ID })
	if err := validator.ValidateIntent(complete); err != nil {
		t.Fatal(err)
	}
	omitted := validIntent("thermal.operation.set_preset")
	if err := validator.ValidateIntent(omitted); err != nil {
		t.Fatalf("omitted parameter: %v", err)
	}
	missing := omitted
	missing.Arguments = []semreg.TypedField{}
	if semreg.ErrorIdentifier(validator.ValidateIntent(missing)) != semreg.InvalidValue {
		t.Fatal("missing argument accepted")
	}
	repeated := complete
	repeated.Arguments = append(repeated.Arguments, repeated.Arguments[len(repeated.Arguments)-1])
	if validator.ValidateIntent(repeated) == nil {
		t.Fatal("repeated parameter accepted")
	}
	unknown := omitted
	unknown.Arguments = append(append([]semreg.TypedField{}, omitted.Arguments...), semreg.TypedField{ID: "thermal.field.other", Value: omitted.Arguments[0].Value})
	sort.Slice(unknown.Arguments, func(i, j int) bool { return unknown.Arguments[i].ID < unknown.Arguments[j].ID })
	if semreg.ErrorIdentifier(validator.ValidateIntent(unknown)) != semreg.InvalidValue {
		t.Fatal("undeclared field accepted")
	}
	readback, err := validator.EvaluateReadback(omitted, validCandidate(omitted.ExpectedEffect.Fact, omitted.ExpectedEffect.Expected))
	if err != nil || readback != operation.ReadbackConfirms {
		t.Fatalf("readback %s %v", readback, err)
	}
}

func TestZoneModeOnAndRoomOperations(t *testing.T) {
	validator := New().(operation.OperationPackValidator)
	for _, token := range []string{"auto", "comfort", "eco", "off", "on"} {
		intent := validIntent("thermal.operation.set_zone_mode")
		value := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: "thermal.mode.zone", Token: token, Known: true}}
		intent.Arguments[0].Value = value
		intent.ExpectedEffect.Expected = value
		if err := validator.ValidateIntent(intent); err != nil {
			t.Fatalf("set_zone_mode %s: %v", token, err)
		}
	}
	for _, id := range []semreg.DefinitionID{"thermal.room.operation_set_temperature", "thermal.room.operation_set_zone_mode"} {
		intent := validIntent(id)
		if err := validator.ValidateIntent(intent); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		readback, err := validator.EvaluateReadback(intent, validCandidate(intent.ExpectedEffect.Fact, intent.ExpectedEffect.Expected))
		if err != nil || readback != operation.ReadbackConfirms {
			t.Fatalf("%s readback %s %v", id, readback, err)
		}
		otherRoom := intent
		otherRoom.ExpectedEffect.Fact.Dimensions = append([]semreg.Dimension{}, intent.ExpectedEffect.Fact.Dimensions...)
		room := "room-b"
		text := otherRoom.ExpectedEffect.Fact.Dimensions[0].Value
		text.Text = &room
		otherRoom.ExpectedEffect.Fact.Dimensions[0].Value = text
		if err := validator.ValidateIntent(otherRoom); err != nil {
			t.Fatalf("%s other room: %v", id, err)
		}
		cross, err := validator.EvaluateReadback(intent, validCandidate(otherRoom.ExpectedEffect.Fact, intent.ExpectedEffect.Expected))
		if err != nil || cross == operation.ReadbackConfirms {
			t.Fatalf("%s other room readback %s %v", id, cross, err)
		}
	}
	zone := validIntent("thermal.room.operation_set_temperature")
	zoneField := mustField("thermal.setpoint.temperature_setpoint")
	zone.Arguments = []semreg.TypedField{{ID: zoneField.id, Value: validValue(zoneField)}}
	if validator.ValidateIntent(zone) == nil {
		t.Fatal("zone argument accepted for the room operation")
	}
}

func TestQualifiedModeRequestsConfirmWithLocalReadback(t *testing.T) {
	validator := New().(operation.OperationPackValidator)
	for _, id := range []semreg.DefinitionID{
		"thermal.room.operation_set_zone_mode", "thermal.room.operation_set_zone_cooling_mode", "thermal.operation.set_dhw_mode",
	} {
		t.Run(string(id), func(t *testing.T) {
			intent := validIntent(id)
			field := intent.Arguments[0].ID
			qualified := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{
				Namespace: field, Token: string(field) + ".auto", Known: true,
			}}
			intent.Arguments[0].Value = qualified
			intent.ExpectedEffect.Expected = qualified
			for _, tc := range []struct {
				namespace semreg.DefinitionID
				token     string
				want      operation.ReadbackRelation
			}{
				{field, "auto", operation.ReadbackConfirms},
				{field, "off", operation.ReadbackContradicts},
				{"thermal.mode.system", "auto", operation.ReadbackInconclusive},
			} {
				observed := semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: tc.namespace, Token: tc.token, Known: true}}
				got, err := validator.EvaluateReadback(intent, validCandidate(intent.ExpectedEffect.Fact, observed))
				if err != nil || got != tc.want {
					t.Fatalf("readback %s/%s = %s (%v), want %s", tc.namespace, tc.token, got, err, tc.want)
				}
			}
		})
	}
}
