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

type vehicleFixture struct {
	Vectors []vehicleVector `json:"coordination_vectors"`
	Reads   []struct {
		ID, Family, Error string
		Qualifiers        []string
		Fields            []semreg.TypedField
	} `json:"coordination_read_vectors"`
}

type vehicleVector struct {
	ID        string
	Operation semreg.DefinitionID
	Input     struct {
		Target struct {
			Role     string
			Resource struct {
				AssetID    semreg.AssetID    `json:"asset_id"`
				ResourceID semreg.ResourceID `json:"resource_id"`
			}
		}
		Route struct {
			Qualified, Writable bool
			Target              struct{ Role string }
			Selector, Slot      semreg.Value
			CurveRecords        semreg.Value            `json:"curve_records"`
			CurveSlotCount      semreg.Value            `json:"slot_count_max"`
			TariffRecords       semreg.Value            `json:"tariff_records"`
			TariffConstraints   map[string]semreg.Value `json:"tariff_constraints"`
			Description         struct {
				Tier, Boundary, Incentive semreg.Value
				BoundaryKind              string `json:"boundary_kind"`
				IncentiveField            string `json:"incentive_field"`
			}
		}
		Arguments []semreg.TypedField
		Expected  operation.ExpectedEffect `json:"expected_effect"`
		Readback  *struct {
			Candidate initialVehicleFact
			Fields    []semreg.TypedField
		}
	}
	Expect string
}

type initialVehicleFact struct {
	Key   semreg.FactKey
	Value semreg.Value
}

func loadVehicleFixture(t *testing.T) vehicleFixture {
	t.Helper()
	raw, err := os.ReadFile("../../../fixtures/v1/evse-pack-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture vehicleFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Vectors) != 52 || len(fixture.Reads) != 6 {
		t.Fatalf("unexpected vehicle coverage: %d operations and %d reads", len(fixture.Vectors), len(fixture.Reads))
	}
	return fixture
}

const coord = "evse.coordination."
const coordDim = "evse.dimension.coordination_"

func vehicleFact(vehicle semreg.ResourceID, id semreg.DefinitionID, selectors ...semreg.Dimension) semreg.FactKey {
	pack := evse.New().Pack()
	ds := append(append([]semreg.Dimension{}, selectors...), textDim("evse.dimension.vehicle", string(vehicle)))
	sort.Slice(ds, func(i, j int) bool { return ds[i].ID < ds[j].ID })
	return semreg.FactKey{PackID: pack.ID, PackVersion: pack.Version, FactID: id, Dimensions: ds}
}

func selector(name string, value semreg.Value) semreg.Dimension {
	return semreg.Dimension{ID: semreg.DefinitionID(coordDim + name), Value: value}
}

func vehicleSpec(t *testing.T, v vehicleVector, fixture vehicleFixture) publishSpec {
	t.Helper()
	in := v.Input
	ref := semreg.DefinitionRef{Pack: evse.New().Pack(), ID: v.Operation, Version: "1.0.0"}
	meta, ok := findOperation(ref)
	if !ok {
		t.Fatal("missing operation", ref)
	}
	root := "tariff"
	if in.Route.Slot.Kind != "" || in.Route.CurveRecords.Kind != "" {
		root = "series"
	}
	vehicle := in.Target.Resource.ResourceID
	setting := vehicleFact(vehicle, meta.Argument.ID, selector(root, in.Route.Selector))
	spec := publishSpec{name: v.ID, validator: evse.New(), operation: v.Operation, resource: vehicle,
		asset: in.Target.Resource.AssetID, value: booleanValue(true), constraints: []semreg.TypedField{}, settingKey: &setting}
	if in.Route.Slot.Kind != "" {
		slot := vehicleFact(vehicle, coord+"curve.maximum_power", selector(root, in.Route.Selector), selector("series_slot", in.Route.Slot))
		spec.initialFacts = append(spec.initialFacts, initialFact{slot, vehicleQuantity("3", 3, "unit.watt")})
	}
	if in.Route.Description.BoundaryKind != "" {
		desc := in.Route.Description
		args := []semreg.TypedField{
			{ID: coord + "key.tariff", Value: in.Route.Selector},
			{ID: coord + "key.tier", Value: desc.Tier},
			{ID: coord + "key.boundary", Value: desc.Boundary},
			{ID: coord + "key.incentive", Value: desc.Incentive},
			{ID: coord + "tariff.description_present", Value: booleanValue(true)},
		}
		kind := strings.TrimPrefix(desc.IncentiveField, "tariff.")
		if kind == "absolute_cost_per_energy" {
			kind = "absolute_cost"
		}
		for id, token := range map[semreg.DefinitionID]string{
			coord + "tariff.tier_kind": "dynamic_cost", coord + "tariff.boundary_kind": desc.BoundaryKind, coord + "tariff.incentive_kind": kind,
		} {
			args = append(args, semreg.TypedField{ID: id, Value: semreg.Value{Kind: semreg.ValueSymbol, Symbol: &semreg.Symbol{Namespace: id, Token: token, Known: true}}})
		}
		ref.ID = "evse.operation.change_vehicle_tariff_description"
		_, effect, err := evse.CoordinationEffects(ref, vehicle, args)
		if err != nil {
			t.Fatal(err)
		}
		spec.initialFacts = append(spec.initialFacts, initialFact{effect.Fact, effect.Expected})
	}
	// The curve patch cut also carries independent demand and plan observations.
	if v.ID == "change_vehicle_power_curve-patch" {
		for _, tariff := range fixture.Vectors {
			if tariff.ID != "change_vehicle_incentives-patch" {
				continue
			}
			var fields map[string]semreg.Value
			effect := tariff.Input.Expected
			if err := json.Unmarshal([]byte(*effect.Expected.Text), &fields); err != nil {
				t.Fatal(err)
			}
			key := effect.Fact
			key.FactID = coord + "tariff.relative_cost"
			key.Dimensions = nil
			for _, dim := range effect.Fact.Dimensions {
				if dim.ID != coordDim+"boundary" {
					key.Dimensions = append(key.Dimensions, dim)
				}
			}
			spec.initialFacts = append(spec.initialFacts, initialFact{key, fields["tariff.relative_cost"]})
		}
		for _, read := range fixture.Reads {
			if read.Error != "" {
				continue
			}
			series := "3"
			if read.Family == "plan" {
				series = "4"
			}
			dims := []semreg.Dimension{selector("series", vehicleQuantity(series, 0, "unit.one"))}
			if len(read.Qualifiers) == 2 {
				dims = append(dims, selector("series_slot", vehicleQuantity("2", 0, "unit.one")))
			}
			for _, field := range read.Fields {
				spec.initialFacts = append(spec.initialFacts, initialFact{vehicleFact(vehicle, field.ID, dims...), field.Value})
			}
		}
	}
	vehicleInitialAggregate(&spec, v)
	return spec
}

func vehicleInitialAggregate(spec *publishSpec, vector vehicleVector) {
	route := vector.Input.Route
	if route.CurveRecords.Kind != "" {
		key := vehicleFact(spec.resource, vehicleCurveRecords, selector("series", route.Selector))
		spec.initialFacts = append(spec.initialFacts, initialFact{key, route.CurveRecords})
		if route.CurveSlotCount.Kind != "" {
			spec.constraints = append(spec.constraints, semreg.TypedField{ID: coord + "curve.slot_count_max", Value: route.CurveSlotCount})
		}
	}
	if route.TariffRecords.Kind != "" {
		key := vehicleFact(spec.resource, vehicleTariffIntervals, selector("tariff", route.Selector))
		spec.initialFacts = append(spec.initialFacts, initialFact{key, route.TariffRecords})
		for name, value := range route.TariffConstraints {
			spec.constraints = append(spec.constraints, semreg.TypedField{ID: semreg.DefinitionID(coord + name), Value: value})
		}
		sort.Slice(spec.constraints, func(i, j int) bool { return spec.constraints[i].ID < spec.constraints[j].ID })
	}
}

func vehicleQuantity(coefficient string, exponent int32, unit semreg.DefinitionID) semreg.Value {
	return semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: unit}}
}

func TestVehicleCoordinationVectorsThroughScopedOwner(t *testing.T) {
	fixture := loadVehicleFixture(t)
	for _, vector := range fixture.Vectors {
		t.Run(vector.ID, func(t *testing.T) {
			spec := vehicleSpec(t, vector, fixture)
			rig := newRig(t, spec)
			t.Cleanup(rig.unregister)
			p := rig.plant
			before := p.snapshot
			route := p.settingRoute(nil)
			unrelated := route
			unrelated.For.Key = vehicleFact("vehicle-other", route.For.Key.FactID, route.For.Key.Dimensions[0])
			unrelated.For.Subject.ID = "vehicle-other"
			unrelated.Owner.For = unrelated.For
			unrelated.Owner.Producer = unrelated.For.Subject
			otherExec := &scriptExec{}
			unregister, err := rig.router.ScopeOf(Scope{Instance: "session:other", Generation: 2, Producer: unrelated.Owner.Producer}).RegisterExecutor(unrelated, otherExec)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(unregister)

			args := vector.Input.Arguments
			sort.SliceStable(args, func(i, j int) bool { return args[i].ID < args[j].ID })
			request := p.request(args, 20*time.Second)
			routes := []driver.SettingRoute{unrelated, route}
			if vector.Input.Route.Target.Role != vector.Input.Target.Role {
				routes[1].Operation.ID = "evse.operation.set_allocated_current"
			}
			if !vector.Input.Route.Qualified {
				before.Capabilities = append([]semreg.CapabilityInstance{}, before.Capabilities...)
				before.Capabilities[0].Qualification = semreg.QualificationCandidate
			}
			if !vector.Input.Route.Writable {
				routes = routes[:1]
			}
			wantOutcome := map[string]operation.Outcome{"confirms": operation.OutcomeApplied, "contradicts": operation.OutcomeConflict, "unknown": operation.OutcomeAcknowledgedUnverified}[vector.Expect]
			if read := vector.Input.Readback; wantOutcome != "" && read != nil && read.Candidate.Key.FactID != "" {
				var withdraw []semreg.CandidateID
				if read.Candidate.Key.FactID == route.For.Key.FactID {
					withdraw = append(withdraw, "candidate:primary")
					if read.Candidate.Key.FactID == coord+"curve.slots_present" && len(read.Fields) == 0 {
						withdraw = append(withdraw, "candidate:initial:0")
					}
				}
				if read.Candidate.Key.FactID == vehicleCurveRecords || read.Candidate.Key.FactID == vehicleTariffIntervals {
					withdraw = append(withdraw, "candidate:initial:0")
				}
				if read.Candidate.Key.FactID == vehicleCurveSlotPresence {
					withdraw = append(withdraw, "candidate:initial:0")
				}
				sort.Slice(withdraw, func(i, j int) bool { return withdraw[i] < withdraw[j] })
				later := vehicleReadbackSnapshot(rig, read.Candidate.Key, read.Candidate.Value, vector.Input.Expected.Expected, withdraw)
				rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
					return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
				}
			}
			rig.use(routes, before)
			result, err := rig.router.ScopeOf(rig.scope).Invoke(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			assertIdle(t, otherExec)
			switch vector.Expect {
			case "confirms", "contradicts", "unknown":
				calls, sends := rig.exec.counts()
				dispatch := rig.exec.last
				if calls != 1 || sends != 1 || dispatch.Route != route.Route ||
					!reflect.DeepEqual(dispatch.Request.Arguments, args) || !reflect.DeepEqual(dispatch.ExpectedEffect, vector.Input.Expected) {
					t.Fatalf("calls=%d sends=%d result=%+v effect=%+v", calls, sends, result, dispatch.ExpectedEffect)
				}
				if result.KernelOutcome != wantOutcome {
					t.Fatalf("outcome %+v, want %s", result, wantOutcome)
				}
			default:
				assertIdle(t, rig.exec)
				if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
					t.Fatalf("refusal %+v", result)
				}
			}
			if vector.ID == "change_vehicle_power_curve-patch" {
				for _, published := range spec.initialFacts {
					found := false
					for _, envelope := range before.Facts {
						if reflect.DeepEqual(envelope.Key, published.key) && reflect.DeepEqual(*envelope.Candidates[0].Value, published.value) {
							found = true
						}
					}
					if !found {
						t.Fatalf("committed reading missing: %+v", published.key)
					}
				}
			}
		})
	}
}

func TestVehicleCoordinationEffectKey(t *testing.T) {
	fixture := loadVehicleFixture(t)
	for _, vector := range fixture.Vectors {
		if vector.Expect != "confirms" {
			continue
		}
		expected := vector.Input.Expected
		changes := map[string]func(*semreg.FactKey){
			"pack":    func(key *semreg.FactKey) { key.PackID = "helianthus.pack.pv" },
			"version": func(key *semreg.FactKey) { key.PackVersion = "2.0.0" },
			"fact":    func(key *semreg.FactKey) { key.FactID = coord + "plan.maximum_power" },
		}
		for i, dimension := range expected.Fact.Dimensions {
			changes[string(dimension.ID)+"/value"] = func(key *semreg.FactKey) {
				if key.Dimensions[i].Value.Kind == semreg.ValueText {
					key.Dimensions[i].Value = textValue("vehicle-other")
				} else {
					key.Dimensions[i].Value = qty("9", "unit.one")
				}
			}
			changes[string(dimension.ID)+"/id"] = func(key *semreg.FactKey) {
				key.Dimensions[i].ID += "_other"
			}
		}
		for name, change := range changes {
			t.Run(vector.ID+"/"+name, func(t *testing.T) {
				rig := newRig(t, vehicleSpec(t, vector, fixture))
				t.Cleanup(rig.unregister)
				p := rig.plant
				args := vector.Input.Arguments
				sort.SliceStable(args, func(i, j int) bool { return args[i].ID < args[j].ID })
				route := p.settingRoute(nil)
				request := p.request(args, 20*time.Second)
				var withdraw []semreg.CandidateID
				if expected.Fact.FactID == route.For.Key.FactID {
					withdraw = []semreg.CandidateID{"candidate:primary"}
					if expected.Fact.FactID == coord+"curve.slots_present" {
						withdraw = []semreg.CandidateID{"candidate:initial:0", "candidate:primary"}
					}
				}
				before := p.snapshot
				later := p.laterFactReplacing(expected.Fact, expected.Expected, rig.now.Add(3*time.Second), "candidate:effect", "2", withdraw)
				var alteredCandidate semreg.FactCandidate
				for i := range later.Facts {
					envelope := &later.Facts[i]
					if !reflect.DeepEqual(envelope.Key, expected.Fact) {
						continue
					}
					envelope.Key.Dimensions = append([]semreg.Dimension{}, envelope.Key.Dimensions...)
					change(&envelope.Key)
					envelope.Candidates = append([]semreg.FactCandidate{}, envelope.Candidates...)
					envelope.Candidates[0].Key = envelope.Key
					alteredCandidate = envelope.Candidates[0]
				}
				rig.use([]driver.SettingRoute{route}, before)
				rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
					return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
				}
				result := rig.invoke(context.Background(), request)
				hook := evse.New().(operation.OperationPackValidator)
				relation, err := hook.EvaluateReadback(rig.owner.intent(), alteredCandidate)
				if err != nil || relation != operation.ReadbackInconclusive {
					t.Fatalf("pack readback relation %s: %v", relation, err)
				}
				if result.KernelOutcome != operation.OutcomeAcknowledgedUnverified || result.ReadbackRelation != operation.ReadbackInconclusive {
					t.Fatalf("foreign effect key: %+v", result)
				}
			})
		}
	}
}

func TestVehicleCoordinationRejectsWrongSubjectAndOwner(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	for name, alter := range map[string]func(*semreg.Snapshot, *driver.SettingRoute){
		"route subject": func(_ *semreg.Snapshot, route *driver.SettingRoute) {
			route.For.Subject.ID = "vehicle-other"
			route.Owner.For = route.For
		},
		"service subject": func(snap *semreg.Snapshot, _ *driver.SettingRoute) {
			connector := semreg.ResourceID("connector-1")
			snap.Services[0].Resource = &connector
		},
		"binding subject": func(snap *semreg.Snapshot, _ *driver.SettingRoute) {
			connector := semreg.ResourceID("connector-1")
			snap.IdentityLinks[0].Resource = &connector
		},
		"connector relation": func(snap *semreg.Snapshot, _ *driver.SettingRoute) {
			snap.Relations[0].From = "connector-other"
		},
		"owner": func(_ *semreg.Snapshot, route *driver.SettingRoute) {
			route.Owner.Producer.ID = "vehicle-other"
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newRig(t, vehicleSpec(t, vector, fixture))
			t.Cleanup(rig.unregister)
			route, snap := rig.plant.settingRoute(nil), rig.plant.snapshot
			alter(&snap, &route)
			rig.use([]driver.SettingRoute{route}, snap)
			result := rig.invoke(context.Background(), rig.plant.request(vector.Input.Arguments, 20*time.Second))
			assertIdle(t, rig.exec)
			if result.KernelOutcome != operation.OutcomeRejected || result.Delivery != operation.DeliveryNotSent {
				t.Fatalf("unexpected result %+v", result)
			}
		})
	}
}

func TestVehicleCoordinationRecordReadback(t *testing.T) {
	fixture := loadVehicleFixture(t)
	vector := fixture.Vectors[0]
	for _, tc := range []struct {
		name   string
		mutate func(*semreg.FactKey, map[string]semreg.Value) semreg.Value
		want   operation.Outcome
	}{
		{"extra nominal power", func(_ *semreg.FactKey, fields map[string]semreg.Value) semreg.Value {
			fields["curve.nominal_power"] = qtyExp("3", 3, "unit.watt")
			return vehicleRecord(t, fields)
		}, operation.OutcomeApplied},
		{"missing duration", func(_ *semreg.FactKey, fields map[string]semreg.Value) semreg.Value {
			delete(fields, "curve.duration")
			return vehicleRecord(t, fields)
		}, operation.OutcomeAcknowledgedUnverified},
		{"presence only", func(key *semreg.FactKey, _ map[string]semreg.Value) semreg.Value {
			key.FactID = coord + "curve.slots_present"
			key.Dimensions = append(key.Dimensions[:1:1], key.Dimensions[2])
			return booleanValue(true)
		}, operation.OutcomeAcknowledgedUnverified},
		{"noncanonical text", func(_ *semreg.FactKey, fields map[string]semreg.Value) semreg.Value {
			return textValue(" " + *vehicleRecord(t, fields).Text)
		}, operation.OutcomeAcknowledgedUnverified},
		{"wrong typed unit", func(_ *semreg.FactKey, fields map[string]semreg.Value) semreg.Value {
			fields["curve.maximum_power"] = qty("16", "unit.ampere")
			return vehicleRecord(t, fields)
		}, operation.OutcomeAcknowledgedUnverified},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRig(t, vehicleSpec(t, vector, fixture))
			t.Cleanup(rig.unregister)
			p := rig.plant
			expected := vector.Input.Expected
			var fields map[string]semreg.Value
			if err := json.Unmarshal([]byte(*expected.Expected.Text), &fields); err != nil {
				t.Fatal(err)
			}
			key := expected.Fact
			observed := tc.mutate(&key, fields)
			before := p.snapshot
			request := p.request(vector.Input.Arguments, 20*time.Second)
			var withdraw []semreg.CandidateID
			if key.FactID == coord+"curve.slots_present" {
				withdraw = []semreg.CandidateID{"candidate:primary"}
			}
			later := vehicleReadbackSnapshot(rig, key, observed, expected.Expected, withdraw)
			rig.use([]driver.SettingRoute{p.settingRoute(nil)}, before)
			rig.exec.complete = func(_ context.Context, d driver.Dispatch) (driver.Completion, error) {
				return readbackCompletion(d, later, "candidate:effect", "2", rig.now.Add(4*time.Second), operation.OutcomeAcknowledgedUnverified), nil
			}
			result := rig.invoke(context.Background(), request)
			if result.KernelOutcome != tc.want {
				t.Fatalf("result %+v, want %s", result, tc.want)
			}
		})
	}
}

func vehicleReadbackSnapshot(rig *rig, key semreg.FactKey, observed, valid semreg.Value, withdraw []semreg.CandidateID) semreg.Snapshot {
	wall := rig.now.Add(3 * time.Second)
	p := rig.plant
	if evse.New().ValidateFact(key, &observed) == nil {
		return p.laterFactReplacing(key, observed, wall, "candidate:effect", "2", withdraw)
	}
	later := p.laterFactReplacing(key, valid, wall, "candidate:effect", "2", withdraw)
	for i := range later.Facts {
		if reflect.DeepEqual(later.Facts[i].Key, key) {
			later.Facts[i].Candidates[0].Value = &observed
		}
	}
	return later
}

func vehicleRecord(t *testing.T, fields map[string]semreg.Value) semreg.Value {
	t.Helper()
	// The fixture uses ASCII field names. Canonicalize each kernel value before
	// assembling the object, then keep its field order deterministic.
	members := make(map[string]json.RawMessage, len(fields))
	for key, value := range fields {
		raw, err := semreg.CanonicalJSON(value)
		if err != nil {
			t.Fatal(err)
		}
		members[key] = raw
	}
	raw, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return textValue(string(raw))
}

func TestVehicleCoordinationReadRefusals(t *testing.T) {
	fixture := loadVehicleFixture(t)
	for _, read := range fixture.Reads {
		if read.Error == "" {
			continue
		}
		t.Run(read.ID, func(t *testing.T) {
			// Use a vehicle cut with curve state and without demand or plan
			// observations, then project the one supplied field.
			p := publishPlant(t, vehicleSpec(t, fixture.Vectors[1], fixture))
			dimensions := []semreg.Dimension{}
			for _, qualifier := range read.Qualifiers {
				dimensions = append(dimensions, selector(qualifier, qty("6", "unit.one")))
			}
			field := read.Fields[0]
			key := vehicleFact(p.resource, field.ID, dimensions...)
			wall := p.base.Add(time.Second)
			candidate := p.candidate(key, field.Value, wall, "2000", "candidate:read-probe", "1")
			batch := p.batch("batch:vehicle-read-probe", "2", string(p.snapshot.Revisions.Semantic), wall, "2000",
				[]semreg.FactCandidate{candidate}, semreg.ServiceInstance{}, semreg.CapabilityInstance{}, false)
			later, _, err := p.publication.Apply(batch, semreg.MonotonicPoint{ClockEpochID: "clock-epoch:pub", Nanoseconds: "2000"})
			if read.ID == "plan-curve-maximum-crosswire" {
				if err != nil {
					t.Fatal(err)
				}
				plan := vehicleFact(p.resource, coord+"plan.maximum_power", dimensions...)
				curveFound := false
				for _, envelope := range later.Facts {
					if reflect.DeepEqual(envelope.Key, plan) {
						t.Fatal("a curve observation populated the plan key")
					}
					curveFound = curveFound || reflect.DeepEqual(envelope.Key, key)
				}
				if !curveFound {
					t.Fatal("typed curve observation missing")
				}
				return
			}
			if semreg.ErrorIdentifier(err) != semreg.InvalidValue {
				t.Fatalf("expected invalid typed reading, got %v", err)
			}
		})
	}
}
