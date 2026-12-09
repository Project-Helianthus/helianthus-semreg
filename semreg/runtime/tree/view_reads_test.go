package tree_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/tree"
	semreg "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

func projectedView(b *tree.InstanceRegistry, project driver.ViewProjector) driver.ViewSpec {
	spec := simpleView("Sample", viewMember("ns_a", "inst.1", b.Root(), "amount"))
	field := &spec.Records[0].Fields[0]
	plain := *field
	plain.Name = "plain"
	field.Type = driver.ViewType{Name: "Text"}
	field.Inputs = []driver.ViewInput{{Name: "limit", Type: driver.ViewInputInt32}}
	field.Project = project
	spec.Records[0].Fields = append(spec.Records[0].Fields, plain)
	return spec
}

func viewArgument(name, value string) tree.ViewArgument {
	return tree.ViewArgument{Name: name, Value: json.RawMessage(value)}
}

func requireViewError(t *testing.T, err error, want semreg.ErrorID) {
	t.Helper()
	var detail *semreg.Error
	if !errors.As(err, &detail) || detail.ID != want {
		t.Fatalf("error = %v; want %s", err, want)
	}
}

func TestReadViewProjectsOnlyTheDetachedPayload(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	b := w.bind("ns_a", "inst.1", 1)
	var reads, projections atomic.Int32
	obs := tree.Observation{
		Encoded: []byte("17"), Raw: []byte{17}, Verification: "observed",
		ReceivedAt: &semreg.TimePoint{UnixNanoseconds: "100", ClockID: "clock.utc", UncertaintyNS: "0"},
		Freshness:  semreg.FreshnessFresh, Age: revision("0"), Derived: true, Name: "synthetic",
	}
	if err := b.ObserveMember(b.Root(), memberSpec("amount"), func(context.Context) (tree.Observation, error) {
		reads.Add(1)
		return obs, nil
	}); err != nil {
		t.Fatal(err)
	}
	spec := projectedView(b, func(payload []byte, inputs driver.ViewInputs) ([]byte, error) {
		projections.Add(1)
		// Taking the same lock here would deadlock if ReadView held it.
		_ = w.tree.Registry.Position()
		limit, present := inputs["limit"]
		if !present {
			if inputs != nil {
				t.Error("omission and explicit null should both yield nil inputs")
			}
			limit = 2
		}
		out := fmt.Appendf(nil, `"%s:%d"`, payload, limit)
		payload[0] = '9'
		if present {
			inputs["limit"] = 99
		}
		return out, nil
	})
	if err := b.View(spec); err != nil {
		t.Fatal(err)
	}
	spec.Records[0].Fields[0].Inputs[0].Name = "changed_registration"
	spec.Records[0].Fields[0].Project = nil
	cut := w.capture()
	listed := listViews(t, cut, b.Root())[0]
	listed.View.Records[0].Fields[0].Inputs[0].Name = "changed_description"
	descriptor, err := cut.Describe(ctx, listed.Ref)
	if err != nil {
		t.Fatal(err)
	}
	field := descriptor.View.Records[0].Fields[0]
	if !reflect.DeepEqual(field.Inputs, []driver.ViewInput{{Name: "limit", Type: driver.ViewInputInt32}}) {
		t.Fatalf("described inputs = %+v", field.Inputs)
	}
	plain, err := cut.Read(ctx, field.Member, tree.ReadOptions{})
	if err != nil || plain.Status != tree.StatusLiveOnly || string(plain.Encoded) != "17" {
		t.Fatalf("plain read = %+v, %v", plain, err)
	}
	position := w.tree.Registry.Position()
	for _, tc := range []struct {
		name string
		args []tree.ViewArgument
		want string
	}{
		{"omitted", nil, `"17:2"`},
		{"null", []tree.ViewArgument{viewArgument("limit", "null")}, `"17:2"`},
		{"zero", []tree.ViewArgument{viewArgument("limit", "0")}, `"17:0"`},
		{"negative", []tree.ViewArgument{viewArgument("limit", "-7")}, `"17:-7"`},
		{"lower bound", []tree.ViewArgument{viewArgument("limit", "-2147483648")}, `"17:-2147483648"`},
		{"upper bound", []tree.ViewArgument{viewArgument("limit", "2147483647")}, `"17:2147483647"`},
		{"second alias", []tree.ViewArgument{viewArgument("limit", "1")}, `"17:1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := cut.ReadView(ctx, listed.Ref, "Sample", "reading", tc.args)
			want := plain
			want.Encoded = []byte(tc.want)
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("view read = %+v (%q), %v; want %+v (%q)", got, got.Encoded, err, want, want.Encoded)
			}
		})
	}
	t.Cleanup(func() {
		after, err := cut.Read(ctx, field.Member, tree.ReadOptions{})
		if err != nil || !reflect.DeepEqual(after, plain) || w.tree.Registry.Position() != position {
			t.Errorf("plain read after view projection = %+v, %v; want %+v with unchanged registry position", after, err, plain)
		}
	})
	got, err := cut.ReadView(ctx, listed.Ref, "Sample", "plain", nil)
	if err != nil || !reflect.DeepEqual(got, plain) || projections.Load() != 0 {
		t.Fatalf("unparameterized read = %+v, %v; want %+v without invoking the projector", got, err, plain)
	}
	for _, tc := range []struct {
		name  string
		field string
		args  []tree.ViewArgument
	}{
		{"unknown null", "reading", []tree.ViewArgument{viewArgument("other", "null")}},
		{"duplicate after null", "reading", []tree.ViewArgument{viewArgument("limit", "null"), viewArgument("limit", "1")}},
		{"string", "reading", []tree.ViewArgument{viewArgument("limit", `"1"`)}},
		{"boolean", "reading", []tree.ViewArgument{viewArgument("limit", "true")}},
		{"fraction", "reading", []tree.ViewArgument{viewArgument("limit", "1.5")}},
		{"decimal integer", "reading", []tree.ViewArgument{viewArgument("limit", "1.0")}},
		{"exponent", "reading", []tree.ViewArgument{viewArgument("limit", "1e0")}},
		{"above bound", "reading", []tree.ViewArgument{viewArgument("limit", "2147483648")}},
		{"below bound", "reading", []tree.ViewArgument{viewArgument("limit", "-2147483649")}},
		{"malformed", "reading", []tree.ViewArgument{viewArgument("limit", "1 2")}},
		{"sibling field", "plain", []tree.ViewArgument{viewArgument("limit", "null")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := reads.Load()
			_, err := cut.ReadView(ctx, listed.Ref, "Sample", tc.field, tc.args)
			requireViewError(t, err, semreg.InvalidValue)
			if reads.Load() != before || projections.Load() != 0 {
				t.Fatal("invalid input reached the member reader or projector")
			}
		})
	}
	for _, tc := range []struct {
		ref           tree.Ref
		record, field string
	}{
		{listed.Ref, "Other", "reading"},
		{listed.Ref, "Sample", "other"},
		{tree.Ref("/" + string(b.Root().ID) + "/views/native/" + mustViewSegment(t, "ns_a", "Other")), "Sample", "reading"},
	} {
		_, err := cut.ReadView(ctx, tc.ref, tc.record, tc.field, nil)
		requireViewError(t, err, semreg.DanglingReference)
	}
	if _, err := cut.ReadView(ctx, field.Member, "Sample", "reading", nil); !errors.Is(err, tree.ErrKey) {
		t.Fatalf("member key used as view key = %v", err)
	}
}

func mustViewSegment(t *testing.T, namespace, root string) string {
	t.Helper()
	segment, err := tree.EncodeSegment(namespace, root)
	if err != nil {
		t.Fatal(err)
	}
	return segment
}

func TestReadViewUsesPinnedBindingAndAvailability(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	instance := tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}
	w.life.set(instance, "running", 1)
	first := w.bind("ns_a", "inst.1", 1)
	r := &retained{obs: tree.Observation{Encoded: []byte("17"), Revision: revision("1")}}
	var firstCalls, secondCalls int
	register := func(b *tree.InstanceRegistry, calls *int, tag string) {
		t.Helper()
		if err := b.ObserveMember(b.Root(), memberSpec("amount"), r.read); err != nil {
			t.Fatal(err)
		}
		if err := b.View(projectedView(b, func(payload []byte, _ driver.ViewInputs) ([]byte, error) {
			(*calls)++
			return fmt.Appendf(nil, `"%s:%s"`, payload, tag), nil
		})); err != nil {
			t.Fatal(err)
		}
	}
	before := w.capture()
	register(first, &firstCalls, "first")
	pinned := w.capture()
	ref := listViews(t, pinned, first.Root())[0].Ref
	read := func(c *tree.TreeCut) (tree.Value, error) {
		return c.ReadView(ctx, ref, "Sample", "reading", []tree.ViewArgument{viewArgument("limit", "1")})
	}
	_, err := read(before)
	requireViewError(t, err, semreg.DanglingReference)

	r.set(tree.Observation{Encoded: []byte("29"), Revision: revision("2")})
	if got, err := read(pinned); err != nil || !got.Pinned || got.Status != tree.StatusCurrent || string(got.Encoded) != `"17:first"` || !reflect.DeepEqual(got.Revision, revision("1")) {
		t.Fatalf("pinned view = %+v (%q), %v", got, got.Encoded, err)
	}
	released := w.capture()
	if err := released.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = read(released)
	requireViewError(t, err, semreg.DanglingReference)

	w.life.fence(instance, 1, "stopped")
	if got, err := read(pinned); err != nil || got.Status != tree.StatusUnavailable || got.Pinned || got.Encoded != nil || got.Instance == nil || got.Instance.Name != "stopped" {
		t.Fatalf("withdrawn view = %+v, %v", got, err)
	}
	w.life.set(instance, "running", 2)
	second := w.bind("ns_a", "inst.1", 2)
	register(second, &secondCalls, "second")
	if got, err := read(pinned); err != nil || got.Status != tree.StatusUnavailable || got.Encoded != nil {
		t.Fatalf("old view with replaced registration = %+v, %v", got, err)
	}
	if got, err := read(w.capture()); err != nil || !got.Pinned || string(got.Encoded) != `"29:second"` {
		t.Fatalf("replacement view = %+v (%q), %v", got, got.Encoded, err)
	}
	if firstCalls != 1 || secondCalls != 1 {
		t.Fatalf("projector calls = %d, %d; want one per generation", firstCalls, secondCalls)
	}
}

func TestReadViewSkipsMissingPayloads(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	b := w.bind("ns_a", "inst.1", 1)
	r := &retained{}
	if err := b.ObserveMember(b.Root(), memberSpec("amount"), r.read); err != nil {
		t.Fatal(err)
	}
	if err := b.View(projectedView(b, func([]byte, driver.ViewInputs) ([]byte, error) {
		t.Error("projector ran without a usable retained payload")
		return nil, nil
	})); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	d := listViews(t, cut, b.Root())[0]
	member := d.View.Records[0].Fields[0].Member
	for _, tc := range []struct {
		obs tree.Observation
		err error
	}{
		{obs: tree.Observation{Absent: true, Encoded: []byte("17")}},
		{obs: tree.Observation{Freshness: semreg.FreshnessStale, Encoded: []byte("17")}},
		{obs: tree.Observation{Raw: []byte{17}}},
		{err: errors.New("retained reader failed")},
	} {
		r.set(tc.obs)
		r.err = tc.err
		want, err := cut.Read(ctx, member, tree.ReadOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := cut.ReadView(ctx, d.Ref, "Sample", "reading", nil)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("view read = %+v, %v; want %+v", got, err, want)
		}
	}
}

func TestReadViewSkipsProjectionWhenReadIsFenced(t *testing.T) {
	w := newWorld(t)
	w.reserve("kind_a", "ns_a", "inst.1")
	instance := tree.InstanceRef{Driver: "kind_a", Instance: "inst.1"}
	w.life.set(instance, "running", 1)
	b := w.bind("ns_a", "inst.1", 1)
	fence := false
	if err := b.ReadMember(b.Root(), memberSpec("amount"), func(context.Context) ([]byte, error) {
		if fence {
			w.life.fence(instance, 1, "stopped")
		}
		return []byte("17"), nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.View(projectedView(b, func([]byte, driver.ViewInputs) ([]byte, error) {
		t.Error("projector ran after the view was fenced")
		return nil, nil
	})); err != nil {
		t.Fatal(err)
	}
	cut := w.capture()
	d := listViews(t, cut, b.Root())[0]
	fence = true
	got, err := cut.ReadView(ctx, d.Ref, "Sample", "reading", nil)
	if err != nil || got.Status != tree.StatusUnavailable || got.Instance == nil || got.Instance.Name != "stopped" || got.Encoded != nil {
		t.Fatalf("fenced read = %+v, %v", got, err)
	}
}
