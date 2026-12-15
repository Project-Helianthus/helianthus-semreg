package graph

import (
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
)

// FieldMetadataState distinguishes a known declaration from its absence.
type FieldMetadataState string

const (
	FieldMetadataDeclared      FieldMetadataState = "declared"
	FieldMetadataUnknown       FieldMetadataState = "unknown"
	FieldMetadataUnbounded     FieldMetadataState = "unbounded"
	FieldMetadataNotApplicable FieldMetadataState = "not_applicable"
)

// CatalogFieldMetadata is the declared metadata for one exact pack definition.
type CatalogFieldMetadata struct {
	Definition semreg.DefinitionRef   `json:"definition"`
	ValueKind  semreg.ValueKind       `json:"value_kind"`
	Unit       CatalogFieldUnit       `json:"unit"`
	Minimum    CatalogFieldBound      `json:"minimum"`
	Maximum    CatalogFieldBound      `json:"maximum"`
	Symbols    CatalogFieldVocabulary `json:"symbols"`
}

// CatalogFieldUnit carries an exact unit reference when declared.
type CatalogFieldUnit struct {
	State FieldMetadataState    `json:"state"`
	Ref   *semreg.DefinitionRef `json:"ref,omitempty"`
}

// CatalogFieldBound carries an exact numeric endpoint when declared.
type CatalogFieldBound struct {
	State     FieldMetadataState `json:"state"`
	Value     *semreg.Decimal    `json:"value,omitempty"`
	Inclusive *bool              `json:"inclusive,omitempty"`
}

// CatalogFieldVocabulary carries the complete declared vocabulary when available.
type CatalogFieldVocabulary struct {
	State  FieldMetadataState   `json:"state"`
	Values []CatalogFieldSymbol `json:"values,omitempty"`
}

// CatalogFieldSymbol identifies a declared symbol without observation state.
type CatalogFieldSymbol struct {
	Namespace semreg.DefinitionID `json:"namespace"`
	Token     string              `json:"token"`
}

// FieldMetadata returns detached pack declarations in exact definition order.
// A catalog that has only been decoded supplies no field metadata.
func (c *Catalog) FieldMetadata() []CatalogFieldMetadata {
	out := make([]CatalogFieldMetadata, len(c.fieldMetadata))
	for i, field := range c.fieldMetadata {
		out[i] = field
		if field.Unit.Ref != nil {
			unit := *field.Unit.Ref
			out[i].Unit.Ref = &unit
		}
		out[i].Minimum = cloneFieldBound(field.Minimum)
		out[i].Maximum = cloneFieldBound(field.Maximum)
		out[i].Symbols.Values = slices.Clone(field.Symbols.Values)
	}
	return out
}

func cloneFieldBound(bound CatalogFieldBound) CatalogFieldBound {
	if bound.Value != nil {
		value := *bound.Value
		bound.Value = &value
	}
	if bound.Inclusive != nil {
		inclusive := *bound.Inclusive
		bound.Inclusive = &inclusive
	}
	return bound
}

func catalogFieldMetadata(elements []Element, registry *semreg.PackMetadataRegistry) []CatalogFieldMetadata {
	selected := make(map[semreg.DefinitionRef]struct{})
	add := func(element ElementRef) {
		if ref, isPack := element.DefinitionRef(); isPack {
			selected[ref] = struct{}{}
		}
	}
	for _, element := range elements {
		if element.Fact != nil {
			add(element.Ref)
		}
		if element.Operation != nil {
			add(element.Operation.Argument)
			for _, parameter := range element.Operation.Parameters {
				add(parameter)
			}
		}
	}
	refs := make([]semreg.DefinitionRef, 0, len(selected))
	for ref := range selected {
		refs = append(refs, ref)
	}
	sortDefinitionRefs(refs)
	result := make([]CatalogFieldMetadata, 0, len(refs))
	for _, ref := range refs {
		if field, ok := registry.Field(ref); ok {
			result = append(result, catalogField(field))
		}
	}
	return result
}

func catalogField(field semreg.FieldMetadata) CatalogFieldMetadata {
	result := CatalogFieldMetadata{
		Definition: field.Ref, ValueKind: field.ValueKind,
		Unit:    CatalogFieldUnit{State: FieldMetadataNotApplicable},
		Minimum: CatalogFieldBound{State: FieldMetadataNotApplicable},
		Maximum: CatalogFieldBound{State: FieldMetadataNotApplicable},
		Symbols: CatalogFieldVocabulary{State: FieldMetadataNotApplicable},
	}
	switch field.ValueKind {
	case semreg.ValueQuantity:
		// A field with no canonical unit declaration differs from one
		// that explicitly declares the dimensionless unit.
		result.Unit = CatalogFieldUnit{State: FieldMetadataUnknown}
		if field.CanonicalUnit != nil {
			result.Unit = CatalogFieldUnit{State: FieldMetadataDeclared, Ref: field.CanonicalUnit}
		}
		result.Minimum = fieldBound(field.Minimum)
		result.Maximum = fieldBound(field.Maximum)
	case semreg.ValueSymbol, semreg.ValueSymbols:
		result.Symbols.State = FieldMetadataUnknown
		if len(field.Symbols) > 0 {
			result.Symbols.State = FieldMetadataDeclared
			result.Symbols.Values = make([]CatalogFieldSymbol, len(field.Symbols))
			for i, token := range field.Symbols {
				result.Symbols.Values[i] = CatalogFieldSymbol{Namespace: field.Ref.ID, Token: token}
			}
		}
	}
	return result
}

func fieldBound(bound semreg.FieldBoundMetadata) CatalogFieldBound {
	if !bound.Known {
		return CatalogFieldBound{State: FieldMetadataUnknown}
	}
	if bound.Value == nil {
		return CatalogFieldBound{State: FieldMetadataUnbounded}
	}
	return CatalogFieldBound{State: FieldMetadataDeclared, Value: bound.Value, Inclusive: &bound.Inclusive}
}
