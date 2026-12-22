package graph

import (
	"math/big"
	"sort"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// SumReason is why a member sum is withheld (SUM-2, SUM-3, SUM-4, SUM-5).
type SumReason string

// SumReason values. A withheld sum is not zero and not a partial total.
const (
	SumNoCoverage        SumReason = "no_coverage"
	SumSameUnit          SumReason = "same_unit"
	SumMemberUnavailable SumReason = "member_unavailable"
	SumMemberConflict    SumReason = "member_conflict"
	SumPartialCut        SumReason = "partial_cut"
	SumMixedSign         SumReason = "mixed_sign_reference"
	SumDirectionUnstated SumReason = "direction_unstated"
)

// MemberSum is a sum of member facts or a withheld reason. Observed carries
// the source-reported aggregates of the scope that are comparable with the
// summed definition and is never merged into Value (SUM-6). DirectionUnstated
// marks a Value added from members of one source and asset whose source states
// no direction: its sign is not the direction of the element (EN-4, SUM-5).
type MemberSum struct {
	Withheld          bool             `json:"withheld"`
	Reason            SumReason        `json:"reason,omitempty"`
	Value             *semreg.Quantity `json:"value,omitempty"`
	DirectionUnstated bool             `json:"direction_unstated,omitempty"`
	Observed          []LensFact       `json:"observed,omitempty"`
}

// SumMembers adds the member facts of one definition on the resources reached
// from scope through coherent contains or groups instances (SUM-1, SUM-2).
// When those facts name a subject kind, only reached resources of that kind
// are summands, so a container of another kind does not withhold the sum.
// An aggregate is never added. The scope's own aggregate is returned beside
// the sum. A frontier or a later page that omits resources the scope would
// reach withholds the sum instead of returning the reached subset (SUM-4).
func SumMembers(result LensResult, fact semreg.DefinitionRef, scope semreg.ResourceID) (MemberSum, error) {
	if err := fact.Validate(); err != nil {
		return MemberSum{}, err
	}
	if err := scope.Validate(); err != nil {
		return MemberSum{}, err
	}
	observed := observedAggregates(result, fact, scope)
	if result.Cut.Completeness == CutPartial && len(result.Cut.NotIncluded) > 0 {
		return withheldSum(SumPartialCut, observed), nil
	}
	members := scopeMembers(result, scope)
	if len(members) == 0 {
		return withheldSum(SumNoCoverage, observed), nil
	}
	if sameUnitMembers(result, members) {
		return withheldSum(SumSameUnit, observed), nil
	}
	if reachOmits(result, scope, members) {
		return withheldSum(SumMemberUnavailable, observed), nil
	}
	subjects := sumSubjects(result, fact, members)
	quantities := make([]semreg.Quantity, 0, len(subjects))
	chosen := make([]LensFact, 0, len(subjects))
	conflict := false
	unavailable := false
	for _, id := range subjects {
		facts := memberFacts(result, fact, id)
		quantity, reason, err := classifyMember(facts)
		if err != nil {
			return MemberSum{}, err
		}
		switch reason {
		case SumMemberConflict:
			conflict = true
		case SumMemberUnavailable:
			unavailable = true
		default:
			quantities = append(quantities, quantity)
			chosen = append(chosen, facts[0])
		}
	}
	if conflict {
		return withheldSum(SumMemberConflict, observed), nil
	}
	if unavailable {
		return withheldSum(SumMemberUnavailable, observed), nil
	}
	if reason := signReason(chosen); reason != "" {
		return withheldSum(reason, observed), nil
	}
	unstated, reason := directionReason(chosen)
	if reason != "" {
		return withheldSum(reason, observed), nil
	}
	value, err := canonicalSum(quantities)
	if err != nil {
		return MemberSum{}, err
	}
	return MemberSum{Value: &value, DirectionUnstated: unstated, Observed: observed}, nil
}

func withheldSum(reason SumReason, observed []LensFact) MemberSum {
	return MemberSum{Withheld: true, Reason: reason, Observed: observed}
}

// observedAggregates returns the aggregates on scope that are comparable with
// the summed definition (SUM-6): the definition itself, or an aggregate whose
// quantity values all carry a unit that the member facts of the definition
// carry in result. An aggregate of another quantity, such as energy beside a
// power sum, is not returned.
func observedAggregates(result LensResult, fact semreg.DefinitionRef, scope semreg.ResourceID) []LensFact {
	units := map[semreg.DefinitionID]struct{}{}
	for _, item := range result.Facts {
		if item.Aggregation != AggregationMember || item.Definition != fact {
			continue
		}
		for _, candidate := range item.Candidates {
			if candidate.Value != nil && candidate.Value.Quantity != nil {
				units[candidate.Value.Quantity.Unit] = struct{}{}
			}
		}
	}
	var out []LensFact
	for _, item := range result.Facts {
		if item.Subject != scope || item.Aggregation != AggregationAggregate {
			continue
		}
		if item.Definition == fact || sameQuantityUnits(item, units) {
			out = append(out, item)
		}
	}
	return out
}

func sameQuantityUnits(fact LensFact, units map[semreg.DefinitionID]struct{}) bool {
	matched := false
	for _, candidate := range fact.Candidates {
		if candidate.Value == nil {
			continue
		}
		if candidate.Value.Quantity == nil {
			return false
		}
		if _, ok := units[candidate.Value.Quantity.Unit]; !ok {
			return false
		}
		matched = true
	}
	return matched
}

// sumSubjects returns the reached members that are summands of fact.
// With no member fact of that definition, or with a member whose kind is
// unnamed, every reached member stays a summand. Otherwise the facts name
// the subject kinds, and a reached resource of another kind is left out.
func sumSubjects(result LensResult, fact semreg.DefinitionRef, members []semreg.ResourceID) []semreg.ResourceID {
	kindOf := make(map[semreg.ResourceID]semreg.DefinitionID, len(result.Resources))
	for _, resource := range result.Resources {
		kindOf[resource.Resource.ResourceID] = resource.Resource.Kind
	}
	for _, id := range members {
		if kindOf[id] == "" {
			return members
		}
	}
	memberSet := make(map[semreg.ResourceID]struct{}, len(members))
	for _, id := range members {
		memberSet[id] = struct{}{}
	}
	kinds := map[semreg.DefinitionID]struct{}{}
	for _, item := range result.Facts {
		if item.Aggregation != AggregationMember || item.Definition != fact {
			continue
		}
		if _, ok := memberSet[item.Subject]; !ok {
			continue
		}
		if kind := kindOf[item.Subject]; kind != "" {
			kinds[kind] = struct{}{}
		}
	}
	if len(kinds) == 0 {
		return members
	}
	subjects := make([]semreg.ResourceID, 0, len(members))
	for _, id := range members {
		if _, ok := kinds[kindOf[id]]; ok {
			subjects = append(subjects, id)
		}
	}
	if len(subjects) == 0 {
		return members
	}
	return subjects
}

// reachOmits reports that result leaves out resources scope would reach, so
// the reached subset is not a total (SUM-4). A frontier entry on the scope
// or on a reached member stopped before every instance was followed. A later
// page that does not list the scope or a reached member leaves out the
// instances anchored on the missing resource.
func reachOmits(result LensResult, scope semreg.ResourceID, members []semreg.ResourceID) bool {
	closure := make(map[semreg.ResourceID]struct{}, 1+len(members))
	closure[scope] = struct{}{}
	for _, id := range members {
		closure[id] = struct{}{}
	}
	for _, entry := range result.Frontier {
		if entry.NotFollowed <= 0 {
			continue
		}
		if _, ok := closure[entry.ResourceID]; ok {
			return true
		}
	}
	if result.NextPage == nil || *result.NextPage == "" {
		return false
	}
	listed := make(map[semreg.ResourceID]struct{}, len(result.Resources))
	for _, resource := range result.Resources {
		if resource.Resource.ResourceID == "" {
			continue
		}
		listed[resource.Resource.ResourceID] = struct{}{}
	}
	for id := range closure {
		if _, ok := listed[id]; !ok {
			return true
		}
	}
	return false
}

func scopeMembers(result LensResult, scope semreg.ResourceID) []semreg.ResourceID {
	type edge struct {
		whole semreg.ResourceID
		part  semreg.ResourceID
	}
	var edges []edge
	for _, relation := range result.Relations {
		if relation.State != semreg.LinkQualified || relation.Coherence != CoherenceCoherent {
			continue
		}
		if relation.CoreType != CoreContains && relation.CoreType != CoreGroups {
			continue
		}
		whole, part := relation.From, relation.To
		if relation.Orientation == OrientationInverse {
			whole, part = part, whole
		}
		edges = append(edges, edge{whole: whole, part: part})
	}
	seen := map[semreg.ResourceID]struct{}{scope: {}}
	current := []semreg.ResourceID{scope}
	var members []semreg.ResourceID
	for len(current) > 0 {
		var next []semreg.ResourceID
		for _, id := range current {
			for _, item := range edges {
				if item.whole != id {
					continue
				}
				if _, ok := seen[item.part]; ok {
					continue
				}
				seen[item.part] = struct{}{}
				members = append(members, item.part)
				next = append(next, item.part)
			}
		}
		current = next
	}
	sort.Slice(members, func(i, j int) bool { return members[i] < members[j] })
	return members
}

func sameUnitMembers(result LensResult, members []semreg.ResourceID) bool {
	set := map[semreg.ResourceID]struct{}{}
	for _, id := range members {
		set[id] = struct{}{}
	}
	for _, finding := range result.Findings {
		if finding.Kind != CutSameUnit {
			continue
		}
		count := 0
		for _, resource := range finding.Resources {
			if _, ok := set[resource.ResourceID]; ok {
				count++
			}
		}
		if count >= 2 {
			return true
		}
	}
	return false
}

func memberFacts(result LensResult, fact semreg.DefinitionRef, subject semreg.ResourceID) []LensFact {
	var out []LensFact
	for _, item := range result.Facts {
		if item.Subject == subject && item.Aggregation == AggregationMember && item.Definition == fact {
			out = append(out, item)
		}
	}
	return out
}

func classifyMember(facts []LensFact) (semreg.Quantity, SumReason, error) {
	if len(facts) == 0 {
		return semreg.Quantity{}, SumMemberUnavailable, nil
	}
	if len(facts) > 1 {
		return semreg.Quantity{}, SumMemberConflict, nil
	}
	fact := facts[0]
	if len(fact.Conflicts) > 0 {
		return semreg.Quantity{}, SumMemberConflict, nil
	}
	if len(fact.Candidates) == 0 {
		return semreg.Quantity{}, SumMemberUnavailable, nil
	}
	rows := map[semreg.CandidateID]semreg.EvaluatedFact{}
	for _, row := range fact.Evaluation {
		rows[row.CandidateID] = row
	}
	var quantity *semreg.Quantity
	unequal := false
	unusable := false
	for _, candidate := range fact.Candidates {
		row, ok := rows[candidate.CandidateID]
		if !ok || !memberUsable(row) {
			unusable = true
		}
		if candidate.Value == nil {
			unusable = true
			continue
		}
		if candidate.Value.Kind != semreg.ValueQuantity || candidate.Value.Quantity == nil {
			return semreg.Quantity{}, "", sumError(semreg.InvalidValue, "member fact is not a quantity")
		}
		if quantity == nil {
			copied := *candidate.Value.Quantity
			quantity = &copied
			continue
		}
		if quantity.Unit != candidate.Value.Quantity.Unit || quantity.Number != candidate.Value.Quantity.Number {
			unequal = true
		}
	}
	if unequal {
		return semreg.Quantity{}, SumMemberConflict, nil
	}
	if unusable || quantity == nil {
		return semreg.Quantity{}, SumMemberUnavailable, nil
	}
	return *quantity, "", nil
}

func memberUsable(row semreg.EvaluatedFact) bool {
	if row.Freshness != semreg.FreshnessFresh {
		return false
	}
	return row.EffectiveAvailability == semreg.AvailabilityAvailable || row.EffectiveAvailability == semreg.AvailabilityDegraded
}

// signReason requires signed members to share one sign reference (SUM-5).
func signReason(facts []LensFact) SumReason {
	signed := 0
	for _, fact := range facts {
		if fact.Direction == DirectionSigned {
			signed++
		}
	}
	if signed == 0 {
		return ""
	}
	if signed != len(facts) {
		return SumMixedSign
	}
	var relation *ElementRef
	for _, fact := range facts {
		if fact.Sign == nil || fact.Sign.Relation == nil {
			return SumMixedSign
		}
		if relation == nil {
			relation = fact.Sign.Relation
			continue
		}
		if *relation != *fact.Sign.Relation {
			return SumMixedSign
		}
	}
	return ""
}

// directionReason applies the unstated-direction part of SUM-5 to the chosen
// member facts. A value whose source states no direction is never added to a
// converted value, nor across sources or assets: that withholds the sum. When
// every signed member is unstated and from one source and asset, they are
// added and unstated is true. A member without a source identity cannot be
// shown to share one with another member.
func directionReason(facts []LensFact) (unstated bool, reason SumReason) {
	marked := 0
	assets := map[semreg.AssetID]struct{}{}
	sources := map[semreg.SourceID]struct{}{}
	unsourced := false
	for _, fact := range facts {
		if fact.Direction != DirectionSigned || !memberUnstated(fact) {
			continue
		}
		marked++
		assets[fact.AssetID] = struct{}{}
		for _, candidate := range fact.Candidates {
			if candidate.Origin.SourceID == nil {
				unsourced = true
				continue
			}
			sources[*candidate.Origin.SourceID] = struct{}{}
		}
	}
	if marked == 0 {
		return false, ""
	}
	acrossSources := marked > 1 && (unsourced || len(sources) > 1)
	if marked != len(facts) || len(assets) > 1 || acrossSources {
		return false, SumDirectionUnstated
	}
	return true, ""
}

// memberUnstated reports that no candidate of the member fact is in the
// direction of its element. A candidate without the mark is converted, and
// classifyMember has already required every candidate to carry one value.
func memberUnstated(fact LensFact) bool {
	for _, candidate := range fact.Candidates {
		if !candidate.Quality.DirectionUnstated() {
			return false
		}
	}
	return len(fact.Candidates) > 0
}

func canonicalSum(values []semreg.Quantity) (semreg.Quantity, error) {
	if len(values) == 0 {
		return semreg.Quantity{}, sumError(semreg.InvalidValue, "empty sum")
	}
	unit := values[0].Unit
	if err := unit.Validate(); err != nil {
		return semreg.Quantity{}, err
	}
	sum := new(big.Int)
	ten := big.NewInt(10)
	for _, value := range values {
		if value.Unit != unit {
			return semreg.Quantity{}, sumError(semreg.InvalidValue, "member units differ")
		}
		if value.Number.Exponent10 < -18 || value.Number.Exponent10 > 18 {
			return semreg.Quantity{}, sumError(semreg.InvalidDecimal, "member decimal")
		}
		coefficient := new(big.Int)
		if _, ok := coefficient.SetString(value.Number.Coefficient, 10); !ok {
			return semreg.Quantity{}, sumError(semreg.InvalidDecimal, "member decimal")
		}
		shift := int64(value.Number.Exponent10) + 18
		scale := new(big.Int).Exp(ten, big.NewInt(shift), nil)
		sum.Add(sum, new(big.Int).Mul(coefficient, scale))
	}
	exponent := int32(-18)
	for sum.Sign() != 0 {
		remainder := new(big.Int)
		quotient, _ := new(big.Int).QuoRem(sum, ten, remainder)
		if remainder.Sign() != 0 {
			break
		}
		if exponent == 18 {
			return semreg.Quantity{}, sumError(semreg.InvalidDecimal, "sum exponent")
		}
		sum = quotient
		exponent++
	}
	if sum.Sign() == 0 {
		return semreg.Quantity{Number: semreg.Decimal{Coefficient: "0", Exponent10: 0}, Unit: unit}, nil
	}
	return semreg.Quantity{Number: semreg.Decimal{Coefficient: sum.String(), Exponent10: exponent}, Unit: unit}, nil
}

func sumError(id semreg.ErrorID, detail string) error {
	return &semreg.Error{ID: id, Detail: "graph sum: " + detail}
}
