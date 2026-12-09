package tree

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// ViewArgument carries a supplied field argument. Value is one JSON integer
// or explicit null. A slice preserves repeated names for validation.
type ViewArgument struct {
	Name  string
	Value json.RawMessage
}

// ReadView reads a field's retained member on an open cut and applies the
// captured projector if the field declares inputs and the read supplies bytes.
// Only Encoded is replaced in the ordinary member read envelope.
func (c *TreeCut) ReadView(ctx context.Context, ref Ref, record, field string, args []ViewArgument) (Value, error) {
	if _, err := c.tree.openCut(c.id); err != nil {
		return Value{}, err
	}
	key, err := parseViewKey(string(ref))
	if err != nil {
		return Value{}, err
	}
	view, ok := c.reg.views[key.String()]
	if !ok {
		return Value{}, treeError(semreg.DanglingReference, "view")
	}
	recordIndex := slices.IndexFunc(view.shape.Records, func(r ViewRecord) bool { return r.Name == record })
	if recordIndex < 0 {
		return Value{}, treeError(semreg.DanglingReference, "view record")
	}
	fields := view.shape.Records[recordIndex].Fields
	fieldIndex := slices.IndexFunc(fields, func(f ViewField) bool { return f.Name == field })
	if fieldIndex < 0 {
		return Value{}, treeError(semreg.DanglingReference, "view field")
	}
	binding := fields[fieldIndex]
	inputs, err := viewArguments(binding.Inputs, args)
	if err != nil {
		return Value{}, err
	}
	member, ok := c.reg.members[string(binding.Member)]
	if !ok {
		return Value{}, treeError(semreg.DanglingReference, "member")
	}
	unavailable := func() Value {
		return Value{Ref: binding.Member, Cut: c.id, Unit: member.spec.Units, Status: StatusUnavailable, Instance: c.tree.state(member.instance)}
	}
	if c.viewWithdrawn(view) {
		return unavailable(), nil
	}
	value, err := c.readNative(ctx, binding.Member, member.key, member)
	project := view.projectors[viewFieldKey{record, field}]
	if err != nil || project == nil || value.Encoded == nil {
		return value, err
	}
	// A live reader runs outside the registry lock and may overlap a fence.
	if c.viewWithdrawn(view) {
		return unavailable(), nil
	}
	encoded, err := project(value.Encoded, inputs)
	if err != nil {
		return Value{}, err
	}
	value.Encoded = cloneBytes(encoded)
	return value, nil
}

func viewArguments(declared []driver.ViewInput, args []ViewArgument) (driver.ViewInputs, error) {
	seen := make(map[string]struct{}, len(args))
	var inputs driver.ViewInputs
	for _, arg := range args {
		if !slices.ContainsFunc(declared, func(input driver.ViewInput) bool { return input.Name == arg.Name }) {
			return nil, treeError(semreg.InvalidValue, fmt.Sprintf("undeclared view argument %q", arg.Name))
		}
		if _, duplicate := seen[arg.Name]; duplicate {
			return nil, treeError(semreg.InvalidValue, fmt.Sprintf("repeated view argument %q", arg.Name))
		}
		seen[arg.Name] = struct{}{}
		var value *int32
		if err := json.Unmarshal(arg.Value, &value); err != nil {
			return nil, treeError(semreg.InvalidValue, fmt.Sprintf("view argument %q must be an int32 or null", arg.Name))
		}
		if value != nil {
			if inputs == nil {
				inputs = make(driver.ViewInputs, len(args))
			}
			inputs[arg.Name] = *value
		}
	}
	return inputs, nil
}
