package call_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/host"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/call"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/equipment"
)

func TestHostInvokesSetLabel(t *testing.T) {
	text := func(value string) v1.Value { return v1.Value{Kind: v1.ValueText, Text: &value} }
	d := &settingDriver{observed: text("Hall"), reply: replyNewValue, unconstrained: true, kind: "resource.equipment"}
	metadata := equipment.Metadata()
	for _, op := range metadata.Operations {
		if op.Ref.ID == "equipment.operation.set_label" {
			d.op = op
		}
	}
	for _, field := range metadata.Fields {
		if field.Ref == d.op.Argument {
			resource := string(settingResource)
			d.key = v1.FactKey{PackID: d.op.Ref.Pack.ID, PackVersion: d.op.Ref.Pack.Version, FactID: field.Ref.ID,
				Dimensions: []v1.Dimension{{ID: field.Dimension.ID, Value: v1.Value{Kind: v1.ValueText, Text: &resource}}}}
		}
	}
	ctx := context.Background()
	calendar := "UTC"
	site, err := host.Open(ctx, host.Config{
		InstallationKey: "installation.test", BridgeID: "bridge.test", StateDir: t.TempDir(), Calendar: &calendar,
		Instances: []host.InstanceConfig{{Kind: settingKind, Instance: "setting.one", Enabled: true, Options: json.RawMessage(`{}`)}},
	}, d)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = site.Close(context.Background()) })
	if err := site.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := site.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	if d.startErr != nil {
		t.Fatal(d.startErr)
	}
	arguments := []v1.TypedField{{ID: "equipment.label.name", Value: text("Kitchen")}}
	result := d.invoke(t, arguments)
	if result.Status != call.StatusReadbackConfirmed || len(d.dispatched) != 1 ||
		!reflect.DeepEqual(d.dispatched[0].Request.Arguments, arguments) {
		t.Fatalf("set_label: %+v, dispatches %d", result, len(d.dispatched))
	}
}
