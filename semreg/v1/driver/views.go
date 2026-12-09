package driver

// ViewSpec declares one typed view. Root names its entry record; Records
// contains the root and all records named by its fields. View and record names
// are scoped to the bound namespace and instance. Inputs belong to fields.
type ViewSpec struct {
	Root    string       `json:"root"`
	Records []ViewRecord `json:"records"`
}

// ViewRecord is a driver-named record and its fields, in declaration order.
type ViewRecord struct {
	Name   string      `json:"name"`
	Fields []ViewField `json:"fields"`
}

// ViewField is a named, typed field sourced from an already registered readable
// member of this instance and namespace. Node in the MemberKey is the ID of
// the registered node; Unit is the driver's unit label, when supplied.
type ViewField struct {
	Name    string        `json:"name"`
	Type    ViewType      `json:"type"`
	Unit    string        `json:"unit,omitempty"`
	Member  MemberKey     `json:"member"`
	Inputs  []ViewInput   `json:"inputs,omitempty"`
	Project ViewProjector `json:"-"`
}

// ViewInput declares one optional input. Names are unique within the field.
type ViewInput struct {
	Name string        `json:"name"`
	Type ViewInputType `json:"type"`
}

// ViewInputType identifies the type of an optional field input.
type ViewInputType string

// ViewInputInt32 is a signed 32-bit integer, exposed as a nullable GraphQL Int.
const ViewInputInt32 ViewInputType = "int32"

// ViewInputs holds the supplied values for one invocation. Omitted and null
// inputs have no entry. The driver selects defaults for absent inputs.
type ViewInputs map[string]int32

// ViewProjector computes the field's encoded result from detached retained
// bytes and the validated inputs. Fields with inputs must supply a projector.
// It must conform to the field's output type, be deterministic and support
// concurrent calls without reading live instance state or performing I/O.
type ViewProjector func(retained []byte, inputs ViewInputs) ([]byte, error)

// ViewType names a scalar supplied by the driver, or a record in the view if
// Record is true. List means a list of that type. Nullable describes whether
// the field itself can be null. The registry does not interpret the values.
type ViewType struct {
	Name     string `json:"name"`
	Record   bool   `json:"record,omitempty"`
	List     bool   `json:"list,omitempty"`
	Nullable bool   `json:"nullable,omitempty"`
}
