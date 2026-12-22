package host

import (
	"fmt"
	"os"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/graph"
)

// TestMain loads the embedded element catalog before the first test. The
// catalog is loaded once per process, by the first host that opens, and under
// the race detector on a loaded computer that one load can take longer than a
// test's whole deadline. Without this the test that happens to run first pays
// it inside its own deadline.
func TestMain(m *testing.M) {
	if _, err := graph.Embedded(); err != nil {
		fmt.Fprintln(os.Stderr, "host tests:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
