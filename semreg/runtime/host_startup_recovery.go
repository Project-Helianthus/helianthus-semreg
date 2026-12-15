package runtime

import (
	"context"
	"errors"
	"slices"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

// hostRecovery restores the registry, publishes the installation, then runs
// the embedding application's recovery, all before lifecycle reconciliation.
type hostRecovery struct {
	*Recovery
	install            func(context.Context) error
	restoreApplication func(context.Context) ([]life.Ref, error)
	plan               []life.PlannedInstance
}

func (h hostRecovery) Restore(ctx context.Context, material *life.RecoveryMaterial) error {
	restoreErr := h.Recovery.Restore(ctx, material)
	installErr := h.install(ctx)
	return h.finish(ctx, material, restoreErr, installErr)
}

func (h hostRecovery) RestoreEmpty(ctx context.Context) error {
	restoreErr := h.Recovery.RestoreEmpty(ctx)
	var installErr error
	if restoreErr == nil {
		installErr = h.install(ctx)
	}
	return h.finish(ctx, nil, restoreErr, installErr)
}

func (h hostRecovery) finish(ctx context.Context, material *life.RecoveryMaterial, restoreErr, installErr error) error {
	if h.restoreApplication == nil {
		if installErr != nil {
			return installErr
		}
		return restoreErr
	}
	var refs []life.Ref
	var appErr error
	if ctx.Err() == nil {
		refs, appErr = h.restoreApplication(ctx)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return &life.RestoreError{Err: errors.Join(restoreErr, installErr, appErr, ctxErr)}
	}
	cause := errors.Join(restoreErr, installErr, appErr)
	if cause == nil {
		return nil
	}
	var affected []life.InstanceID
	for _, err := range []error{restoreErr, installErr} {
		if err != nil {
			affected = append(affected, h.hostFailureScope(material, err)...)
		}
	}
	if appErr != nil {
		var applicationScope []life.InstanceID
		for _, instance := range h.plan {
			if slices.Contains(refs, instance.Ref) {
				applicationScope = append(applicationScope, instance.Ref.ID())
			}
		}
		if len(applicationScope) == 0 {
			applicationScope = h.planScope()
		}
		affected = append(affected, applicationScope...)
	}
	slices.Sort(affected)
	return &life.RestoreError{Drivers: slices.Compact(affected), Err: cause}
}

// hostFailureScope follows the existing lifecycle fallback from an explicit
// recovery scope to the committed envelope and finally to the plan.
func (h hostRecovery) hostFailureScope(material *life.RecoveryMaterial, err error) []life.InstanceID {
	var scoped *life.RestoreError
	if errors.As(err, &scoped) && len(scoped.Drivers) > 0 {
		return scoped.Drivers
	}
	if material != nil && len(material.DriverIDs) > 0 {
		return material.DriverIDs
	}
	return h.planScope()
}

func (h hostRecovery) planScope() []life.InstanceID {
	var scope []life.InstanceID
	for _, instance := range h.plan {
		scope = append(scope, instance.Ref.ID())
	}
	return scope
}
