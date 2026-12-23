package graph_test

import (
	"reflect"
	"testing"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs"
)

// One entered and one left event of each of the three packs that gained events
// is read from the embedded catalog, and its pack lists it.
func TestCatalogReadsEnteredAndLeftEvents(t *testing.T) {
	catalog, err := graph.Embedded()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := packs.NewMetadataRegistry()
	if err != nil {
		t.Fatal(err)
	}
	energy := semreg.PackRef{ID: "helianthus.pack.energy_management", Version: "1.0.0"}
	evse := semreg.PackRef{ID: "helianthus.pack.evse", Version: "1.0.0"}
	thermal := semreg.PackRef{ID: "helianthus.pack.thermal", Version: "1.0.0"}
	for _, tc := range []struct {
		pack                 semreg.PackRef
		id, service, trigger string
		condition            graph.EventCondition
		origin               graph.EventOrigin
		symbols, payload     []string
	}{
		{energy, "energy.event.paused", "energy.service.subject", "energy.esa.state", graph.EventEntered, graph.EventEmitted,
			[]string{"energy.esa.state.paused"}, nil},
		{energy, "energy.event.power_adjust_end", "energy.service.subject", "energy.esa.state", graph.EventLeft, graph.EventEmitted,
			[]string{"energy.esa.state.power_adjust_active"}, []string{"energy.esa.adjustment_end_cause"}},
		{evse, "evse.event.energy_transfer_started", "evse.service.connector", "evse.status.state", graph.EventEntered, graph.EventEmitted,
			[]string{"evse.status.state.plugged_in_charging", "evse.status.state.plugged_in_discharging"},
			[]string{"evse.limit.allocated_current", "evse.session.identifier"}},
		{evse, "evse.event.energy_transfer_stopped", "evse.service.connector", "evse.status.state", graph.EventLeft, graph.EventEmitted,
			[]string{"evse.status.state.plugged_in_charging", "evse.status.state.plugged_in_discharging"},
			[]string{"evse.energy.session", "evse.session.identifier"}},
		{thermal, "thermal.event.dhw_boost_started", "thermal.service.dhw", "thermal.dhw.boost_state", graph.EventEntered, graph.EventEmitted,
			[]string{"thermal.dhw.boost_state.active"}, []string{"thermal.dhw.boost_duration", "thermal.dhw.boost_temporary_setpoint"}},
		{thermal, "thermal.event.dhw_boost_ended", "thermal.service.dhw", "thermal.dhw.boost_state", graph.EventLeft, graph.EventEmitted,
			[]string{"thermal.dhw.boost_state.active"}, nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			ref := semreg.DefinitionRef{Pack: tc.pack, ID: semreg.DefinitionID(tc.id), Version: tc.pack.Version}
			entry, ok := catalog.PackEntry(ref)
			if !ok || entry.ElementKind != graph.KindEvent || entry.Disposition != graph.DispositionMember || entry.Event == nil {
				t.Fatalf("catalog entry = %+v, %v", entry, ok)
			}
			local := func(element graph.ElementRef) string {
				definition, ok := element.DefinitionRef()
				if !ok || definition.Pack != tc.pack || definition.Version != tc.pack.Version {
					t.Fatalf("reference %v is outside %v", element, tc.pack)
				}
				return string(definition.ID)
			}
			var payload []string
			for _, element := range entry.Event.Payload {
				payload = append(payload, local(element))
			}
			event := entry.Event
			if local(event.Service) != tc.service || local(event.Trigger) != tc.trigger || event.Condition != tc.condition || event.Origin != tc.origin {
				t.Fatalf("event = %+v", event)
			}
			if !reflect.DeepEqual(event.Symbols, tc.symbols) || !reflect.DeepEqual(payload, tc.payload) {
				t.Fatalf("symbols %v payload %v, want %v %v", event.Symbols, payload, tc.symbols, tc.payload)
			}
			if !registry.HasDefinition(ref) {
				t.Fatalf("pack %s does not list %s", tc.pack.ID, tc.id)
			}
		})
	}
}
