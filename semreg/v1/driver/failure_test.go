package driver_test

import (
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func TestDriverFailureClassClosedSet(t *testing.T) {
	for _, tc := range []struct {
		class driver.FailureClass
		wire  string
	}{
		{driver.FailureDialFailed, "DIAL_FAILED"},
		{driver.FailureTimeout, "TIMEOUT"},
		{driver.FailureTransportClosed, "TRANSPORT_CLOSED"},
		{driver.FailureOther, "OTHER"},
	} {
		if string(tc.class) != tc.wire || !tc.class.Valid() {
			t.Errorf("class = %q, valid = %t, want %q and valid", tc.class, tc.class.Valid(), tc.wire)
		}
	}
	for _, class := range []driver.FailureClass{"", "timeout", "TIMEOUT ", "UNLISTED"} {
		if class.Valid() {
			t.Errorf("%q is outside the closed set", class)
		}
	}
}
