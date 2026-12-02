package runtime

import (
	"context"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestHostSessionPublishesEnergyManagementCapability(t *testing.T) {
	svc := openService(t, newTestClock())
	rt := &Runtime{}
	spec := rt.specFor(life.Ref{Driver: testKind, Instance: "unit.one"}, life.LifecycleCorrelation{Epoch: "epoch:energy:test", Generation: 1})
	session, err := svc.OpenSession(spec)
	if err != nil {
		t.Fatal(err)
	}
	const binding = "binding:heat-pump"
	resource := v1.ResourceID("resource:heat-pump")
	slot := "heat-pump"
	evidence := []v1.EvidenceRef{testEvidence("heat pump topology")}
	pack := v1.PackRef{ID: "helianthus.pack.energy_management", Version: "1.0.0"}
	commit(t, session, func(batch *v1.PublicationBatch) {
		batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "heat pump")}
		batch.BindingUpserts = []v1.NativeBinding{bindingOf(spec, binding, "heat pump")}
		batch.IdentityLinkUpserts = []v1.IdentityLink{linkOf(spec, binding, "heat pump again", &resource)}
		batch.ResourceUpserts = []v1.Resource{{
			ResourceID: resource, Kind: "resource.terminal_unit", State: v1.ResourceCurrent, Revision: "1",
			Anchor: v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorOperatorSlot, Slot: &slot, Evidence: evidence},
			Origin: v1.OriginRef{OriginID: "origin:test:heat-pump", Kind: v1.OriginOperator, Evidence: evidence},
		}}
		batch.ServiceUpserts = []v1.ServiceInstance{{
			InstanceID: "service:energy", AssetID: spec.Asset, Definition: v1.DefinitionRef{Pack: pack, ID: "energy.service.subject", Version: "1.0.0"},
			BindingID: binding, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			Resource: &resource, Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1",
		}}
		batch.CapabilityUpserts = []v1.CapabilityInstance{{
			InstanceID: "cap:consumption-limit", AssetID: spec.Asset, Definition: v1.DefinitionRef{Pack: pack, ID: "energy.capability.set_consumption_limit", Version: "1.0.0"},
			ServiceInstance: "service:energy", BindingID: binding, SourceEpochID: spec.Epoch, DriverGeneration: spec.Generation,
			Qualification: v1.QualificationQualified, Availability: v1.AvailabilityAvailable, Revision: "1",
			Constraints: []v1.TypedField{}, ActivationEvidence: evidence,
		}}
	}, nil)
	cut, err := session.Input().Capture(context.Background(), driver.Filter{Assets: []v1.AssetID{spec.Asset}})
	if err != nil || len(cut.Snapshots) != 1 || len(cut.Snapshots[0].Capabilities) != 1 {
		t.Fatalf("host Energy Management publication: %v, %d snapshots", err, len(cut.Snapshots))
	}
	if got := cut.Snapshots[0].Capabilities[0].Definition.ID; got != "energy.capability.set_consumption_limit" {
		t.Fatalf("published capability %s", got)
	}
}
