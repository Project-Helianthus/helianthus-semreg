package semreg

import (
	"encoding/json"
	"fmt"
	"reflect"
)

// OwnerKind identifies the ownership arm of a catalog entry.
type OwnerKind string

const (
	OwnerPack   OwnerKind = "pack"
	OwnerCore   OwnerKind = "core"
	OwnerNative OwnerKind = "native"
)

// ElementOwner is the comparable owner of a catalog entry. Exactly one of Pack,
// Contract or Repository is selected by Kind.
type ElementOwner struct {
	Kind       OwnerKind
	Pack       PackRef
	Contract   ContractVersion
	Repository string
}

// ElementRef identifies one exact element of the catalog.
type ElementRef struct {
	Owner   ElementOwner    `json:"owner"`
	ID      DefinitionID    `json:"id"`
	Version SemanticVersion `json:"version"`
}

// PackElement converts a pack definition to its catalog identity.
func PackElement(ref DefinitionRef) ElementRef {
	return ElementRef{Owner: ElementOwner{Kind: OwnerPack, Pack: ref.Pack}, ID: ref.ID, Version: ref.Version}
}

// CoreElement returns a core definition's identity in the kernel contract.
func CoreElement(id DefinitionID, version SemanticVersion) ElementRef {
	return ElementRef{Owner: ElementOwner{Kind: OwnerCore, Contract: ContractKernelV1}, ID: id, Version: version}
}

// DefinitionRef returns the pack definition when the owner is a pack.
func (r ElementRef) DefinitionRef() (DefinitionRef, bool) {
	if r.Owner.Kind != OwnerPack || r.Owner.Contract != "" || r.Owner.Repository != "" {
		return DefinitionRef{}, false
	}
	return DefinitionRef{Pack: r.Owner.Pack, ID: r.ID, Version: r.Version}, true
}

func (r ElementRef) String() string {
	owner := string(r.Owner.Kind)
	switch r.Owner.Kind {
	case OwnerPack:
		owner = string(r.Owner.Pack.ID) + "@" + string(r.Owner.Pack.Version)
	case OwnerCore:
		owner = string(r.Owner.Contract)
	case OwnerNative:
		owner = r.Owner.Repository
	}
	return fmt.Sprintf("%s@%s [%s]", r.ID, r.Version, owner)
}

// Validate checks an element reference on the published graph wire.
func (r ElementRef) Validate() error {
	return bestError(r.Owner.Validate(), r.ID.Validate(), r.Version.Validate())
}

// Validate checks the owner arms supported by the published graph.
func (o ElementOwner) Validate() error {
	switch o.Kind {
	case OwnerPack:
		if o.Contract != "" || o.Repository != "" {
			return errID(UnknownMember, "pack owner arm")
		}
		return o.Pack.Validate()
	case OwnerCore:
		if o.Pack != (PackRef{}) || o.Repository != "" {
			return errID(UnknownMember, "core owner arm")
		}
		if o.Contract != ContractKernelV1 {
			return errID(InvalidContract, "core owner contract")
		}
		return nil
	case OwnerNative:
		return errID(MembershipMissing, "native catalog extension")
	default:
		return errID(InvalidEnum, "element owner kind")
	}
}

type elementOwnerWire struct {
	Kind       OwnerKind       `json:"kind"`
	Pack       *PackRef        `json:"pack,omitempty"`
	Contract   ContractVersion `json:"contract,omitempty"`
	Repository string          `json:"repository,omitempty"`
}

type packOwnerWire struct {
	Kind OwnerKind `json:"kind"`
	Pack PackRef   `json:"pack"`
}

type coreOwnerWire struct {
	Kind     OwnerKind       `json:"kind"`
	Contract ContractVersion `json:"contract"`
}

type nativeOwnerWire struct {
	Kind       OwnerKind `json:"kind"`
	Repository string    `json:"repository"`
}

func (o ElementOwner) MarshalJSON() ([]byte, error) {
	wire := elementOwnerWire{Kind: o.Kind, Contract: o.Contract, Repository: o.Repository}
	if o.Kind == OwnerPack || o.Pack != (PackRef{}) {
		wire.Pack = &o.Pack
	}
	return json.Marshal(wire)
}

func (o *ElementOwner) UnmarshalJSON(raw []byte) error {
	var wire elementOwnerWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	*o = ElementOwner{Kind: wire.Kind, Contract: wire.Contract, Repository: wire.Repository}
	if wire.Pack != nil {
		o.Pack = *wire.Pack
	}
	return nil
}

// UnmarshalJSON checks the selected owner arm before binding the reference.
// A historical pack reference binds to the same identity as an owner-tagged
// pack reference.
func (r *ElementRef) UnmarshalJSON(raw []byte) error {
	node, duplicate, err := parseJSON(raw)
	if err != nil {
		return err
	}
	if duplicate {
		return errID(DuplicateKey, "member")
	}
	var errs []error
	validateShape(node, reflect.TypeOf(ElementRef{}), &errs)
	if err := bestError(errs...); err != nil {
		return err
	}

	type ref ElementRef
	var wire struct {
		ref
		Pack *PackRef `json:"pack"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return err
	}
	*r = ElementRef(wire.ref)
	if wire.Pack != nil {
		r.Owner = ElementOwner{Kind: OwnerPack, Pack: *wire.Pack}
	}
	return nil
}

// elementReferenceWireType gives the strict decoder the selected wire arm.
func elementReferenceWireType(node jsonNode, t reflect.Type) reflect.Type {
	switch t {
	case reflect.TypeOf(ElementRef{}):
		if _, owner := nodeMember(node, "owner"); !owner {
			if _, pack := nodeMember(node, "pack"); pack {
				return reflect.TypeOf(DefinitionRef{})
			}
		}
	case reflect.TypeOf(ElementOwner{}):
		kind, _ := nodeMember(node, "kind")
		switch kind.scalar {
		case string(OwnerCore):
			return reflect.TypeOf(coreOwnerWire{})
		case string(OwnerPack):
			return reflect.TypeOf(packOwnerWire{})
		case string(OwnerNative):
			return reflect.TypeOf(nativeOwnerWire{})
		}
		return reflect.TypeOf(elementOwnerWire{})
	}
	return t
}
