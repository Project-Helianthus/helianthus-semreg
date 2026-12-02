package runtime

import (
	"context"
	"reflect"
	"testing"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestResumedCutIsDetachedFromHistory(t *testing.T) {
	ctx := context.Background()
	clock := newTestClock()
	svc, session, device := factService(t, clock)
	initial := publishAndCapture(t, svc, session, device, "1", "32015", clock.Now())
	fact := observedFact(session.spec, "candidate:dhw.one", "binding:unit.one:g1", "2", "32165", clock.Now(), 10)
	element := driver.Element{Subject: device, Key: fact.Key}
	svc.mu.Lock()
	svc.routes = append(svc.routes, routeRec{
		Route: driver.SettingRoute{
			For: element, Owner: driver.SourceRef{For: element, Producer: device, PathKey: "configuration"},
			Operation: v1.DefinitionRef{Pack: labPack, ID: "thermal.operation.set_temperature", Version: "1.0.0"},
			Limits:    &driver.ValueLimits{Origin: driver.LimitSpecification},
			Route: operation.Route{
				CapabilityInstance: "cap:fixture", ServiceInstance: "service:fixture", BindingID: "binding:unit.one:g1",
				SourceID: session.spec.Source, SourceEpochID: session.spec.Epoch, DriverGeneration: session.spec.Generation,
			},
		},
		Asset: session.spec.Asset, Source: session.spec.Source, Epoch: session.spec.Epoch, Generation: session.spec.Generation, Live: true,
	})
	svc.mu.Unlock()
	publishRevision(t, session, device, "2", "32165", clock.Now())
	read := func() driver.SemanticCut {
		t.Helper()
		changes, err := svc.Resume(ctx, initial.Cursor, driver.Filter{Assets: []v1.AssetID{session.spec.Asset}})
		if err != nil || len(changes.Commits) != 1 || len(changes.Commits[0].SettingRoutes) != 1 {
			t.Fatalf("expected one replayed routed commit: %+v, %v", changes, err)
		}
		return changes.Commits[0]
	}
	want, mutated := read(), read()
	mutated.Snapshots[0].Facts[0].Candidates[0].Value.Quantity.Number.Coefficient = "1"
	mutated.SettingRoutes[0].Limits.Origin = driver.LimitDeviceQuery
	if fresh := read(); !reflect.DeepEqual(fresh, want) {
		t.Fatal("an edit to a returned replay mutated historical facts or routes")
	}
}
