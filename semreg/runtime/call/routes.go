package call

import (
	"reflect"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/energymanagement"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/packs/evse"
)

type routeKind int

const (
	kindCurrent routeKind = iota
	kindWithdrawn
	kindStale
	kindUnknown
	kindNoContact
)

func zoneSetpointLimits(snap semreg.Snapshot, sel Selection, route driver.SettingRoute) *routeRefusal {
	limits := route.Limits
	if limits != nil && limits.Min != nil && limits.Max != nil {
		return directRoomLimits(sel, route)
	}
	// Older routes can admit the published scalar without a complete range.
	// A step requires an aligned minimum and complete qualified limits.
	if limits != nil && (limits.Step != nil || route.Validate() != nil) {
		return failed(ReasonRouteMismatch)
	}
	for _, capability := range snap.Capabilities {
		if capability.InstanceID != route.Route.CapabilityInstance {
			continue
		}
		for _, field := range capability.Constraints {
			observed, target := field.Value.Quantity, sel.Value.Quantity
			if field.ID == route.For.Key.FactID && observed != nil && target != nil &&
				observed.Unit == target.Unit && compareDecimal(observed.Number, target.Number) == 0 {
				return outsideLimit(sel, limits)
			}
		}
	}
	return failed(ReasonRouteMismatch)
}

func matchingRoutes(cut driver.SemanticCut, req driver.OperationRequest, sel Selection, resource semreg.ResourceID) []driver.SettingRoute {
	setting := sel.Operation.Argument
	phase := isEVSEPhaseCurrentOperation(sel.Operation.Ref)
	seriesSlot := energymanagement.IsSeriesSlotOperation(sel.Operation.Ref)
	if phase {
		setting = sel.Operation.Parameters[0]
	}
	var vehicleKey semreg.FactKey
	vehicle := sel.Operation.EffectFact != (semreg.DefinitionRef{})
	if vehicle {
		var err error
		vehicleKey, _, err = evse.CoordinationEffects(req.Operation, resource, req.Arguments)
		if err != nil {
			return nil
		}
	}
	addressedSetpoint := isAddressedSetpointOperation(req.Operation)
	var scopedEffect operation.ExpectedEffect
	if addressedSetpoint {
		var selected bool
		scopedEffect, selected = addressedSetpointEffect(sel, resource, req.Arguments)
		if !selected {
			return nil
		}
	}
	var matched []driver.SettingRoute
	for _, route := range cut.SettingRoutes {
		if route.Operation != req.Operation || route.Route.CapabilityInstance != req.CapabilityInstanceID || route.Route.BindingID != req.BindingID {
			continue
		}
		if route.For.Key.FactID != setting.ID || !dimensionText(route.For.Key, sel.Dimension, string(resource)) {
			continue
		}
		if (phase || isHVACModeOperation(req.Operation) || isDHWOverrunOperation(req.Operation)) && (route.For.Subject.ID != resource || route.For.Key.PackID != setting.Pack.ID ||
			route.For.Key.PackVersion != setting.Pack.Version || len(route.For.Key.Dimensions) != 1 ||
			route.Validate() != nil) {
			continue
		}
		if seriesSlot && (route.For.Subject.ID != resource || route.For.Key.PackID != setting.Pack.ID ||
			route.For.Key.PackVersion != setting.Pack.Version || route.Validate() != nil) {
			continue
		}
		if vehicle && (route.For.Subject.ID != resource || !reflect.DeepEqual(route.For.Key, vehicleKey) || route.Validate() != nil) {
			continue
		}
		if addressedSetpoint && !validAddressedSetpointRoute(route, resource, scopedEffect) {
			continue
		}
		matched = append(matched, route)
	}
	return matched
}

func scopedRouteStillCurrent(chosen driver.SettingRoute, cut driver.SemanticCut, req driver.OperationRequest, sel Selection, resource semreg.ResourceID) bool {
	snap := cut.Snapshots[0]
	currentResource, refusal := resourceOf(snap, req, sel)
	if refusal != nil || currentResource != resource {
		return false
	}
	currentRoute, refusal := chooseRoute(matchingRoutes(cut, req, sel, resource), snap)
	return refusal == nil && reflect.DeepEqual(chosen, currentRoute)
}

func scopedDispatchCurrent(chosen driver.SettingRoute, before semreg.Snapshot, cut driver.SemanticCut,
	request driver.OperationRequest, selection Selection, resource semreg.ResourceID,
	thermalEffect, vehicleEffect operation.ExpectedEffect, now func() time.Time,
) bool {
	phase := isEVSEPhaseCurrentOperation(selection.Operation.Ref)
	vehicle := selection.Operation.EffectFact != (semreg.DefinitionRef{})
	setpoint := isAddressedSetpointOperation(selection.Operation.Ref)
	mode := isHVACModeOperation(selection.Operation.Ref)
	if !phase && !vehicle && !setpoint && !mode && !isDHWOverrunOperation(selection.Operation.Ref) && !energymanagement.IsSeriesSlotOperation(selection.Operation.Ref) {
		return true
	}
	if !scopedRouteStillCurrent(chosen, cut, request, selection, resource) {
		return false
	}
	later := cut.Snapshots[0]
	current := semreg.EvaluationContext{EvaluatedAt: timePoint(now()), EvaluateMonotonic: semreg.MonotonicPoint{
		ClockEpochID: "clock-epoch:call", Nanoseconds: "1",
	}}
	if vehicle {
		return vehicleTopology(before, request.Operation, resource) == vehicleTopology(later, request.Operation, resource) &&
			vehicleGrantCurrent(later, chosen.Route, selection, resource) &&
			vehicleSettingCurrent(later, chosen, vehicleEffect, request.Arguments, current)
	}
	if mode {
		return hvacModeCurrent(later, chosen, selection.Value, current)
	}
	return !setpoint || addressedSetpointCurrent(later, chosen, thermalEffect, current)
}

func admittedEVSEPhase(snap semreg.Snapshot, operation semreg.DefinitionRef, phase semreg.ResourceID) bool {
	definition := operation
	definition.ID = "evse.relation.connector_phase"
	var connector semreg.ResourceID
	for _, relation := range snap.Relations {
		if relation.Definition == semreg.PackElement(definition) && relation.To == phase && relation.State == semreg.LinkQualified {
			if connector != "" {
				return false
			}
			connector = relation.From
		}
	}
	var currentConnector, currentPhase bool
	for _, resource := range snap.Resources {
		if resource.State != semreg.ResourceCurrent {
			continue
		}
		currentConnector = currentConnector || (resource.ResourceID == connector && resource.Kind == "resource.connector")
		currentPhase = currentPhase || (resource.ResourceID == phase && resource.Kind == "resource.phase")
	}
	return currentConnector && currentPhase
}

func dimensionText(key semreg.FactKey, id semreg.DefinitionID, resource string) bool {
	for _, dimension := range key.Dimensions {
		if dimension.ID == id && dimension.Value.Kind == semreg.ValueText && dimension.Value.Text != nil && *dimension.Value.Text == resource {
			return true
		}
	}
	return false
}

func chooseRoute(routes []driver.SettingRoute, snap semreg.Snapshot) (driver.SettingRoute, *routeRefusal) {
	if len(routes) == 0 {
		return driver.SettingRoute{}, failed(ReasonNoRoute)
	}
	var current []driver.SettingRoute
	for _, route := range routes {
		if classify(route, snap) == kindCurrent {
			current = append(current, route)
		}
	}
	if len(current) == 1 {
		return current[0], nil
	}
	if len(current) > 1 {
		return driver.SettingRoute{}, failed(ReasonAmbiguousRoute)
	}
	if len(routes) == 1 {
		switch classify(routes[0], snap) {
		case kindWithdrawn:
			return driver.SettingRoute{}, failed(ReasonWithdrawnRoute)
		case kindStale:
			return driver.SettingRoute{}, failed(ReasonStaleOwner)
		case kindUnknown:
			return driver.SettingRoute{}, failed(ReasonUnknownOwner)
		default:
			return driver.SettingRoute{}, noContact()
		}
	}
	return driver.SettingRoute{}, failed(ReasonAmbiguousRoute)
}

func classify(route driver.SettingRoute, snap semreg.Snapshot) routeKind {
	seen := false
	current := false
	retired := false
	for _, source := range snap.Sources {
		if source.SourceID != route.Route.SourceID {
			continue
		}
		seen = true
		if source.SourceEpochID != route.Route.SourceEpochID {
			continue
		}
		if source.State == semreg.SourceRetired {
			retired = true
		}
		if source.State == semreg.SourceCurrent {
			current = true
		}
	}
	if !seen {
		return kindUnknown
	}
	if retired {
		return kindWithdrawn
	}
	if !current {
		return kindStale
	}
	var binding *semreg.NativeBinding
	for i := range snap.Bindings {
		if snap.Bindings[i].BindingID == route.Route.BindingID {
			binding = &snap.Bindings[i]
		}
	}
	if binding == nil || binding.State == semreg.BindingFenced || binding.State != semreg.BindingCurrent {
		if binding != nil && binding.State == semreg.BindingRetired {
			return kindWithdrawn
		}
		return kindNoContact
	}
	if binding.SourceEpochID != route.Route.SourceEpochID || binding.DriverGeneration != route.Route.DriverGeneration || binding.SourceID != route.Route.SourceID {
		return kindNoContact
	}
	for _, service := range snap.Services {
		if service.InstanceID == route.Route.ServiceInstance && service.Availability == semreg.AvailabilityWithdrawn {
			return kindWithdrawn
		}
	}
	for _, capability := range snap.Capabilities {
		if capability.InstanceID == route.Route.CapabilityInstance && capability.Availability == semreg.AvailabilityWithdrawn {
			return kindWithdrawn
		}
	}
	for _, fence := range snap.Fences {
		if fence.SourceID == route.Route.SourceID && fence.SourceEpochID == route.Route.SourceEpochID && fence.DriverGeneration == route.Route.DriverGeneration {
			return kindNoContact
		}
	}
	return kindCurrent
}

func sameKernelRoute(admitted operation.Route, route driver.SettingRoute) bool {
	return admitted == route.Route
}

func guardRecheck(guard operation.GuardClaims, route operation.Route, snap semreg.Snapshot) *routeRefusal {
	if snap.Revisions.Capabilities != guard.ExpectedCapabilityRevision {
		return failed(ReasonGuardChanged)
	}
	var capability *semreg.CapabilityInstance
	for i := range snap.Capabilities {
		if snap.Capabilities[i].InstanceID == route.CapabilityInstance {
			capability = &snap.Capabilities[i]
		}
	}
	if capability == nil || capability.Revision != guard.ExpectedCapabilityInstanceRevision || capability.ServiceInstance != route.ServiceInstance || capability.BindingID != route.BindingID || capability.SourceEpochID != route.SourceEpochID || capability.DriverGeneration != route.DriverGeneration {
		return failed(ReasonGuardChanged)
	}
	var binding *semreg.NativeBinding
	for i := range snap.Bindings {
		if snap.Bindings[i].BindingID == route.BindingID {
			binding = &snap.Bindings[i]
		}
	}
	if binding == nil || binding.State != semreg.BindingCurrent {
		return noContact()
	}
	if binding.SourceID != route.SourceID || binding.SourceEpochID != route.SourceEpochID || binding.DriverGeneration != route.DriverGeneration {
		return failed(ReasonGuardChanged)
	}
	current := false
	for _, source := range snap.Sources {
		if source.SourceID == route.SourceID && source.SourceEpochID == route.SourceEpochID && source.State == semreg.SourceCurrent {
			current = true
		}
	}
	if !current {
		return noContact()
	}
	for _, service := range snap.Services {
		if service.InstanceID == route.ServiceInstance && (service.BindingID != route.BindingID || service.SourceEpochID != route.SourceEpochID || service.DriverGeneration != route.DriverGeneration || service.Availability == semreg.AvailabilityWithdrawn) {
			return failed(ReasonGuardChanged)
		}
	}
	for _, fence := range snap.Fences {
		if fence.SourceID == route.SourceID && fence.SourceEpochID == route.SourceEpochID && fence.DriverGeneration == route.DriverGeneration {
			return failed(ReasonGuardChanged)
		}
	}
	return nil
}
