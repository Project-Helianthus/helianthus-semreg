package call

import (
	"testing"
	"time"

	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/operation"
)

func TestDeviceDependentEVSESettingReachesOnlyItsCurrentOwner(t *testing.T) {
	spec := evseSpec(ampere("16"))
	spec.constraints = []semreg.TypedField{}
	current := newRig(t, spec)
	request := current.plant.request([]semreg.TypedField{{ID: current.plant.operation.Argument.ID, Value: ampere("8")}}, 20*time.Second)
	got := current.invoke(nil, request)
	calls, sends := current.exec.counts()
	if calls != 1 || sends != 1 || got.Status != StatusProtocolAck || current.exec.last.Route.BindingID != current.plant.binding {
		t.Fatalf("changed allocation missed its setting owner: %d calls, %d sends, %+v", calls, sends, got)
	}

	malformed := newRig(t, spec)
	bad := malformed.plant.request([]semreg.TypedField{{ID: malformed.plant.operation.Argument.ID, Value: watt("8")}}, 20*time.Second)
	assertRefusal(t, malformed.invoke(nil, bad), StatusFailed, operation.OutcomeRejected, operation.DeliveryNotSent, string(semreg.InvalidValue))
	assertIdle(t, malformed.exec)

	fenced := newRig(t, spec)
	cut := fenced.plant.snapshot
	cut.Bindings = append([]semreg.NativeBinding(nil), cut.Bindings...)
	cut.Bindings[0].State = semreg.BindingFenced
	fenced.use([]driver.SettingRoute{fenced.plant.settingRoute(nil)}, cut)
	refused := fenced.invoke(nil, request)
	assertRefusal(t, refused, StatusFailed, operation.OutcomeFailedNoContact, operation.DeliveryNotSent, ReasonNoContact)
	assertIdle(t, fenced.exec)
}
