package sources

import (
	"testing"

	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// The element of a source that reports the empty set has the empty set as its
// value, not the earlier members and not an unmapped native value.
func TestElementResolvesTheEmptySymbolSet(t *testing.T) {
	l := newLab(t)
	d := l.addDriver("owner", "asset:lab", 1, nil)
	publish := func(revision string, receipt uint64, symbols []v1.Symbol) ElementState {
		l.now = receipt
		c := d.obsValue("candidate:faults", &v1.Value{Kind: v1.ValueSymbols, Symbols: symbols}, revision, receipt, "faults:"+revision)
		member := d.publish(c)
		if err := l.table.Admit(driver.Sample{From: d.source, Candidate: c}, member); err != nil {
			t.Fatal(err)
		}
		return l.element()
	}
	first := publish("1", 100, []v1.Symbol{{Namespace: "storage.status.faults", Token: "over_temperature", Known: true}})
	if first.Value == nil || len(first.Value.Symbols) != 1 {
		t.Fatalf("first value %+v", first.Value)
	}
	cleared := publish("2", 101, []v1.Symbol{})
	if cleared.UnmappedNative != nil || cleared.Value == nil || cleared.Value.Symbols == nil || len(cleared.Value.Symbols) != 0 {
		t.Fatalf("value %+v, unmapped %+v", cleared.Value, cleared.UnmappedNative)
	}
}
