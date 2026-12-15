package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
)

func TestHostStartupRecoveryComposition(t *testing.T) {
	ctx := context.Background()
	a := life.Ref{Driver: "synth.one", Instance: "unit.a"}
	b := life.Ref{Driver: "synth.one", Instance: "unit.b"}
	c := life.Ref{Driver: "synth.two", Instance: "unit.a"}
	peer := life.Ref{Driver: "synth.two", Instance: "unit.peer"}
	plan := []life.PlannedInstance{{Ref: a}, {Ref: b}, {Ref: c}, {Ref: peer}}
	all := []life.InstanceID{a.ID(), b.ID(), c.ID(), peer.ID()}
	appErr := errors.New("synthetic application failure")
	installErr := errors.New("synthetic installation failure")

	encoded, err := json.Marshal(diskEnv{Owners: []ownerBlob{
		{Instance: a.ID(), Records: json.RawMessage("[]")},
		{Instance: b.ID(), Records: json.RawMessage("false")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	scoped := &life.RecoveryMaterial{DriverIDs: []life.InstanceID{a.ID(), b.ID()}, Payload: encoded}
	healthy := &life.RecoveryMaterial{DriverIDs: []life.InstanceID{a.ID()}, Payload: []byte(`{"owners":[]}`)}
	plain := &life.RecoveryMaterial{DriverIDs: []life.InstanceID{a.ID()}, Payload: []byte("false")}
	unknownDriver := life.Ref{Driver: "synth.other", Instance: a.Instance}
	unknownInstance := life.Ref{Driver: a.Driver, Instance: "unit.other"}
	for _, tc := range []struct {
		name       string
		material   *life.RecoveryMaterial
		refs       []life.Ref
		appErr     error
		installErr error
		nilHook    bool
		want       []life.InstanceID
		nativeErr  bool
	}{
		{name: "empty succeeds once"},
		{name: "populated recovery succeeds once", material: healthy},
		{name: "native typed error survives successful application", material: scoped, refs: []life.Ref{a}, want: []life.InstanceID{b.ID()}, nativeErr: true},
		{name: "overlap is deduplicated and the healthy peer is excluded", material: scoped, refs: []life.Ref{b, c, b}, appErr: appErr, want: []life.InstanceID{b.ID(), c.ID()}, nativeErr: true},
		{name: "plain native failure uses the committed envelope", material: plain, refs: []life.Ref{b}, appErr: appErr, want: []life.InstanceID{a.ID(), b.ID()}, nativeErr: true},
		{name: "install error retains the native error and both scopes", material: scoped, installErr: installErr, refs: []life.Ref{c}, appErr: appErr, want: []life.InstanceID{a.ID(), b.ID(), c.ID()}, nativeErr: true},
		{name: "empty application scope withholds the entire plan", material: scoped, appErr: appErr, want: all, nativeErr: true},
		{name: "unknown driver cannot select an instance by key alone", refs: []life.Ref{a, unknownDriver}, appErr: appErr, want: []life.InstanceID{a.ID()}},
		{name: "unknown instance cannot select others of the same driver", refs: []life.Ref{c, unknownInstance}, appErr: appErr, want: []life.InstanceID{c.ID()}},
		{name: "only unusable application references withhold the plan", refs: []life.Ref{{}, unknownDriver, unknownInstance}, appErr: appErr, want: all},
		{name: "no hook retains the original error", material: scoped, nilHook: true, want: []life.InstanceID{b.ID()}, nativeErr: true},
		{name: "no hook retains installation error precedence", material: scoped, installErr: installErr, nilHook: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recovery := openService(t, newTestClock()).BindRecovery(life.NewMemoryStore())
			var events []string
			adapter := hostRecovery{
				Recovery: recovery,
				plan:     plan,
				install: func(context.Context) error {
					if tc.material != nil && tc.material != plain && !bytes.Equal(recovery.memory, tc.material.Payload) {
						t.Error("installation ran before native restoration installed the recovered envelope")
					}
					events = append(events, "install")
					return tc.installErr
				},
			}
			wantEvents := []string{"install"}
			if !tc.nilHook {
				wantEvents = append(wantEvents, "application")
				adapter.restoreApplication = func(context.Context) ([]life.Ref, error) {
					events = append(events, "application")
					return tc.refs, tc.appErr
				}
			}
			var err error
			if tc.material == nil {
				err = adapter.RestoreEmpty(ctx)
			} else {
				err = adapter.Restore(ctx, tc.material)
			}
			if !slices.Equal(events, wantEvents) {
				t.Fatalf("recovery events = %v, want %v", events, wantEvents)
			}
			if tc.appErr != nil && !errors.Is(err, tc.appErr) {
				t.Fatalf("missing application cause in %v", err)
			}
			if tc.installErr != nil && !errors.Is(err, tc.installErr) {
				t.Fatalf("missing installation cause in %v", err)
			}
			if tc.nativeErr {
				var native *json.UnmarshalTypeError
				if !errors.As(err, &native) || native.Value != "bool" {
					t.Fatalf("missing native decoding cause in %v", err)
				}
			}
			if len(tc.want) != 0 {
				var scope *life.RestoreError
				if !errors.As(err, &scope) || !slices.Equal(scope.Drivers, tc.want) {
					t.Fatalf("recovery = %v, want scope %v", err, tc.want)
				}
			} else if err != tc.installErr {
				t.Fatalf("recovery = %v, want %v", err, tc.installErr)
			}
		})
	}
}

func TestHostStartupRecoveryOptionsHaveNoJSONHook(t *testing.T) {
	options := HostOptions{RestoreBeforeStart: func(context.Context) ([]life.Ref, error) { return nil, nil }}
	if _, err := json.Marshal(options); err != nil {
		t.Fatalf("marshal options with process-local hook: %v", err)
	}
	var decoded HostOptions
	if err := json.Unmarshal([]byte(`{"RestoreBeforeStart":"untrusted"}`), &decoded); err != nil || decoded.RestoreBeforeStart != nil {
		t.Fatalf("decode = %v, callback set = %v", err, decoded.RestoreBeforeStart != nil)
	}
}
