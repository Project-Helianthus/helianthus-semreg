package roweval

import (
	"cmp"
	"fmt"
	"math/big"
	"reflect"
	"slices"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

func checkProduct(row ReadRow, catalog []v1.DefinitionIndex) (Reason, string) {
	c := row.ToRegistry
	if c.Numeric != nil || len(c.Symbols) != 0 || c.Round != "" || c.Hook != "" {
		return ReasonConversion, "a product read cannot also convert or round a single input"
	}
	left, right := row.Product[0].Fact, row.Product[1].Fact
	if sameFact(left, right) || sameFact(left, row.Fact) || sameFact(right, row.Fact) {
		return ReasonProductOperand, "product operands must be distinct from each other and the result"
	}
	for _, operand := range row.Product {
		if !hasDefinition(catalog, operand.Fact, func(i v1.DefinitionIndex) []v1.DefinitionRef { return i.Fields }) {
			return ReasonUnresolvedDef, fmt.Sprintf("product fact %q is not in the catalog", operand.Fact.ID)
		}
		if err := operand.Unit.Validate(); err != nil {
			return ReasonUnit, fmt.Sprintf("product fact %q unit: %v", operand.Fact.ID, err)
		}
	}
	return "", ""
}

func sameFact(a, b v1.DefinitionRef) bool { return a.Pack == b.Pack && a.ID == b.ID }

func evaluateProduct[S any](row ReadRow, a Acquired[S], key v1.FactKey) (v1.Value, *v1.Derivation, Reason, string, error) {
	if reason, detail := checkProduct(row, a.Roles.Catalog); reason != "" {
		return v1.Value{}, nil, reason, detail, nil
	}
	if a.Observation.Validate() != nil {
		return v1.Value{}, nil, ReasonProductOperand, "missing or invalid product observation", nil
	}

	var paths [2]v1.SourcePathRef
	var numbers [2]*big.Rat
	for i, operand := range a.ProductInputs {
		var detail string
		paths[i], numbers[i], detail = readProductOperand(operand, row.Product[i], key.Dimensions, a.Observation, a.Receipt)
		if detail != "" {
			return v1.Value{}, nil, ReasonProductOperand, fmt.Sprintf("operand %q: %s", row.Product[i].Fact.ID, detail), nil
		}
	}
	if paths[0] != paths[1] || a.ProductInputs[0].CandidateID == a.ProductInputs[1].CandidateID {
		return v1.Value{}, nil, ReasonProductOperand, "operands must be distinct candidates on one native source path", nil
	}
	number, err := decimalOf(numbers[0].Mul(numbers[0], numbers[1]), "")
	if err != nil {
		return v1.Value{}, nil, ReasonConversion, err.Error(), nil
	}
	if a.Template.Origin.Kind != v1.OriginDerived || a.Template.Quality.Assertion != v1.AssertionInferred ||
		a.Template.Derivation == nil || !sameReceipt(a.Template.Times, a.Receipt) {
		return v1.Value{}, nil, "", "", &InputError{Kind: InputMissingMetadata, Detail: "product requires an inferred, derived template for its acquisition"}
	}

	derivation := *a.Template.Derivation
	derivation.Inputs = make([]v1.DerivationInput, len(a.ProductInputs))
	for i, operand := range a.ProductInputs {
		if operand.CandidateID == a.Template.CandidateID {
			return v1.Value{}, nil, ReasonProductOperand, "product cannot reference its own candidate", nil
		}
		derivation.Inputs[i] = v1.DerivationInput{CandidateID: operand.CandidateID,
			CandidateRevision: operand.Revision, SourcePaths: []v1.SourcePathRef{paths[i]}}
	}
	slices.SortFunc(derivation.Inputs, func(a, b v1.DerivationInput) int { return cmp.Compare(a.CandidateID, b.CandidateID) })
	derivation.Evidence = addObservation(derivation.Evidence, a.Observation)
	return quantityOf(number, row.Unit), &derivation, "", "", nil
}

func readProductOperand(candidate *v1.FactCandidate, spec ProductOperand, dimensions []v1.Dimension, observation v1.EvidenceRef, receipt Receipt) (v1.SourcePathRef, *big.Rat, string) {
	if candidate == nil {
		return v1.SourcePathRef{}, nil, "missing candidate"
	}
	if err := candidate.Validate(); err != nil {
		return v1.SourcePathRef{}, nil, err.Error()
	}
	if candidate.Origin.Kind != v1.OriginNativeObservation || candidate.Quality.Assertion != v1.AssertionObserved ||
		candidate.Quality.Validity == v1.ValidityBad || candidate.Quality.Availability == v1.AvailabilityUnavailable ||
		candidate.Value == nil {
		return v1.SourcePathRef{}, nil, "no valid native value available"
	}
	key := candidate.Key
	if key.PackID != spec.Fact.Pack.ID || key.PackVersion != spec.Fact.Pack.Version || key.FactID != spec.Fact.ID ||
		!reflect.DeepEqual(key.Dimensions, dimensions) {
		return v1.SourcePathRef{}, nil, "fact key does not match the product operand and subject"
	}
	if !slices.Contains(candidate.Evidence, observation) || !sameReceipt(candidate.Times, receipt) {
		return v1.SourcePathRef{}, nil, "candidate belongs to a different acquisition"
	}
	if candidate.Value.Kind != v1.ValueQuantity || candidate.Value.Quantity.Unit != spec.Unit {
		return v1.SourcePathRef{}, nil, "candidate does not supply a quantity in the declared operand unit"
	}
	number, err := ratOf(candidate.Value.Quantity.Number)
	if err != nil {
		return v1.SourcePathRef{}, nil, err.Error()
	}
	path := v1.SourcePathRef{BindingID: *candidate.BindingID, SourceID: *candidate.Origin.SourceID,
		SourceEpochID: *candidate.SourceEpochID, DriverGeneration: *candidate.DriverGeneration}
	return path, number, ""
}

func sameReceipt(times v1.Times, receipt Receipt) bool {
	return times.ReceivedAt == receipt.ReceivedAt && times.ReceiptMonotonic == receipt.Monotonic
}

func addObservation(evidence []v1.EvidenceRef, observation v1.EvidenceRef) []v1.EvidenceRef {
	evidence = slices.Clone(evidence)
	if !slices.Contains(evidence, observation) {
		evidence = append(evidence, observation)
	}
	slices.SortFunc(evidence, func(a, b v1.EvidenceRef) int {
		return cmp.Or(cmp.Compare(a.Owner, b.Owner), cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Contract, b.Contract), cmp.Compare(a.Digest, b.Digest))
	})
	return evidence
}
