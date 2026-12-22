package graph_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

func sumCutID() semreg.Digest {
	sum := sha256.Sum256([]byte("sum-cut"))
	return semreg.Digest("sha256:" + hex.EncodeToString(sum[:]))
}

func sumRef(id string) semreg.DefinitionRef {
	return semreg.DefinitionRef{Pack: semreg.PackRef{ID: "pack.sum", Version: "1.0.0"}, ID: semreg.DefinitionID(id), Version: "1.0.0"}
}

func sumQuantity(coefficient string, exponent int32) *semreg.Value {
	return &semreg.Value{Kind: semreg.ValueQuantity, Quantity: &semreg.Quantity{
		Number: semreg.Decimal{Coefficient: coefficient, Exponent10: exponent}, Unit: "unit.watt",
	}}
}

func sumFact(subject, coefficient string, exponent int32, aggregation graph.Aggregation) graph.LensFact {
	value := sumQuantity(coefficient, exponent)
	return graph.LensFact{
		AssetID: semreg.AssetID("asset:" + subject), Definition: sumRef("sum.fact.power"),
		Key: semreg.FactKey{
			PackID: "pack.sum", PackVersion: "1.0.0", FactID: "sum.fact.power",
			Dimensions: []semreg.Dimension{{ID: "sum.dimension.device", Value: semreg.Value{Kind: semreg.ValueText, Text: &subject}}},
		},
		Subject: semreg.ResourceID(subject), Candidates: []semreg.FactCandidate{{
			CandidateID: semreg.CandidateID("candidate:" + subject), Value: value, Revision: "1",
		}},
		Conflicts: []semreg.Conflict{}, Revision: "1",
		Evaluation: []semreg.EvaluatedFact{{
			CandidateID: semreg.CandidateID("candidate:" + subject), CandidateRevision: "1",
			Freshness: semreg.FreshnessFresh, EffectiveAvailability: semreg.AvailabilityAvailable,
		}},
		Aggregation: aggregation, Direction: graph.DirectionNonNegative,
	}
}

func sumContains(from, to string, core graph.CoreType, orientation graph.Orientation) graph.LensRelation {
	return graph.LensRelation{
		AssetID: "asset:plant", Definition: semreg.PackElement(sumRef("sum.relation.contains")),
		From: semreg.ResourceID(from), To: semreg.ResourceID(to),
		State: semreg.LinkQualified, Coherence: graph.CoherenceCoherent, InPlane: true,
		CoreType: core, Orientation: orientation,
	}
}

func threeMemberResult() graph.LensResult {
	return graph.LensResult{
		Contract: graph.LensResultContract, Lens: "lens.sum",
		Cut: graph.CutRef{CutID: sumCutID(), Completeness: graph.CutComplete, Members: []graph.CutMember{}},
		Resources: []graph.LensResource{
			{Depth: 0, AssetID: "asset:system"},
			{Depth: 1, AssetID: "asset:a"},
			{Depth: 1, AssetID: "asset:b"},
			{Depth: 1, AssetID: "asset:c"},
		},
		Relations: []graph.LensRelation{
			sumContains("resource:system", "resource:a", graph.CoreContains, graph.OrientationAsCore),
			sumContains("resource:system", "resource:b", graph.CoreContains, graph.OrientationAsCore),
			sumContains("resource:system", "resource:c", graph.CoreContains, graph.OrientationAsCore),
		},
		Facts: []graph.LensFact{
			sumFact("resource:a", "2", 0, graph.AggregationMember),
			sumFact("resource:b", "30", -1, graph.AggregationMember),
			sumFact("resource:c", "4", 0, graph.AggregationMember),
			sumFact("resource:a", "100", 0, graph.AggregationAggregate),
			sumFact("resource:system", "20", 0, graph.AggregationAggregate),
		},
	}
}

func nestedResource(id, kind string, depth int) graph.LensResource {
	return graph.LensResource{
		Resource: semreg.Resource{ResourceID: semreg.ResourceID(id), Kind: semreg.DefinitionID(kind)},
		Depth:    depth, AssetID: semreg.AssetID("asset:" + id),
	}
}

func nestedFact(definition, subject, coefficient string) graph.LensFact {
	fact := sumFact(subject, coefficient, 0, graph.AggregationMember)
	fact.Definition = sumRef(definition)
	fact.Key.FactID = semreg.DefinitionID(definition)
	return fact
}

// nestedMemberResult is a system that groups two inverters, each of which
// contains phases. Phase power is 2, 3 and 4. Inverter power is 11 and 22.
func nestedMemberResult() graph.LensResult {
	return graph.LensResult{
		Contract: graph.LensResultContract, Lens: "lens.sum",
		Cut: graph.CutRef{CutID: sumCutID(), Completeness: graph.CutComplete, Members: []graph.CutMember{}},
		Resources: []graph.LensResource{
			nestedResource("resource:system", "resource.system", 0),
			nestedResource("resource:inv-a", "resource.inverter", 1),
			nestedResource("resource:inv-b", "resource.inverter", 1),
			nestedResource("resource:phase-a1", "resource.phase", 2),
			nestedResource("resource:phase-a2", "resource.phase", 2),
			nestedResource("resource:phase-b1", "resource.phase", 2),
		},
		Relations: []graph.LensRelation{
			sumContains("resource:system", "resource:inv-a", graph.CoreGroups, graph.OrientationAsCore),
			sumContains("resource:system", "resource:inv-b", graph.CoreGroups, graph.OrientationAsCore),
			sumContains("resource:inv-a", "resource:phase-a1", graph.CoreContains, graph.OrientationAsCore),
			sumContains("resource:inv-a", "resource:phase-a2", graph.CoreContains, graph.OrientationAsCore),
			sumContains("resource:inv-b", "resource:phase-b1", graph.CoreContains, graph.OrientationAsCore),
		},
		Facts: []graph.LensFact{
			nestedFact("sum.fact.power", "resource:phase-a1", "2"),
			nestedFact("sum.fact.power", "resource:phase-a2", "3"),
			nestedFact("sum.fact.power", "resource:phase-b1", "4"),
			nestedFact("sum.fact.inverter_power", "resource:inv-a", "11"),
			nestedFact("sum.fact.inverter_power", "resource:inv-b", "22"),
		},
	}
}

type directionMember struct {
	unstated      bool
	asset, source string
}

// directedResult makes the three member facts of threeMemberResult signed
// facts of one sign reference, each as members states.
func directedResult(members []directionMember) graph.LensResult {
	result := threeMemberResult()
	sign := semreg.PackElement(sumRef("sum.relation.supply"))
	for i, member := range members {
		fact := &result.Facts[i]
		fact.Direction, fact.Sign = graph.DirectionSigned, &graph.LensSign{Relation: &sign}
		fact.AssetID = semreg.AssetID("asset:" + member.asset)
		candidate := &fact.Candidates[0]
		if member.source != "" {
			source := semreg.SourceID("source:" + member.source)
			candidate.Origin.SourceID = &source
		}
		if member.unstated {
			candidate.Quality.Reasons = []semreg.DefinitionID{semreg.ReasonDirectionUnstated}
		}
	}
	return result
}

func requireSum(t *testing.T, got graph.MemberSum, coefficient string, exponent int32) {
	t.Helper()
	if got.Withheld || got.Reason != "" || got.Value == nil {
		t.Fatalf("sum = %+v, want value %s e%d", got, coefficient, exponent)
	}
	if got.Value.Unit != "unit.watt" || got.Value.Number.Coefficient != coefficient || got.Value.Number.Exponent10 != exponent {
		t.Fatalf("value = %+v, want %s e%d unit.watt", got.Value, coefficient, exponent)
	}
}

func requireWithheld(t *testing.T, got graph.MemberSum, reason graph.SumReason) {
	t.Helper()
	if !got.Withheld || got.Reason != reason || got.Value != nil {
		t.Fatalf("sum = %+v, want withheld %s", got, reason)
	}
}

func observedValue(facts []graph.LensFact, subject string) (string, bool) {
	for _, fact := range facts {
		if string(fact.Subject) != subject || fact.Aggregation != graph.AggregationAggregate || len(fact.Candidates) == 0 || fact.Candidates[0].Value == nil || fact.Candidates[0].Value.Quantity == nil {
			continue
		}
		return fact.Candidates[0].Value.Quantity.Number.Coefficient, true
	}
	return "", false
}

// identifiedMembers is threeMemberResult with resource ids and kinds, so a
// sum can tell a reached member from a resource the page did not list.
func identifiedMembers() graph.LensResult {
	result := threeMemberResult()
	result.Resources = []graph.LensResource{
		nestedResource("resource:system", "resource.system", 0),
		nestedResource("resource:a", "resource.inverter", 1),
		nestedResource("resource:b", "resource.inverter", 1),
		nestedResource("resource:c", "resource.inverter", 1),
	}
	return result
}

func dropSubject(result *graph.LensResult, id string, keepRelation bool) {
	var resources []graph.LensResource
	for _, resource := range result.Resources {
		if string(resource.Resource.ResourceID) != id {
			resources = append(resources, resource)
		}
	}
	result.Resources = resources
	if !keepRelation {
		var relations []graph.LensRelation
		for _, relation := range result.Relations {
			if string(relation.From) == id || string(relation.To) == id {
				continue
			}
			relations = append(relations, relation)
		}
		result.Relations = relations
	}
	var facts []graph.LensFact
	for _, fact := range result.Facts {
		if string(fact.Subject) == id && fact.Aggregation == graph.AggregationMember {
			continue
		}
		facts = append(facts, fact)
	}
	result.Facts = facts
}

func TestSumMembers(t *testing.T) {
	fact := sumRef("sum.fact.power")
	scope := semreg.ResourceID("resource:system")

	t.Run("three members and the observed aggregate", func(t *testing.T) {
		got, err := graph.SumMembers(threeMemberResult(), fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
		coefficient, ok := observedValue(got.Observed, "resource:system")
		if !ok || coefficient != "20" {
			t.Fatalf("observed = %+v", got.Observed)
		}
		for _, item := range got.Observed {
			if string(item.Subject) != "resource:system" {
				t.Fatalf("observed subject %s", item.Subject)
			}
		}
	})

	t.Run("observed holds only aggregates of the summed quantity", func(t *testing.T) {
		result := threeMemberResult()
		energy := sumFact("resource:system", "500", 0, graph.AggregationAggregate)
		energy.Definition = sumRef("sum.fact.energy")
		energy.Key.FactID = "sum.fact.energy"
		energy.Candidates[0].Value.Quantity.Unit = "unit.joule"
		total := sumFact("resource:system", "21", 0, graph.AggregationAggregate)
		total.Definition = sumRef("sum.fact.total_power")
		total.Key.FactID = "sum.fact.total_power"
		result.Facts = append(result.Facts, energy, total)
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
		if len(got.Observed) != 2 {
			t.Fatalf("observed = %+v, want the power aggregates only", got.Observed)
		}
		for _, item := range got.Observed {
			if item.Definition == sumRef("sum.fact.energy") {
				t.Fatalf("energy aggregate returned beside a power sum: %+v", got.Observed)
			}
		}
		withheld := result
		withheld.Relations = nil
		got, err = graph.SumMembers(withheld, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumNoCoverage)
		for _, item := range got.Observed {
			if item.Definition == sumRef("sum.fact.energy") {
				t.Fatalf("energy aggregate returned beside a withheld power sum: %+v", got.Observed)
			}
		}
	})

	t.Run("aggregate on a member is not added", func(t *testing.T) {
		got, err := graph.SumMembers(threeMemberResult(), fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
	})

	t.Run("inverse contains and groups", func(t *testing.T) {
		result := threeMemberResult()
		result.Relations = []graph.LensRelation{
			sumContains("resource:a", "resource:system", graph.CoreGroups, graph.OrientationInverse),
			sumContains("resource:b", "resource:system", graph.CoreContains, graph.OrientationInverse),
			sumContains("resource:c", "resource:system", graph.CoreGroups, graph.OrientationInverse),
		}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
	})

	t.Run("supplies is not membership", func(t *testing.T) {
		result := threeMemberResult()
		for i := range result.Relations {
			result.Relations[i].CoreType = graph.CoreSupplies
		}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumNoCoverage)
	})

	t.Run("no members is not zero", func(t *testing.T) {
		result := threeMemberResult()
		result.Relations = nil
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumNoCoverage)
		if coefficient, ok := observedValue(got.Observed, "resource:system"); !ok || coefficient != "20" {
			t.Fatalf("observed beside an empty scope = %+v", got.Observed)
		}
	})

	t.Run("same unit", func(t *testing.T) {
		result := threeMemberResult()
		result.Findings = []graph.CutFinding{{
			Kind: graph.CutSameUnit,
			Resources: []graph.CutResourceRef{
				{AssetID: "asset:a", ResourceID: "resource:a"},
				{AssetID: "asset:b", ResourceID: "resource:b"},
			},
		}}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumSameUnit)
	})

	t.Run("partial cut", func(t *testing.T) {
		result := threeMemberResult()
		result.Cut.Completeness = graph.CutPartial
		result.Cut.NotIncluded = []graph.NotIncludedAsset{{AssetID: "asset:missing", Reason: graph.NotIncludedSourceUnavailable}}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumPartialCut)
	})

	t.Run("partial without a not-included asset is summed", func(t *testing.T) {
		result := threeMemberResult()
		result.Cut.Completeness = graph.CutPartial
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
	})

	t.Run("unavailable member", func(t *testing.T) {
		result := threeMemberResult()
		result.Facts[1].Evaluation[0].EffectiveAvailability = semreg.AvailabilityUnavailable
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberUnavailable)
	})

	t.Run("stale member", func(t *testing.T) {
		result := threeMemberResult()
		result.Facts[1].Evaluation[0].Freshness = semreg.FreshnessStale
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberUnavailable)
	})

	t.Run("conflict", func(t *testing.T) {
		result := threeMemberResult()
		result.Facts[1].Conflicts = []semreg.Conflict{{ConflictID: "conflict:b", Kind: semreg.ConflictValue, Candidates: []semreg.CandidateID{"candidate:b", "candidate:b2"}, State: semreg.ConflictOpen}}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberConflict)
	})

	t.Run("mixed sign reference", func(t *testing.T) {
		result := threeMemberResult()
		left := sumRef("sum.relation.supply_left")
		right := sumRef("sum.relation.supply_right")
		for i := range result.Facts {
			if result.Facts[i].Aggregation != graph.AggregationMember {
				continue
			}
			result.Facts[i].Direction = graph.DirectionSigned
			sign := semreg.PackElement(left)
			if result.Facts[i].Subject == "resource:c" {
				sign = semreg.PackElement(right)
			}
			result.Facts[i].Sign = &graph.LensSign{Relation: &sign}
		}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMixedSign)
	})

	t.Run("one sign reference is added", func(t *testing.T) {
		result := threeMemberResult()
		sign := semreg.PackElement(sumRef("sum.relation.supply"))
		for i := range result.Facts {
			if result.Facts[i].Aggregation != graph.AggregationMember {
				continue
			}
			result.Facts[i].Direction = graph.DirectionSigned
			result.Facts[i].Sign = &graph.LensSign{Relation: &sign}
		}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
	})

	t.Run("nested subjects skip another kind", func(t *testing.T) {
		result := nestedMemberResult()
		phases, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, phases, "9", 0)
		inverters, err := graph.SumMembers(result, sumRef("sum.fact.inverter_power"), scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, inverters, "33", 0)
	})

	t.Run("missing nested subject withholds", func(t *testing.T) {
		result := nestedMemberResult()
		kept := make([]graph.LensFact, 0, len(result.Facts))
		for _, item := range result.Facts {
			if item.Subject == "resource:phase-b1" {
				continue
			}
			kept = append(kept, item)
		}
		result.Facts = kept
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberUnavailable)
	})

	for _, test := range []struct {
		name string
		// Each member is unstated or converted, on an asset and from a
		// source; an empty source is a candidate that names none.
		members  []directionMember
		withheld bool
		unstated bool
	}{
		{"unstated from one source and asset is added and marked",
			[]directionMember{{true, "a", "a"}, {true, "a", "a"}, {true, "a", "a"}}, false, true},
		{"unstated across assets is withheld",
			[]directionMember{{true, "a", "a"}, {true, "a", "a"}, {true, "b", "a"}}, true, false},
		{"unstated across sources is withheld",
			[]directionMember{{true, "a", "a"}, {true, "a", "a"}, {true, "a", "b"}}, true, false},
		{"unstated beside a converted value is withheld",
			[]directionMember{{true, "a", "a"}, {true, "a", "a"}, {false, "a", "a"}}, true, false},
		{"one unstated beside converted values is withheld",
			[]directionMember{{false, "a", "a"}, {false, "a", "a"}, {true, "a", "a"}}, true, false},
		{"unstated members that name no source are not shown to share one",
			[]directionMember{{true, "a", ""}, {true, "a", ""}, {true, "a", ""}}, true, false},
		{"converted across assets and sources is added",
			[]directionMember{{false, "a", "a"}, {false, "b", "b"}, {false, "c", ""}}, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := graph.SumMembers(directedResult(test.members), fact, scope)
			if err != nil {
				t.Fatal(err)
			}
			if test.withheld {
				requireWithheld(t, got, graph.SumDirectionUnstated)
				if got.DirectionUnstated {
					t.Fatalf("withheld sum is marked: %+v", got)
				}
				return
			}
			requireSum(t, got, "9", 0)
			if got.DirectionUnstated != test.unstated {
				t.Fatalf("direction unstated = %v, want %v", got.DirectionUnstated, test.unstated)
			}
		})
	}

	t.Run("one unstated member keeps its mark", func(t *testing.T) {
		result := directedResult([]directionMember{{true, "a", ""}, {false, "a", "a"}, {false, "a", "a"}})
		result.Relations = result.Relations[:1]
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "2", 0)
		if !got.DirectionUnstated {
			t.Fatalf("sum is not marked: %+v", got)
		}
	})

	t.Run("a converted candidate beside an unstated one gives the direction", func(t *testing.T) {
		result := directedResult([]directionMember{{false, "a", "a"}, {false, "b", "a"}, {false, "c", "a"}})
		second := result.Facts[0].Candidates[0]
		second.CandidateID = "candidate:resource:a:unstated"
		second.Quality.Reasons = []semreg.DefinitionID{semreg.ReasonDirectionUnstated}
		row := result.Facts[0].Evaluation[0]
		row.CandidateID = second.CandidateID
		for _, order := range [][]int{{0, 1}, {1, 0}} {
			both := []semreg.FactCandidate{result.Facts[0].Candidates[0], second}
			mixed := result
			mixed.Facts = append([]graph.LensFact(nil), result.Facts...)
			mixed.Facts[0].Candidates = []semreg.FactCandidate{both[order[0]], both[order[1]]}
			mixed.Facts[0].Evaluation = []semreg.EvaluatedFact{result.Facts[0].Evaluation[0], row}
			got, err := graph.SumMembers(mixed, fact, scope)
			if err != nil {
				t.Fatal(err)
			}
			requireSum(t, got, "9", 0)
			if got.DirectionUnstated {
				t.Fatalf("sum is marked: %+v", got)
			}
		}
	})

	t.Run("another reason or an unsigned fact does not withhold", func(t *testing.T) {
		other := directedResult([]directionMember{{false, "a", "a"}, {false, "b", "b"}, {false, "c", "c"}})
		other.Facts[0].Candidates[0].Quality.Reasons = []semreg.DefinitionID{"quality.reason.synthetic"}
		unsigned := directedResult([]directionMember{{true, "a", "a"}, {false, "b", "b"}, {true, "c", "c"}})
		for i := range unsigned.Facts {
			unsigned.Facts[i].Direction, unsigned.Facts[i].Sign = graph.DirectionNonNegative, nil
		}
		for _, result := range []graph.LensResult{other, unsigned} {
			got, err := graph.SumMembers(result, fact, scope)
			if err != nil {
				t.Fatal(err)
			}
			requireSum(t, got, "9", 0)
			if got.DirectionUnstated {
				t.Fatalf("sum is marked: %+v", got)
			}
		}
	})

	t.Run("signed fact without a named direction", func(t *testing.T) {
		result := directedResult([]directionMember{{false, "a", "a"}, {false, "a", "a"}, {false, "a", "a"}})
		result.Facts[1].Sign = &graph.LensSign{}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMixedSign)
	})

	t.Run("frontier omits a member the scope would reach", func(t *testing.T) {
		full, err := graph.SumMembers(identifiedMembers(), fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, full, "9", 0)
		bounded := identifiedMembers()
		dropSubject(&bounded, "resource:c", false)
		bounded.Frontier = []graph.FrontierEntry{{
			ResourceID: "resource:system", Reason: graph.FrontierFanoutLimit, NotFollowed: 1,
		}}
		got, err := graph.SumMembers(bounded, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberUnavailable)
		if coefficient, ok := observedValue(got.Observed, "resource:system"); !ok || coefficient != "20" {
			t.Fatalf("observed = %+v", got.Observed)
		}
	})

	t.Run("depth limit on a reached member", func(t *testing.T) {
		full, err := graph.SumMembers(nestedMemberResult(), sumRef("sum.fact.inverter_power"), scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, full, "33", 0)
		bounded := nestedMemberResult()
		var resources []graph.LensResource
		for _, resource := range bounded.Resources {
			if resource.Resource.Kind == "resource.phase" {
				continue
			}
			resources = append(resources, resource)
		}
		bounded.Resources = resources
		var relations []graph.LensRelation
		for _, relation := range bounded.Relations {
			if relation.From == "resource:inv-a" || relation.From == "resource:inv-b" {
				continue
			}
			relations = append(relations, relation)
		}
		bounded.Relations = relations
		var facts []graph.LensFact
		for _, item := range bounded.Facts {
			if item.Definition.ID == "sum.fact.power" {
				continue
			}
			facts = append(facts, item)
		}
		bounded.Facts = facts
		bounded.Frontier = []graph.FrontierEntry{{
			ResourceID: "resource:inv-a", Reason: graph.FrontierDepthLimit, NotFollowed: 2,
		}}
		got, err := graph.SumMembers(bounded, sumRef("sum.fact.inverter_power"), scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberUnavailable)
	})

	t.Run("later page omits a member the scope would reach", func(t *testing.T) {
		full, err := graph.SumMembers(identifiedMembers(), fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, full, "9", 0)
		paged := identifiedMembers()
		dropSubject(&paged, "resource:c", true)
		token := "later-page"
		paged.NextPage = &token
		got, err := graph.SumMembers(paged, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireWithheld(t, got, graph.SumMemberUnavailable)
		if coefficient, ok := observedValue(got.Observed, "resource:system"); !ok || coefficient != "20" {
			t.Fatalf("observed = %+v", got.Observed)
		}
	})

	t.Run("frontier outside the scope is summed", func(t *testing.T) {
		result := identifiedMembers()
		result.Frontier = []graph.FrontierEntry{{
			ResourceID: "resource:meter", Reason: graph.FrontierDepthLimit, NotFollowed: 2,
		}}
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
	})

	t.Run("later page that lists the scope and its members is summed", func(t *testing.T) {
		result := identifiedMembers()
		token := "later-page"
		result.NextPage = &token
		got, err := graph.SumMembers(result, fact, scope)
		if err != nil {
			t.Fatal(err)
		}
		requireSum(t, got, "9", 0)
	})
}

// TestSumMembersDefinitionFields varies every field of the fact definition and
// the scope. pack id, pack version, fact id and fact version each select no
// member fact, so a sum that ignored that field would still return 9.
// scope selects the resources reached from that resource; a sum that ignored
// it would still return 9.
func TestSumMembersDefinitionFields(t *testing.T) {
	base := sumRef("sum.fact.power")
	scope := semreg.ResourceID("resource:system")
	mutations := []struct {
		name string
		edit func(*semreg.DefinitionRef, *semreg.ResourceID)
		want graph.SumReason
	}{
		{"pack id", func(def *semreg.DefinitionRef, _ *semreg.ResourceID) { def.Pack.ID = "pack.other" }, graph.SumMemberUnavailable},
		{"pack version", func(def *semreg.DefinitionRef, _ *semreg.ResourceID) { def.Pack.Version = "1.2.0" }, graph.SumMemberUnavailable},
		{"fact id", func(def *semreg.DefinitionRef, _ *semreg.ResourceID) { def.ID = "sum.fact.other" }, graph.SumMemberUnavailable},
		{"fact version", func(def *semreg.DefinitionRef, _ *semreg.ResourceID) { def.Version = "1.0.1" }, graph.SumMemberUnavailable},
		{"scope", func(_ *semreg.DefinitionRef, scope *semreg.ResourceID) { *scope = "resource:a" }, graph.SumNoCoverage},
	}
	for _, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			def := base
			id := scope
			mutation.edit(&def, &id)
			got, err := graph.SumMembers(threeMemberResult(), def, id)
			if err != nil {
				t.Fatal(err)
			}
			requireWithheld(t, got, mutation.want)
		})
	}
}
