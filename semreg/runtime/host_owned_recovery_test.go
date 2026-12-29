package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

const (
	successorRoom   v1.ResourceID = "room.shared"
	ownedSuccessor  v1.SourceID   = "source:successor"
	ownedCompetitor v1.SourceID   = "source:competitor"
)

// successionOptions grants the first home to the earlier source, two possible
// successors and a peer. The earlier source also has the second home.
func successionOptions(without ...v1.SourceID) HostOptions {
	grants := []HostPublicationGrant{
		{Source: ownedSource, Assets: []v1.AssetID{ownedHomeA, ownedHomeB}},
		{Source: ownedSuccessor, Assets: []v1.AssetID{ownedHomeA}},
		{Source: ownedCompetitor, Assets: []v1.AssetID{ownedHomeA}},
		{Source: ownedPeer, Assets: []v1.AssetID{ownedHomeA}},
	}
	return HostOptions{HostPublicationGrants: slices.DeleteFunc(grants, func(g HostPublicationGrant) bool {
		return slices.Contains(without, g.Source)
	})}
}

// nativeRoom is a room that the source observes on its own binding, with a
// qualified link and a first observation. Only the source tells two of them
// apart; the subject is the same.
func nativeRoom(rt *Runtime, asset v1.AssetID, source v1.SourceID, revision v1.Uint64, value string) v1.PublicationBatch {
	name := string(source)
	batch := ownedObservedRoom(rt, asset, source, string(successorRoom), value, false)
	binding := v1.NativeBindingID("binding:" + name)
	resource := &batch.ResourceUpserts[0]
	resource.Revision, resource.Anchor.Basis = revision, v1.AnchorNativeSlot
	resource.Origin = v1.OriginRef{OriginID: v1.OriginID("origin:" + name), Kind: v1.OriginNativeObservation,
		BindingID: &binding, Evidence: []v1.EvidenceRef{testEvidence("origin " + name)}}
	batch.BindingUpserts[0].BindingID, batch.IdentityLinkUpserts[0].BindingID = binding, binding
	fact := &batch.FactUpserts[0]
	fact.CandidateID, fact.BindingID, fact.Origin.BindingID = v1.CandidateID("candidate:"+name), &binding, &binding
	return batch
}

// send publishes the batch directly or through a staged commit.
func send(ctx context.Context, p *OwnedPublication, staged bool, batches ...v1.PublicationBatch) error {
	if !staged {
		for _, batch := range batches {
			if err := p.Publish(ctx, batch); err != nil {
				return err
			}
		}
		return nil
	}
	commit, err := p.Stage(ctx, batches...)
	if err != nil {
		return err
	}
	return commit.Commit(ctx)
}

func eachPath(t *testing.T, run func(t *testing.T, staged bool)) {
	t.Run("publish", func(t *testing.T) { run(t, false) })
	t.Run("stage", func(t *testing.T) { run(t, true) })
}

func mustSend(t *testing.T, ctx context.Context, p *OwnedPublication, staged bool, batches ...v1.PublicationBatch) {
	t.Helper()
	if err := send(ctx, p, staged, batches...); err != nil {
		t.Fatal(err)
	}
}

func mustWithdraw(t *testing.T, ctx context.Context, p *OwnedPublication) {
	t.Helper()
	if err := p.Withdraw(ctx); err != nil {
		t.Fatal(err)
	}
}

func reopenOwned(t *testing.T, rt *Runtime, state string, options HostOptions) *Runtime {
	t.Helper()
	if err := rt.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	return openOwnedRuntime(t, state, options)
}

func resourceIn(t *testing.T, snapshot v1.Snapshot, id v1.ResourceID) v1.Resource {
	t.Helper()
	at := slices.IndexFunc(snapshot.Resources, func(r v1.Resource) bool { return r.ResourceID == id })
	if at < 0 {
		t.Fatalf("%s has no resource %s", snapshot.AssetID, id)
	}
	return snapshot.Resources[at]
}

func currentCandidates(snapshot v1.Snapshot) []v1.CandidateID {
	var ids []v1.CandidateID
	for _, envelope := range snapshot.Facts {
		for _, candidate := range envelope.Candidates {
			ids = append(ids, candidate.CandidateID)
		}
	}
	return ids
}

// assertServedBy checks that the shared room is current once, on the source's
// own path, with the source's observation as its one current value.
func assertServedBy(t *testing.T, view View, asset v1.AssetID, source v1.SourceID, revision v1.Uint64) {
	t.Helper()
	homes := 0
	for _, member := range view.Members {
		for _, resource := range member.Resources {
			if resource.ResourceID != successorRoom || resource.State != v1.ResourceCurrent {
				continue
			}
			homes++
			if member.AssetID != asset || resource.Revision != revision || resource.Origin.SourceID == nil || *resource.Origin.SourceID != source {
				t.Fatalf("%s serves the room at revision %s from %v", member.AssetID, resource.Revision, resource.Origin.SourceID)
			}
		}
		if member.AssetID == asset {
			if got, want := currentCandidates(member), []v1.CandidateID{v1.CandidateID("candidate:" + string(source))}; !slices.Equal(got, want) {
				t.Fatalf("current observations = %v, want %v", got, want)
			}
		}
	}
	if homes != 1 {
		t.Fatalf("the room is current in %d homes", homes)
	}
}

func TestOwnedSuccessorRestoresWithdrawnResource(t *testing.T) {
	eachPath(t, func(t *testing.T, staged bool) {
		for _, restart := range []bool{false, true} {
			name := "same process"
			if restart {
				name = "after restart"
			}
			t.Run(name, func(t *testing.T) {
				ctx, state := context.Background(), t.TempDir()
				rt := openOwnedRuntime(t, state, successionOptions())
				earlier := openOwned(t, rt, ownedSource)
				mustSend(t, ctx, earlier, staged, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
				original := resourceIn(t, assetSnap(t, rt.svc, ownedHomeA), successorRoom)
				mustWithdraw(t, ctx, earlier)
				if restart {
					// The successor needs no grant of the earlier source.
					rt = reopenOwned(t, rt, state, successionOptions(ownedSource))
				}
				before := ownedHostCapture(t, ctx, rt)
				withdrawn := before.Members[0]
				if got := resourceIn(t, withdrawn, successorRoom); got.State != v1.ResourceWithdrawn || got.Revision != "2" || len(currentCandidates(withdrawn)) != 0 {
					t.Fatalf("after the withdrawal: %s at %s with %v", got.State, got.Revision, currentCandidates(withdrawn))
				}

				successor := openOwned(t, rt, ownedSuccessor)
				if err := send(ctx, successor, staged, nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")); err != nil {
					t.Fatalf("restore in the same home: %v", err)
				}
				after := ownedHostCapture(t, ctx, rt)
				assertServedBy(t, after, ownedHomeA, ownedSuccessor, "3")
				restored := after.Members[0]
				got := resourceIn(t, restored, successorRoom)
				if got.Kind != original.Kind || !reflect.DeepEqual(got.Anchor, original.Anchor) {
					t.Fatal("the restoration changed the subject")
				}
				if restored.Revisions.Semantic != successorRevision(withdrawn.Revisions.Semantic) || restored.Revisions.Structure != successorRevision(withdrawn.Revisions.Structure) {
					t.Fatalf("revisions %+v -> %+v", withdrawn.Revisions, restored.Revisions)
				}
				changes, err := rt.svc.Resume(ctx, before.Cursor, ownedFilter())
				if err != nil || changes.Resync || len(changes.Commits) != 1 || !reflect.DeepEqual(changes.Commits[0].Snapshots, after.Members) {
					t.Fatalf("the restoration is not one replayed step: %d commits, %v", len(changes.Commits), err)
				}
				if err := earlier.Publish(ctx, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource}); err == nil {
					t.Fatal("the withdrawn handle published")
				}

				// Reopen with the restoration in the tail, then folded into the
				// stored state. The earlier source returns each time.
				for _, folded := range []bool{false, true} {
					if folded {
						successor = openOwned(t, rt, ownedSuccessor)
						for i := 0; i <= recoveryTail; i++ {
							mustSend(t, ctx, successor, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSuccessor})
						}
						after = ownedHostCapture(t, ctx, rt)
					}
					rt = reopenOwned(t, rt, state, successionOptions())
					reopened := ownedHostCapture(t, ctx, rt)
					if !reflect.DeepEqual(reopened.Members, after.Members) {
						t.Fatalf("restart changed the restored home, folded=%t", folded)
					}
					assertServedBy(t, reopened, ownedHomeA, ownedSuccessor, "3")
					returned := withoutFacts(nativeRoom(rt, ownedHomeA, ownedSource, "4", "29115"))
					onBinding(&returned, "binding:returned")
					if err := send(ctx, openOwned(t, rt, ownedSource), staged, returned); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
						t.Fatalf("the earlier source took the subject back: %v", err)
					}
					assertOwnedView(t, ownedHostCapture(t, ctx, rt), reopened)
				}
				// The new owner's withdrawal releases the subject again.
				mustWithdraw(t, ctx, openOwned(t, rt, ownedSuccessor))
				returned := nativeRoom(rt, ownedHomeA, ownedCompetitor, "5", "29115")
				mustSend(t, ctx, openOwned(t, rt, ownedCompetitor), staged, returned)
				assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedCompetitor, "5")
			})
		}
	})
}

func successorRevision(revision v1.Uint64) v1.Uint64 {
	n, _ := strconv.ParseUint(string(revision), 10, 64)
	return v1.Uint64(strconv.FormatUint(n+1, 10))
}

// ownedAccepted is the accepted state a refusal must leave as it was.
type ownedAccepted struct {
	view    View
	records map[v1.AssetID]map[string]v1.SourceID
	homes   resourceHomes
}

func acceptedOwned(t *testing.T, ctx context.Context, rt *Runtime) ownedAccepted {
	t.Helper()
	state := ownedAccepted{view: ownedHostCapture(t, ctx, rt), records: map[v1.AssetID]map[string]v1.SourceID{}}
	rt.svc.mu.Lock()
	for asset, records := range rt.svc.ownedRecords {
		state.records[asset] = maps.Clone(records)
	}
	rt.svc.mu.Unlock()
	rt.recovery.mu.Lock()
	state.homes = maps.Clone(rt.recovery.homes)
	rt.recovery.mu.Unlock()
	return state
}

func assertAcceptedOwned(t *testing.T, ctx context.Context, rt *Runtime, want ownedAccepted) {
	t.Helper()
	got := acceptedOwned(t, ctx, rt)
	assertOwnedView(t, got.view, want.view)
	if !reflect.DeepEqual(got.records, want.records) || !reflect.DeepEqual(got.homes, want.homes) {
		t.Fatal("the recorded owner or the last home of a record changed")
	}
}

// withExtra adds one record that would be valid by itself.
func withExtra(batch v1.PublicationBatch) v1.PublicationBatch {
	extra := ownedVehicle(batch.AssetID, batch.SourceID, "vehicle.extra")
	batch.ResourceUpserts = append(slices.Clone(batch.ResourceUpserts), extra.ResourceUpserts...)
	slices.SortFunc(batch.ResourceUpserts, func(a, b v1.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	return batch
}

// refuseBoth sends the batch through both paths and requires that nothing of it
// stays.
func refuseBoth(t *testing.T, ctx context.Context, rt *Runtime, p *OwnedPublication, batch v1.PublicationBatch, want v1.ErrorID) {
	t.Helper()
	before := acceptedOwned(t, ctx, rt)
	for _, staged := range []bool{false, true} {
		if err := send(ctx, p, staged, withExtra(batch)); v1.ErrorIdentifier(err) != want {
			t.Fatalf("staged=%t: got %v, want %s", staged, err, want)
		}
		assertAcceptedOwned(t, ctx, rt, before)
	}
}

// departingRoom withdraws only the room, and what names it, from its home.
func departingRoom(batch v1.PublicationBatch) v1.PublicationBatch {
	resource, link := batch.ResourceUpserts[0], batch.IdentityLinkUpserts[0]
	resource.State, resource.Revision = v1.ResourceWithdrawn, successorRevision(resource.Revision)
	link.State, link.Revision = v1.LinkWithdrawn, "2"
	return v1.PublicationBatch{AssetID: batch.AssetID, SourceID: batch.SourceID, ResourceUpserts: []v1.Resource{resource},
		IdentityLinkUpserts: []v1.IdentityLink{link}, FactWithdrawals: []v1.CandidateID{batch.FactUpserts[0].CandidateID}}
}

// onBinding observes the room through another binding.
func onBinding(batch *v1.PublicationBatch, id v1.NativeBindingID) {
	batch.BindingUpserts[0].BindingID, batch.IdentityLinkUpserts[0].BindingID = id, id
	batch.ResourceUpserts[0].Origin.BindingID = &id
	for i := range batch.FactUpserts {
		batch.FactUpserts[i].BindingID, batch.FactUpserts[i].Origin.BindingID = &id, &id
		batch.FactUpserts[i].Revision = "2"
	}
}

func withoutFacts(batch v1.PublicationBatch) v1.PublicationBatch {
	batch.FactUpserts = nil
	return batch
}

func TestOwnedSuccessorRefusals(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	options := successionOptions()
	options.HostPublicationGrants = append(options.HostPublicationGrants, HostPublicationGrant{Source: "source:elsewhere", Assets: []v1.AssetID{ownedHomeB}})
	rt := openOwnedRuntime(t, state, options)
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	fenced := openOwned(t, rt, ownedSuccessor)
	successor := openOwned(t, rt, ownedSuccessor)
	room := func() v1.PublicationBatch { return nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315") }

	t.Run("active owner", func(t *testing.T) {
		active := room()
		active.ResourceUpserts[0].Revision = "2"
		refuseBoth(t, ctx, rt, successor, active, v1.DuplicateIdentity)
	})
	mustWithdraw(t, ctx, earlier)
	t.Run("home outside the grant", func(t *testing.T) {
		refuseBoth(t, ctx, rt, openOwned(t, rt, "source:elsewhere"), nativeRoom(rt, ownedHomeA, "source:elsewhere", "3", "29315"), v1.InvalidValue)
	})
	t.Run("fenced handle", func(t *testing.T) { refuseBoth(t, ctx, rt, fenced, room(), v1.StaleDriverGeneration) })

	text := func(s string) *string { return &s }
	key, parent := digestOf("another unit"), v1.ResourceID("unit.other")
	resource := func(change func(*v1.Resource)) func(*v1.PublicationBatch) {
		return func(b *v1.PublicationBatch) { change(&b.ResourceUpserts[0]) }
	}
	link := func(change func(*v1.IdentityLink)) func(*v1.PublicationBatch) {
		return func(b *v1.PublicationBatch) {
			b.FactUpserts = nil // The observation needs the same link.
			change(&b.IdentityLinkUpserts[0])
		}
	}
	extra := v1.ResourceID("vehicle.extra")
	for _, tc := range []struct {
		name   string
		mutate func(*v1.PublicationBatch)
		want   v1.ErrorID
	}{
		{"kind", resource(func(r *v1.Resource) { r.Kind = "resource.zone" }), v1.IdentityDrift},
		{"anchor class", resource(func(r *v1.Resource) { r.Anchor.Class = v1.AnchorEquipment }), v1.IdentityDrift},
		{"anchor basis", resource(func(r *v1.Resource) { r.Anchor.Basis = v1.AnchorOperatorSlot }), v1.IdentityDrift},
		{"anchor parent", resource(func(r *v1.Resource) { r.Anchor.Parent = &parent }), v1.IdentityDrift},
		{"anchor slot", resource(func(r *v1.Resource) { r.Anchor.Slot = text("other slot") }), v1.IdentityDrift},
		{"allowed anchor upgrade", resource(func(r *v1.Resource) {
			r.Supersedes = &v1.AnchorSupersession{Previous: r.Anchor, Evidence: r.Anchor.Evidence}
			r.Anchor.Basis, r.Anchor.Scheme, r.Anchor.Key = v1.AnchorNativeIdentity, text("scheme.ieee.eui48"), &key
		}), v1.IdentityDrift},
		{"supersession record", resource(func(r *v1.Resource) {
			r.Supersedes = &v1.AnchorSupersession{Previous: r.Anchor, Evidence: r.Anchor.Evidence}
		}), v1.IdentityDrift},
		{"withdraw", resource(func(r *v1.Resource) { r.State = v1.ResourceWithdrawn }), v1.DuplicateIdentity},
		{"retire", resource(func(r *v1.Resource) { r.State = v1.ResourceRetired }), v1.DuplicateIdentity},
		{"revision", resource(func(r *v1.Resource) { r.Revision = "1" }), v1.RevisionConflict},
		{"no link", func(b *v1.PublicationBatch) { b.FactUpserts, b.IdentityLinkUpserts = nil, nil }, v1.IdentityNotQualified},
		{"candidate link", link(func(l *v1.IdentityLink) { l.State = v1.LinkCandidate }), v1.IdentityNotQualified},
		{"link without a resource", link(func(l *v1.IdentityLink) { l.Resource = nil }), v1.IdentityNotQualified},
		{"link to another resource", link(func(l *v1.IdentityLink) { l.Resource = &extra }), v1.IdentityNotQualified},
		{"origin on an unlinked binding", func(b *v1.PublicationBatch) {
			other := b.BindingUpserts[0]
			other.BindingID += ":unlinked"
			b.BindingUpserts = append(b.BindingUpserts, other)
			b.ResourceUpserts[0].Origin.BindingID = &other.BindingID
		}, v1.IdentityNotQualified},
		{"origin on the earlier binding", func(b *v1.PublicationBatch) {
			id := v1.NativeBindingID("binding:" + string(ownedSource))
			b.ResourceUpserts[0].Origin.BindingID = &id
		}, v1.IdentityNotQualified},
		{"earlier binding", func(b *v1.PublicationBatch) {
			id := v1.NativeBindingID("binding:" + string(ownedSource))
			b.FactUpserts = nil
			b.BindingUpserts[0].BindingID, b.IdentityLinkUpserts[0].BindingID, b.ResourceUpserts[0].Origin.BindingID = id, id, &id
		}, v1.DuplicateIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			batch := room()
			tc.mutate(&batch)
			refuseBoth(t, ctx, rt, successor, batch, tc.want)
		})
	}
	t.Run("anchor key of another current resource", func(t *testing.T) {
		holder := withoutFacts(nativeRoom(rt, ownedHomeA, ownedPeer, "1", "29315"))
		other := v1.ResourceID("room.other")
		holder.ResourceUpserts[0].ResourceID, holder.IdentityLinkUpserts[0].Resource = other, &other
		peer := openOwned(t, rt, ownedPeer)
		mustSend(t, ctx, peer, false, holder)
		refuseBoth(t, ctx, rt, successor, room(), v1.DuplicateIdentity)
		mustWithdraw(t, ctx, peer)
	})

	before := ownedHostCapture(t, ctx, rt)
	rt = reopenOwned(t, rt, state, options)
	if got := ownedHostCapture(t, ctx, rt); !reflect.DeepEqual(got.Members, before.Members) {
		t.Fatal("a refused attempt was recovered")
	}
	mustSend(t, ctx, openOwned(t, rt, ownedSuccessor), true, withExtra(room()))
	assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
}

// An owner that withdrew only the resource is still active.
func TestOwnedSuccessorNeedsTheOwnersWithdrawal(t *testing.T) {
	eachPath(t, func(t *testing.T, staged bool) {
		for _, ending := range []string{"owner withdraws", "owner restores"} {
			t.Run(ending, func(t *testing.T) {
				ctx, state := context.Background(), t.TempDir()
				rt := openOwnedRuntime(t, state, successionOptions())
				earlier := openOwned(t, rt, ownedSource)
				first := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
				mustSend(t, ctx, earlier, staged, first)
				mustSend(t, ctx, earlier, staged, departingRoom(first))
				room := nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")
				refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), room, v1.DuplicateIdentity)

				rt = reopenOwned(t, rt, state, successionOptions())
				earlier = openOwned(t, rt, ownedSource)
				if got := resourceIn(t, assetSnap(t, rt.svc, ownedHomeA), successorRoom); got.State != v1.ResourceWithdrawn {
					t.Fatalf("the room is %s after the reopen", got.State)
				}
				// The publishing port has no way to end or replace an epoch.
				epoch := assetSnap(t, rt.svc, ownedHomeA).Sources[0].SourceEpochID
				retire := v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource, SourceRetirements: []v1.SourceEpochID{epoch}}
				replace := retire
				replace.SourceUpserts = ownedVehicle(ownedHomeA, ownedSource, "unused").SourceUpserts
				for _, batch := range []v1.PublicationBatch{retire, replace} {
					refuseBoth(t, ctx, rt, earlier, batch, v1.StaleDriverGeneration)
				}
				if got := assetSnap(t, rt.svc, ownedHomeA).Sources[0]; got.SourceEpochID != epoch || got.State != v1.SourceCurrent {
					t.Fatalf("the owner's epoch became %s, %s", got.SourceEpochID, got.State)
				}
				successor := openOwned(t, rt, ownedSuccessor)
				refuseBoth(t, ctx, rt, successor, room, v1.DuplicateIdentity)

				if ending == "owner withdraws" {
					mustWithdraw(t, ctx, earlier)
					mustSend(t, ctx, successor, staged, room)
					assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
					return
				}
				again := nativeRoom(rt, ownedHomeA, ownedSource, "3", "29115")
				again.SourceUpserts = nil
				onBinding(&again, "binding:again")
				mustSend(t, ctx, earlier, staged, again)
				assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSource, "3")
			})
		}
	})
}

func TestOwnedSuccessorAfterReopenWithCurrentResource(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openOwnedRuntime(t, state, successionOptions())
	mustSend(t, ctx, openOwned(t, rt, ownedSource), false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	// Neither the end of the process nor the lost grant withdraws the owner.
	rt = reopenOwned(t, rt, state, successionOptions(ownedSource))
	takeover := nativeRoom(rt, ownedHomeA, ownedSuccessor, "2", "29315")
	refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), takeover, v1.DuplicateIdentity)
	rt = reopenOwned(t, rt, state, successionOptions())
	mustWithdraw(t, ctx, openOwned(t, rt, ownedSource))
	if got := resourceIn(t, assetSnap(t, rt.svc, ownedHomeA), successorRoom); got.State != v1.ResourceWithdrawn || got.Revision != "2" {
		t.Fatalf("the completed withdrawal left %s at %s", got.State, got.Revision)
	}
	mustSend(t, ctx, openOwned(t, rt, ownedSuccessor), true, nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"))
	assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
}

func TestOwnedSuccessorCannotRestoreRetiredResource(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openOwnedRuntime(t, state, successionOptions())
	earlier := openOwned(t, rt, ownedSource)
	first := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
	mustSend(t, ctx, earlier, false, first)
	retired := departingRoom(first)
	retired.ResourceUpserts[0].State = v1.ResourceRetired
	mustSend(t, ctx, earlier, false, retired)
	mustWithdraw(t, ctx, earlier)
	for range 2 {
		room := nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")
		refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), room, v1.DuplicateIdentity)
		own := withoutFacts(nativeRoom(rt, ownedHomeA, ownedSource, "3", "29115"))
		onBinding(&own, "binding:returned")
		refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSource), own, v1.DuplicateIdentity)
		rt = reopenOwned(t, rt, state, successionOptions())
	}
}

func TestOwnedSuccessorCannotRestoreResourceRetiredElsewhere(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openOwnedRuntime(t, state, successionOptions())
	earlier := openOwned(t, rt, ownedSource)
	elsewhere := nativeRoom(rt, ownedHomeB, ownedSource, "1", "29115")
	mustSend(t, ctx, earlier, true, elsewhere)
	here := movedRoom(rt, ownedSource)
	here.AssetID, here.SourceUpserts = ownedHomeA, elsewhere.SourceUpserts
	here.BindingUpserts[0].AssetID, here.IdentityLinkUpserts[0].AssetID = ownedHomeA, ownedHomeA
	mustSend(t, ctx, earlier, true, departingRoom(elsewhere), here)
	mustSend(t, ctx, earlier, true, departingRoom(here))
	retired := departingRoom(elsewhere).ResourceUpserts
	retired[0].State, retired[0].Revision = v1.ResourceRetired, "3"
	mustSend(t, ctx, earlier, true, v1.PublicationBatch{AssetID: ownedHomeB, SourceID: ownedSource, ResourceUpserts: retired})
	mustWithdraw(t, ctx, earlier)
	for range 2 {
		refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"), v1.DuplicateIdentity)
		rt = reopenOwned(t, rt, state, successionOptions())
	}
}

// The retirement outlives the entries and the state of the driver that made it,
// which a restore leaves out once the driver has another asset.
func TestOwnedSuccessorCannotRestoreResourceRetiredByMovedDriver(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	options := driverSuccessionOptions()
	rt, ref := openOwnedDriver(t, state, options, ownedHomeA)
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
	mustPublishAsDriver(t, ctx, rt, ref, v1.ResourceCurrent, "1")
	mustPublishAsDriver(t, ctx, rt, ref, v1.ResourceWithdrawn, "2")
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, ownedVehicle(ownedHomeB, ownedSource, "vehicle.owned"))
	mustWithdraw(t, ctx, earlier)
	mustPublishAsDriver(t, ctx, rt, ref, v1.ResourceRetired, "3")

	// The earlier source is the recorded owner in its home, and is refused too.
	refuseClaims := func() {
		t.Helper()
		for _, source := range []v1.SourceID{ownedSuccessor, ownedSource} {
			claim := ownedVehicle(ownedHomeB, source, "vehicle.owned")
			claim.ResourceUpserts[0].Revision = "3"
			refuseBoth(t, ctx, rt, openOwned(t, rt, source), claim, v1.DuplicateIdentity)
		}
	}
	refuseClaims()
	retiredInTail := func() bool {
		entries, _ := readTail(decodeEnv(rt.recovery.store.Recovery().Payload))
		return slices.ContainsFunc(entries, func(e *tailEntry) bool {
			return slices.ContainsFunc(e.record.Batch.ResourceUpserts, func(r v1.Resource) bool { return r.State == v1.ResourceRetired })
		})
	}
	if !retiredInTail() {
		t.Fatal("the retirement left the tail before the driver moved")
	}
	for _, compacted := range []bool{false, true} {
		if compacted {
			peer := openOwned(t, rt, ownedPeer)
			for i := 0; i <= recoveryTail; i++ {
				mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
			}
			if retiredInTail() {
				t.Fatal("the retirement stayed in the tail")
			}
			refuseClaims()
		}
		if err := rt.Close(ctx); err != nil {
			t.Fatal(err)
		}
		rt, _ = openOwnedDriver(t, state, options, "asset:driver-moved")
		if slices.ContainsFunc(assetSnap(t, rt.svc, ownedHomeA).Resources, func(r v1.Resource) bool { return r.ResourceID == "vehicle.owned" }) {
			t.Fatal("the driver's resource stayed in the home it left")
		}
		refuseClaims()
	}
}

func TestOwnedSuccessorOnOperatorSlot(t *testing.T) {
	eachPath(t, func(t *testing.T, staged bool) {
		ctx := context.Background()
		rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
		earlier := openOwned(t, rt, ownedSource)
		mustSend(t, ctx, earlier, staged, ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned"))
		mustWithdraw(t, ctx, earlier)
		successor := openOwned(t, rt, ownedSuccessor)
		restored := ownedVehicle(ownedHomeA, ownedSuccessor, "vehicle.owned")
		restored.ResourceUpserts[0].Revision = "3"
		unproven := ownedVehicle(ownedHomeA, ownedSuccessor, "vehicle.owned")
		unproven.ResourceUpserts[0].Revision, unproven.ResourceUpserts[0].Origin.Evidence = "3", nil
		before := acceptedOwned(t, ctx, rt)
		if err := send(ctx, successor, staged, unproven); err == nil {
			t.Fatal("an operator origin without evidence restored the vehicle")
		}
		assertAcceptedOwned(t, ctx, rt, before)
		mustSend(t, ctx, successor, staged, restored)
		if got := resourceIn(t, assetSnap(t, rt.svc, ownedHomeA), "vehicle.owned"); got.State != v1.ResourceCurrent || got.Revision != "3" {
			t.Fatalf("the vehicle is %s at %s", got.State, got.Revision)
		}
	})
}

// installedUnits is a unit on a slot with a valve, a replaceable child with its
// own native identity, and a part on a slot of that child. Each has a link that
// identifies it.
func installedUnits(source v1.SourceID, revision v1.Uint64) v1.PublicationBatch {
	evidence := []v1.EvidenceRef{testEvidence("units")}
	unit, child, scheme, childKey := v1.ResourceID("unit"), v1.ResourceID("unit.child"), "scheme.ieee.eui48", digestOf("child token")
	batch := v1.PublicationBatch{AssetID: ownedHomeA, SourceID: source,
		SourceUpserts: []v1.SourceDescriptor{descriptorOf(SessionSpec{Source: source}, "owned")}}
	for _, item := range []struct {
		id     v1.ResourceID
		kind   v1.DefinitionID
		anchor v1.ResourceAnchor
		key    *v1.Digest
	}{
		{unit, "resource.heat_generator", v1.ResourceAnchor{Class: v1.AnchorEquipment, Basis: v1.AnchorNativeSlot}, nil},
		{child, "resource.compressor", v1.ResourceAnchor{Class: v1.AnchorComponent, Basis: v1.AnchorNativeIdentity, Parent: &unit, Scheme: &scheme, Key: &childKey}, &childKey},
		{"unit.child.part", "resource.fan", v1.ResourceAnchor{Class: v1.AnchorComponent, Basis: v1.AnchorNativeSlot, Parent: &child}, &childKey},
		{"unit.valve", "resource.valve", v1.ResourceAnchor{Class: v1.AnchorComponent, Basis: v1.AnchorNativeSlot, Parent: &unit}, nil},
	} {
		slot, binding := "slot "+string(item.id), v1.NativeBindingID("binding:"+string(source)+":"+string(item.id))
		item.anchor.Slot, item.anchor.Evidence = &slot, evidence
		batch.ResourceUpserts = append(batch.ResourceUpserts, v1.Resource{ResourceID: item.id, Kind: item.kind, Anchor: item.anchor,
			State: v1.ResourceCurrent, Revision: revision,
			Origin: v1.OriginRef{OriginID: "origin:units", Kind: v1.OriginNativeObservation, BindingID: &binding, Evidence: evidence}})
		record := bindingOf(SessionSpec{Source: source, Asset: ownedHomeA}, string(binding), string(item.id))
		batch.BindingUpserts = append(batch.BindingUpserts, record)
		batch.IdentityLinkUpserts = append(batch.IdentityLinkUpserts, v1.IdentityLink{BindingID: binding, State: v1.LinkQualified,
			Basis: evidence, Revision: "1", Resource: &item.id, Key: item.key})
	}
	return batch
}

func TestOwnedSuccessorIdentifiesTheInstalledUnit(t *testing.T) {
	ctx := context.Background()
	childKey, otherKey := digestOf("child token"), digestOf("replacement token")
	open := func(t *testing.T, drop v1.ResourceID) (*Runtime, *OwnedPublication) {
		t.Helper()
		rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
		earlier, units := openOwned(t, rt, ownedSource), installedUnits(ownedSource, "1")
		units.ResourceUpserts = slices.DeleteFunc(units.ResourceUpserts, func(r v1.Resource) bool { return r.ResourceID == drop })
		units.IdentityLinkUpserts = slices.DeleteFunc(units.IdentityLinkUpserts, func(l v1.IdentityLink) bool { return *l.Resource == drop })
		mustSend(t, ctx, earlier, false, units)
		mustWithdraw(t, ctx, earlier)
		return rt, openOwned(t, rt, ownedSuccessor)
	}
	// only restores one resource, through one link.
	only := func(id, named v1.ResourceID, key *v1.Digest) v1.PublicationBatch {
		units := installedUnits(ownedSuccessor, "3")
		at := slices.IndexFunc(units.ResourceUpserts, func(r v1.Resource) bool { return r.ResourceID == id })
		units.ResourceUpserts = units.ResourceUpserts[at : at+1]
		units.BindingUpserts = units.BindingUpserts[at : at+1]
		units.IdentityLinkUpserts = units.IdentityLinkUpserts[at : at+1]
		units.IdentityLinkUpserts[0].Resource, units.IdentityLinkUpserts[0].Key = &named, key
		return units
	}
	cases := []struct {
		name      string
		id, named v1.ResourceID
		key       *v1.Digest
		admitted  bool
	}{
		{"valve", "unit.valve", "unit.valve", nil, true},
		{"valve through its unit", "unit.valve", "unit", nil, true},
		{"valve through a sibling", "unit.valve", "unit.child", &childKey, false},
		{"unit through its child", "unit", "unit.child", &childKey, false},
		{"child", "unit.child", "unit.child", &childKey, true},
		{"child without a key", "unit.child", "unit.child", nil, false},
		{"child with another key", "unit.child", "unit.child", &otherKey, false},
		{"child through its unit", "unit.child", "unit", nil, false},
		{"child through its unit with the key", "unit.child", "unit", &childKey, false},
		{"part", "unit.child.part", "unit.child.part", &childKey, true},
		{"part without the unit key", "unit.child.part", "unit.child.part", nil, false},
		{"part of another unit", "unit.child.part", "unit.child.part", &otherKey, false},
		{"part through its child", "unit.child.part", "unit.child", &childKey, true},
		{"part through its child without a key", "unit.child.part", "unit.child", nil, false},
		{"part above the child", "unit.child.part", "unit", &childKey, false},
	}
	t.Run("refused", func(t *testing.T) {
		rt, successor := open(t, "")
		for _, tc := range cases {
			if !tc.admitted {
				t.Run(tc.name, func(t *testing.T) {
					refuseBoth(t, ctx, rt, successor, only(tc.id, tc.named, tc.key), v1.IdentityNotQualified)
				})
			}
		}
		// A replaced unit has another key, and its link agrees with it.
		replaced, scheme := only("unit.child", "unit.child", &otherKey), "scheme.ieee.eui64"
		replaced.ResourceUpserts[0].Anchor.Key = &otherKey
		refuseBoth(t, ctx, rt, successor, replaced, v1.IdentityDrift)
		renamed := only("unit.child", "unit.child", &childKey)
		renamed.ResourceUpserts[0].Anchor.Scheme = &scheme
		refuseBoth(t, ctx, rt, successor, renamed, v1.IdentityDrift)
	})
	for _, tc := range cases {
		if !tc.admitted {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			eachPath(t, func(t *testing.T, staged bool) {
				rt, successor := open(t, "")
				mustSend(t, ctx, successor, staged, only(tc.id, tc.named, tc.key))
				if got := resourceIn(t, assetSnap(t, rt.svc, ownedHomeA), tc.id); got.State != v1.ResourceCurrent || got.Revision != "3" {
					t.Fatalf("%s is %s at %s", tc.id, got.State, got.Revision)
				}
			})
		})
	}
	t.Run("unknown enclosing unit", func(t *testing.T) {
		rt, successor := open(t, "unit.child")
		refuseBoth(t, ctx, rt, successor, only("unit.child.part", "unit.child.part", &childKey), v1.IdentityNotQualified)
	})
	t.Run("function through its parent", func(t *testing.T) {
		// A function ends its own chain, as for its observations.
		rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
		earlier, parent := openOwned(t, rt, ownedSource), v1.ResourceID("vehicle.parent")
		first := withoutFacts(nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
		first.ResourceUpserts[0].Anchor.Parent = &parent
		first.ResourceUpserts = append(first.ResourceUpserts, ownedVehicle(ownedHomeA, ownedSource, string(parent)).ResourceUpserts...)
		mustSend(t, ctx, earlier, false, first)
		mustWithdraw(t, ctx, earlier)
		room := withoutFacts(nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"))
		room.ResourceUpserts[0].Anchor.Parent, room.IdentityLinkUpserts[0].Resource = &parent, &parent
		refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), room, v1.IdentityNotQualified)
	})
}

func movedRoom(rt *Runtime, source v1.SourceID) v1.PublicationBatch {
	moved := nativeRoom(rt, ownedHomeB, source, "1", "29115")
	onBinding(&moved, v1.NativeBindingID("binding:"+string(source)+":moved"))
	return moved
}

func TestOwnedSuccessorOnlyInTheLastHome(t *testing.T) {
	for _, folded := range []bool{false, true} {
		name := "in the tail"
		if folded {
			name = "folded"
		}
		t.Run(name, func(t *testing.T) {
			ctx, state := context.Background(), t.TempDir()
			options := successionOptions()
			options.HostPublicationGrants[2].Assets = []v1.AssetID{ownedHomeB} // The competitor has the last home.
			rt := openOwnedRuntime(t, state, options)
			earlier := openOwned(t, rt, ownedSource)
			first := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
			mustSend(t, ctx, earlier, true, first)
			mustSend(t, ctx, earlier, true, departingRoom(first), movedRoom(rt, ownedSource))
			mustSend(t, ctx, earlier, true, departingRoom(movedRoom(rt, ownedSource)))
			// Withdraw completes in the former home and fails before the last one.
			intents := 0
			interrupted, cancel := context.WithCancel(ctx)
			rt.recovery.beforeApply = func() {
				if intents++; intents == 2 {
					cancel()
				}
			}
			if err := earlier.Withdraw(interrupted); err == nil {
				t.Fatal("the interrupted withdrawal completed")
			}
			rt.recovery.beforeApply = nil
			states := func() (former, last v1.SourceState) {
				return assetSnap(t, rt.svc, ownedHomeA).Sources[0].State, assetSnap(t, rt.svc, ownedHomeB).Sources[0].State
			}
			if former, last := states(); former != v1.SourceRetired || last != v1.SourceCurrent {
				t.Fatalf("the earlier source is %s in the former home and %s in the last", former, last)
			}
			if folded {
				peer := openOwned(t, rt, ownedPeer)
				mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
				for range recoveryTail {
					mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
				}
			}
			formerRoom := func() v1.PublicationBatch { return nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315") }
			lastRoom := func() v1.PublicationBatch { return nativeRoom(rt, ownedHomeB, ownedCompetitor, "3", "29315") }
			for range 2 {
				refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), formerRoom(), v1.DuplicateIdentity)
				refuseBoth(t, ctx, rt, openOwned(t, rt, ownedCompetitor), lastRoom(), v1.DuplicateIdentity)
				rt = reopenOwned(t, rt, state, options)
			}
			mustWithdraw(t, ctx, openOwned(t, rt, ownedSource))
			for range 2 {
				refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), formerRoom(), v1.DuplicateIdentity)
				rt = reopenOwned(t, rt, state, options)
			}
			mustSend(t, ctx, openOwned(t, rt, ownedCompetitor), !folded, lastRoom())
			assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeB, ownedCompetitor, "3")
			refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), formerRoom(), v1.DuplicateIdentity)
		})
	}
}

// A managed driver can publish a withdrawn resource in its own home. That home
// is then the last one, also after the driver withdrew the resource there.
func TestOwnedSuccessorAfterManagedDriverMovedResource(t *testing.T) {
	ctx := context.Background()
	rt, ref, _ := openBinderWithOwnedPublication(t)
	if err := rt.setHostPublicationGrants([]HostPublicationGrant{
		{Source: ownedSource, Assets: []v1.AssetID{ownedHomeB}}, {Source: ownedSuccessor, Assets: []v1.AssetID{ownedHomeA, ownedHomeB}},
	}); err != nil {
		t.Fatal(err)
	}
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, ownedVehicle(ownedHomeB, ownedSource, "vehicle.owned"))
	mustWithdraw(t, ctx, earlier)
	port := &hostPublisher{session: sessionOf(t, rt, ref), rt: rt}
	successor := openOwned(t, rt, ownedSuccessor)
	for i, state := range []v1.ResourceState{v1.ResourceCurrent, v1.ResourceWithdrawn} {
		batch := ownedVehicle(ownedHomeA, port.session.spec.Source, "vehicle.owned")
		batch.SourceUpserts = nil
		batch.ResourceUpserts[0].State, batch.ResourceUpserts[0].Revision = state, v1.Uint64(strconv.Itoa(i+1))
		tx, err := port.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Stage(batch); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for _, home := range []v1.AssetID{ownedHomeA, ownedHomeB} {
			claim := ownedVehicle(home, ownedSuccessor, "vehicle.owned")
			claim.ResourceUpserts[0].Revision = "3"
			refuseBoth(t, ctx, rt, successor, claim, v1.DuplicateIdentity)
		}
	}
}

// driverSuccessionOptions grants the second home to the earlier source and its
// successor, and the first one, where the managed driver starts, to a peer.
func driverSuccessionOptions() HostOptions {
	return HostOptions{HostPublicationGrants: []HostPublicationGrant{
		{Source: ownedSource, Assets: []v1.AssetID{ownedHomeB}}, {Source: ownedSuccessor, Assets: []v1.AssetID{ownedHomeB}},
		{Source: ownedPeer, Assets: []v1.AssetID{ownedHomeA}},
	}}
}

// openOwnedDriver is a host with one managed driver on the asset.
func openOwnedDriver(t *testing.T, state string, options HostOptions, asset v1.AssetID) (*Runtime, life.Ref) {
	t.Helper()
	ctx, ref := context.Background(), life.Ref{Driver: binderKind, Instance: "binder.one"}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: newTestClock(),
		Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Asset: asset,
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
	}, options, binderFactory{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	if err := rt.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := rt.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return rt, ref
}

// mustPublishAsDriver publishes the owned vehicle in the driver's first home.
func mustPublishAsDriver(t *testing.T, ctx context.Context, rt *Runtime, ref life.Ref, state v1.ResourceState, revision v1.Uint64) {
	t.Helper()
	port := &hostPublisher{session: sessionOf(t, rt, ref), rt: rt}
	batch := ownedVehicle(ownedHomeA, port.session.spec.Source, "vehicle.owned")
	batch.SourceUpserts = nil
	batch.ResourceUpserts[0].State, batch.ResourceUpserts[0].Revision = state, revision
	tx, err := port.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Stage(batch); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// The last home stays known after the driver that had the resource there moved
// to another asset, whose restore leaves the driver's entries out.
func TestOwnedSuccessorAfterManagedDriverLeftTheLastHome(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	options := driverSuccessionOptions()
	rt, ref := openOwnedDriver(t, state, options, ownedHomeA)
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, ownedVehicle(ownedHomeB, ownedSource, "vehicle.owned"))
	mustWithdraw(t, ctx, earlier)
	mustPublishAsDriver(t, ctx, rt, ref, v1.ResourceCurrent, "1")
	for range 3 {
		if err := rt.Close(ctx); err != nil {
			t.Fatal(err)
		}
		rt, _ = openOwnedDriver(t, state, options, "asset:driver-moved")
		if slices.ContainsFunc(assetSnap(t, rt.svc, ownedHomeA).Resources, func(r v1.Resource) bool { return r.ResourceID == "vehicle.owned" }) {
			t.Fatal("the driver's resource stayed in the home it left")
		}
		claim := ownedVehicle(ownedHomeB, ownedSuccessor, "vehicle.owned")
		claim.ResourceUpserts[0].Revision = "3"
		refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), claim, v1.DuplicateIdentity)
	}
}

// An exact retry of the latest batch of a runtime session changes no cut, so it
// does not make the resource current there again.
func TestOwnedSuccessorAfterRetryInTheFormerHome(t *testing.T) {
	for _, folded := range []bool{false, true} {
		t.Run("folded="+strconv.FormatBool(folded), func(t *testing.T) {
			ctx, options := context.Background(), successionOptions()
			options.HostPublicationGrants[2].Assets = []v1.AssetID{ownedHomeB} // The competitor has the last home.
			rt := openOwnedRuntime(t, t.TempDir(), options)
			commit := func(session *Session, batch v1.PublicationBatch) {
				t.Helper()
				tx, err := session.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if err := tx.Stage(batch); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			// Two sessions share the former home. The second withdraws what the
			// first published, whose latest batch stays the publication.
			var sessions []*Session
			var batches []v1.PublicationBatch
			for i, state := range []v1.ResourceState{v1.ResourceCurrent, v1.ResourceWithdrawn} {
				name := strconv.Itoa(i + 1)
				session, err := rt.svc.OpenSession(SessionSpec{Driver: binderKind, Instance: driver.InstanceKey("retry." + name), Asset: ownedHomeA,
					Source: v1.SourceID("source:retry-" + name), Epoch: v1.SourceEpochID("epoch:retry-" + name), Generation: "1", Graph: true, Validators: hostValidators()})
				if err != nil {
					t.Fatal(err)
				}
				batch, err := session.Prepare(func(b *v1.PublicationBatch) {
					b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "retry")}
					b.ResourceUpserts = ownedVehicle(ownedHomeA, session.spec.Source, "vehicle.owned").ResourceUpserts
					b.ResourceUpserts[0].State, b.ResourceUpserts[0].Revision = state, v1.Uint64(name)
				})
				if err != nil {
					t.Fatal(err)
				}
				commit(session, batch)
				sessions, batches = append(sessions, session), append(batches, batch)
			}
			earlier := openOwned(t, rt, ownedSource)
			mustSend(t, ctx, earlier, false, ownedVehicle(ownedHomeB, ownedSource, "vehicle.owned"))

			before := acceptedOwned(t, ctx, rt)
			commit(sessions[0], batches[0])
			assertAcceptedOwned(t, ctx, rt, before)
			// Without a stored cursor the entry at the lower position published it,
			// in whichever order the entries are read.
			items := []replayItem{{record: journalRecord{Batch: batches[0], Position: 4}}, {record: journalRecord{Batch: batches[0], Position: 2}}}
			if (*recoveryState)(nil).markRepeated(items); !items[0].record.Repeated || items[1].record.Repeated {
				t.Fatalf("the entries at 4 and 2 are repeated=%t and %t", items[0].record.Repeated, items[1].record.Repeated)
			}
			mustWithdraw(t, ctx, earlier)
			if folded {
				peer := openOwned(t, rt, ownedPeer)
				mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
				for range recoveryTail {
					mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
				}
			}
			payload := rt.recovery.store.Recovery().Payload
			reopened, err := restoredFrom(t, payload, options)
			if err != nil {
				t.Fatal(err)
			}
			hosts := []*Runtime{rt, reopened}
			if !folded {
				// The writer before the last-home index did not mark the retry. A
				// folded publication there leaves no last home.
				former := beforeHomes(t, payload)
				entries, _ := readTail(decodeEnv(former))
				if !slices.ContainsFunc(entries, func(e *tailEntry) bool {
					return e.record.Asset == ownedHomeA && !e.record.Repeated && e.record.Batch.BatchDigest == batches[0].BatchDigest
				}) {
					t.Fatal("the tail does not have the unmarked retry")
				}
				host, err := restoredFrom(t, former, options)
				if err != nil {
					t.Fatal(err)
				}
				// The index it completes is stored, with the retry still in the tail.
				peer := openOwned(t, host, ownedPeer)
				mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
				again, err := restoredFrom(t, host.recovery.store.Recovery().Payload, options)
				if err != nil {
					t.Fatal(err)
				}
				hosts = append(hosts, host, again)
			}
			claim := ownedVehicle(ownedHomeB, ownedCompetitor, "vehicle.owned")
			claim.ResourceUpserts[0].Revision = "3"
			for _, host := range hosts {
				mustSend(t, ctx, openOwned(t, host, ownedCompetitor), folded, claim)
				if got := resourceIn(t, assetSnap(t, host.svc, ownedHomeB), "vehicle.owned"); got.State != v1.ResourceCurrent || got.Revision != "3" {
					t.Fatalf("the vehicle is %s at %s", got.State, got.Revision)
				}
			}
		})
	}
}

// sampledClock runs onSample before each reading of the monotonic clock.
type sampledClock struct {
	*testClock
	onSample func()
}

func (c *sampledClock) Sample() (uint64, error) {
	if c.onSample != nil {
		c.onSample()
	}
	return c.testClock.Sample()
}

// The retained observation of the earlier source can expire at any reading of
// the clock in a direct publication. No publisher changed the home, so that is
// no conflict.
func TestOwnedSuccessorPublishesWhileRetainedObservationExpires(t *testing.T) {
	for reading := 1; reading <= 4; reading++ {
		t.Run("reading "+strconv.Itoa(reading), func(t *testing.T) {
			ctx, clock := context.Background(), &sampledClock{testClock: newTestClock()}
			rt, err := OpenHost(ctx, life.Installation{
				Key: "installation.owned", Bridge: "bridge.owned", StateDir: t.TempDir(), Clock: clock,
			}, successionOptions())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = rt.Close(ctx) })
			if err := rt.Start(ctx); err != nil {
				t.Fatal(err)
			}
			earlier := openOwned(t, rt, ownedSource)
			first := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
			// The host stamps the receipt on its own clock.
			first.FactUpserts[0].Times.ReceiptMonotonic, first.FactUpserts[0].Times.EvaluateMonotonic = v1.MonotonicPoint{}, v1.MonotonicPoint{}
			mustSend(t, ctx, earlier, false, first)
			mustWithdraw(t, ctx, earlier)
			before := ownedHostCapture(t, ctx, rt)
			if len(before.Members[0].Retained) != 1 {
				t.Fatalf("%d retained observations", len(before.Members[0].Retained))
			}
			successor := openOwned(t, rt, ownedSuccessor)
			room := withoutFacts(nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"))
			readings := 0
			clock.onSample = func() {
				if readings++; readings == reading {
					clock.advance(time.Millisecond) // Past the retention of the observation.
				}
			}
			err = successor.Publish(ctx, room)
			clock.onSample = nil
			if err != nil {
				t.Fatalf("publish: %v", err)
			}
			after := ownedHostCapture(t, ctx, rt)
			if got := resourceIn(t, after.Members[0], successorRoom); got.State != v1.ResourceCurrent || got.Revision != "3" {
				t.Fatalf("the room is %s at %s", got.State, got.Revision)
			}
			changes, err := rt.svc.Resume(ctx, before.Cursor, ownedFilter())
			if err != nil || changes.Resync || len(changes.Commits) != 1 {
				t.Fatalf("%d commits, %v", len(changes.Commits), err)
			}
			// The one publication time decides whether the observation is still there.
			expired := after.Members[0].EvaluateMonotonic != before.Members[0].EvaluateMonotonic
			if kept := len(after.Members[0].Retained); expired != (kept == 0) || reading <= 2 && !expired {
				t.Fatalf("expired=%t with %d retained observations", expired, kept)
			}
		})
	}
}

func TestOwnedSuccessorsCompete(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openOwnedRuntime(t, state, successionOptions())
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	mustWithdraw(t, ctx, earlier)
	accepted, err := openOwned(t, rt, ownedSuccessor).Stage(ctx, nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"))
	if err != nil {
		t.Fatal(err)
	}
	competitor := openOwned(t, rt, ownedCompetitor)
	refused, err := competitor.Stage(ctx, withExtra(nativeRoom(rt, ownedHomeA, ownedCompetitor, "3", "29515")))
	if err != nil {
		t.Fatal(err)
	}
	if err := accepted.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	before := acceptedOwned(t, ctx, rt)
	if err := refused.Commit(ctx); v1.ErrorIdentifier(err) != v1.RevisionConflict {
		t.Fatalf("the losing proposal: %v", err)
	}
	assertAcceptedOwned(t, ctx, rt, before)
	refuseBoth(t, ctx, rt, competitor, nativeRoom(rt, ownedHomeA, ownedCompetitor, "4", "29515"), v1.DuplicateIdentity)
	rt = reopenOwned(t, rt, state, successionOptions())
	assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
}

func TestOwnedSuccessorAndRecordsOfAnotherSource(t *testing.T) {
	for _, related := range []bool{false, true} {
		name := "inferred fact"
		if related {
			name = "inferred fact and relation"
		}
		t.Run(name, func(t *testing.T) {
			ctx, state := context.Background(), t.TempDir()
			rt := openOwnedRuntime(t, state, successionOptions())
			earlier, peer := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedPeer)
			mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
			input := assetSnap(t, rt.svc, ownedHomeA).Facts[0].Candidates[0]
			derived := nativeRoom(rt, ownedHomeA, ownedPeer, "1", "29115").FactUpserts[0]
			derived.CandidateID, derived.BindingID = "candidate:derived", nil
			derived.Quality.Assertion = v1.AssertionInferred
			derived.Origin = v1.OriginRef{OriginID: "origin:derived", Kind: v1.OriginDerived, Evidence: []v1.EvidenceRef{testEvidence("derived")}}
			derived.Derivation = &v1.Derivation{Algorithm: "algorithm.total", Version: "1.0.0", Evidence: []v1.EvidenceRef{}, Inputs: []v1.DerivationInput{{
				CandidateID: input.CandidateID, CandidateRevision: input.Revision,
				SourcePaths: []v1.SourcePathRef{{BindingID: *input.BindingID, SourceID: ownedSource, SourceEpochID: *input.SourceEpochID, DriverGeneration: *input.DriverGeneration}},
			}}}
			batch := ownedVehicle(ownedHomeA, ownedPeer, "zone.peer")
			batch.ResourceUpserts[0].Kind, batch.ResourceUpserts[0].Anchor.Class = "resource.zone", v1.AnchorFunction
			batch.FactUpserts = []v1.FactCandidate{derived}
			relation := v1.RelationInstance{
				Definition: v1.PackElement(v1.DefinitionRef{Pack: labPack, ID: "thermal.relation.zone_room", Version: "1.0.0"}),
				From:       "zone.peer", To: successorRoom, State: v1.LinkQualified, BasisClass: v1.RelationConfiguration,
				Basis: []v1.EvidenceRef{testEvidence("relation")}, Origin: batch.ResourceUpserts[0].Origin, Revision: "1",
			}
			if related {
				batch.RelationUpserts = []v1.RelationInstance{relation}
			}
			mustSend(t, ctx, peer, false, batch)
			if got := currentCandidates(assetSnap(t, rt.svc, ownedHomeA)); len(got) != 2 {
				t.Fatalf("current candidates = %v", got)
			}
			if related {
				for range 2 {
					before := acceptedOwned(t, ctx, rt)
					earlier = openOwned(t, rt, ownedSource)
					if err := earlier.Withdraw(ctx); v1.ErrorIdentifier(err) != v1.DanglingReference {
						t.Fatalf("withdrawal under a remaining relation: %v", err)
					}
					assertAcceptedOwned(t, ctx, rt, before)
					claim := nativeRoom(rt, ownedHomeA, ownedSuccessor, "2", "29315")
					refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), claim, v1.DuplicateIdentity)
					rt = reopenOwned(t, rt, state, successionOptions())
				}
				earlier = openOwned(t, rt, ownedSource)
				mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer,
					RelationWithdrawals: []v1.RelationKey{{Definition: relation.Definition, From: relation.From, To: relation.To}}})
			}
			mustWithdraw(t, ctx, earlier)
			withdrawn := assetSnap(t, rt.svc, ownedHomeA)
			if got := currentCandidates(withdrawn); len(got) != 0 || resourceIn(t, withdrawn, "zone.peer").State != v1.ResourceCurrent {
				t.Fatalf("after the withdrawal: candidates %v, peer zone %s", got, resourceIn(t, withdrawn, "zone.peer").State)
			}
			mustSend(t, ctx, openOwned(t, rt, ownedSuccessor), related, nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"))
			assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
			if related {
				mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer, RelationUpserts: []v1.RelationInstance{relation}})
			}
		})
	}
}

// useGate moves the accepted state to a store whose writes the test decides.
func useGate(t *testing.T, ctx context.Context, rt *Runtime) *gateStore {
	t.Helper()
	store := &gateStore{MemoryStore: life.NewMemoryStore()}
	registerIDs(t, store.MemoryStore, false)
	if err := store.MemoryStore.CommitRecovery(ctx, rt.recovery.store.Recovery()); err != nil {
		t.Fatal(err)
	}
	rt.recovery.store = store
	rt.recovery.BindReadback(nil)
	return store
}

// restoredFrom is a host with these grants that starts from the payload, after
// what plan does to its recovery.
func restoredFrom(t *testing.T, payload []byte, options HostOptions, plan ...func(*Recovery)) (*Runtime, error) {
	t.Helper()
	store := life.NewMemoryStore()
	registerIDs(t, store, false)
	material := &life.RecoveryMaterial{Payload: payload}
	if err := store.CommitRecovery(context.Background(), material); err != nil {
		t.Fatal(err)
	}
	svc := openService(t, newTestClock())
	rt := &Runtime{svc: svc, recovery: svc.BindRecovery(store), ownedReady: true}
	if err := rt.setHostPublicationGrants(options.HostPublicationGrants); err != nil {
		t.Fatal(err)
	}
	for _, set := range plan {
		set(rt.recovery)
	}
	return rt, rt.recovery.Restore(context.Background(), store.Recovery())
}

func mustCaptureOwned(t *testing.T, rt *Runtime) View {
	t.Helper()
	view, err := rt.svc.CaptureView(context.Background(), ownedFilter())
	if err != nil {
		t.Fatal(err)
	}
	return view
}

// outcomeStore runs onOutcome before the first write that has an accepted entry
// of the successor, however many writes a publication takes.
type outcomeStore struct {
	*gateStore
	onOutcome func()
}

func (s *outcomeStore) CommitRecovery(ctx context.Context, material *life.RecoveryMaterial) error {
	entries, _ := readTail(decodeEnv(material.Payload))
	if s.onOutcome != nil && slices.ContainsFunc(entries, func(e *tailEntry) bool {
		return e.record.Source == ownedSuccessor && e.record.Applied
	}) {
		s.onOutcome()
		s.onOutcome = nil
	}
	return s.gateStore.CommitRecovery(ctx, material)
}

func TestOwnedSuccessorPersistence(t *testing.T) {
	eachPath(t, func(t *testing.T, staged bool) {
		for _, mode := range []string{"refused", "outcome refused", "uncertain, not stored", "uncertain, stored"} {
			t.Run(mode, func(t *testing.T) {
				ctx := context.Background()
				rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
				earlier := openOwned(t, rt, ownedSource)
				mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
				mustWithdraw(t, ctx, earlier)
				successor, before := openOwned(t, rt, ownedSuccessor), acceptedOwned(t, ctx, rt)
				store := useGate(t, ctx, rt)
				room := nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")
				store.persist = mode == "uncertain, stored"
				uncertain := false
				switch mode {
				case "refused":
					store.failOpen = true
				case "outcome refused":
					rt.recovery.store = &outcomeStore{store, func() { store.openFail = 1 }}
				default:
					uncertain = true
					rt.recovery.store = &outcomeStore{store, func() { store.fail = true }}
				}
				if err := send(ctx, successor, staged, room); err == nil || errors.Is(err, ErrOwnedCommitUncertain) != uncertain {
					t.Fatalf("the failed write: %v", err)
				}
				store.failOpen = false
				assertAcceptedOwned(t, ctx, rt, before)
				if err := store.ResolveReadback(ctx); err != nil {
					t.Fatal(err)
				}
				reopened, err := restoredFrom(t, store.Recovery().Payload, successionOptions())
				if err != nil {
					t.Fatal(err)
				}
				if mode == "uncertain, stored" {
					assertServedBy(t, mustCaptureOwned(t, reopened), ownedHomeA, ownedSuccessor, "3")
					competitor := openOwned(t, reopened, ownedCompetitor)
					claim := nativeRoom(rt, ownedHomeA, ownedCompetitor, "4", "29515")
					if err := send(ctx, competitor, staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
						t.Fatalf("a second succession over the recovered one: %v", err)
					}
				} else {
					if got := mustCaptureOwned(t, reopened); !reflect.DeepEqual(got.Members, before.view.Members) {
						t.Fatal("restart recovered a part of the unaccepted restoration")
					}
					mustSend(t, ctx, openOwned(t, reopened, ownedSuccessor), staged, room)
					assertServedBy(t, mustCaptureOwned(t, reopened), ownedHomeA, ownedSuccessor, "3")
				}

				// The running host settles to one decision too.
				rt.recovery.ReadbackResolved()
				if mode != "uncertain, stored" {
					assertAcceptedOwned(t, ctx, rt, before)
					mustSend(t, ctx, successor, staged, room)
				}
				assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
			})
		}
	})
}

// The earlier source's withdrawal releases nothing until its outcome is durable.
func TestOwnedSuccessorWaitsForAnUncertainWithdrawal(t *testing.T) {
	eachPath(t, func(t *testing.T, staged bool) {
		for _, stored := range []bool{false, true} {
			t.Run("stored="+strconv.FormatBool(stored), func(t *testing.T) {
				ctx := context.Background()
				rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
				earlier := openOwned(t, rt, ownedSource)
				mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
				store := useGate(t, ctx, rt)
				store.persist = stored
				rt.recovery.beforeApply = func() { store.fail = true }
				if err := earlier.Withdraw(ctx); err == nil {
					t.Fatal("the uncertain withdrawal reported success")
				}
				rt.recovery.beforeApply = nil
				successor, before := openOwned(t, rt, ownedSuccessor), ownedHostCapture(t, ctx, rt)
				room := nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")
				if err := send(ctx, successor, staged, room); err == nil {
					t.Fatal("the successor published over an uncertain withdrawal")
				}
				assertOwnedView(t, ownedHostCapture(t, ctx, rt), before)
				if err := store.ResolveReadback(ctx); err != nil {
					t.Fatal(err)
				}
				reopened, err := restoredFrom(t, store.Recovery().Payload, successionOptions())
				if err != nil {
					t.Fatal(err)
				}
				err = send(ctx, openOwned(t, reopened, ownedSuccessor), staged, room)
				if stored && err != nil || !stored && v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
					t.Fatalf("after a restart with stored=%t: %v", stored, err)
				}
				rt.recovery.ReadbackResolved()
				mustSend(t, ctx, successor, staged, room)
				assertServedBy(t, ownedHostCapture(t, ctx, rt), ownedHomeA, ownedSuccessor, "3")
			})
		}
	})
}

// A host that could not restore every accepted entry does not know the last
// home or the state of the owner, and admits no successor.
func TestOwnedSuccessorAfterIncompleteRecovery(t *testing.T) {
	ctx := context.Background()
	rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	mustWithdraw(t, ctx, earlier)
	payload := rt.recovery.store.Recovery().Payload
	mustSend(t, ctx, openOwned(t, rt, ownedCompetitor), false, nativeRoom(rt, ownedHomeA, ownedCompetitor, "3", "29515"))
	succeeded := rt.recovery.store.Recovery().Payload
	room := nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")
	publisher := func(source v1.SourceID) life.InstanceID {
		return life.InstanceID(ownedPublisherPrefix + string(source))
	}
	for name, damage := range map[string]func(*diskEnv){
		"unreadable entries": func(env *diskEnv) {
			env.Owners = append(env.Owners, ownerBlob{Instance: publisher(ownedPeer), Records: json.RawMessage(`"unreadable"`)})
		},
		"refused entry of the owner": func(env *diskEnv) {
			at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == publisher(ownedSource) })
			var records []journalRecord
			if err := json.Unmarshal(env.Owners[at].Records, &records); err != nil {
				t.Fatal(err)
			}
			refused := records[len(records)-1]
			refused.Seq, refused.Position = refused.Seq+1, refused.Position+1
			refused.Batch.Sequence = successorRevision(refused.Batch.Sequence)
			env.Owners[at].Records, _ = json.Marshal(append(records, refused))
		},
		"refused restoration of a competitor": func(env *diskEnv) {
			*env = decodeEnv(succeeded)
			at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == publisher(ownedCompetitor) })
			var records []journalRecord
			if err := json.Unmarshal(env.Owners[at].Records, &records); err != nil {
				t.Fatal(err)
			}
			records[0].Batch.BatchDigest = digestOf("another batch")
			env.Owners[at].Records, _ = json.Marshal(records)
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := decodeEnv(payload)
			damage(&env)
			raw, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			damaged, err := restoredFrom(t, raw, successionOptions())
			if err == nil {
				t.Fatal("the damaged entry was restored")
			}
			for _, staged := range []bool{false, true} {
				if err := send(ctx, openOwned(t, damaged, ownedSuccessor), staged, room); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
					t.Fatalf("staged=%t: %v", staged, err)
				}
			}
			if name == "refused entry of the owner" {
				return // The failed owner cannot publish.
			}
			// What the owner publishes now does not tell where the lost entry
			// has the resource.
			again := nativeRoom(rt, ownedHomeA, ownedSource, "3", "29115")
			onBinding(&again, "binding:again")
			owner := openOwned(t, damaged, ownedSource)
			mustSend(t, ctx, owner, false, again)
			mustWithdraw(t, ctx, owner)
			reopened, err := restoredFrom(t, damaged.recovery.store.Recovery().Payload, successionOptions())
			if err == nil {
				t.Fatal("the damaged entry was restored after a reopen")
			}
			for _, host := range []*Runtime{damaged, reopened} {
				if got := resourceIn(t, assetSnap(t, host.svc, ownedHomeA), successorRoom); got.State != v1.ResourceWithdrawn || got.Revision != "4" {
					t.Fatalf("the room is %s at %s", got.State, got.Revision)
				}
				claim := nativeRoom(rt, ownedHomeA, ownedSuccessor, "5", "29315")
				for _, staged := range []bool{false, true} {
					if err := send(ctx, openOwned(t, host, ownedSuccessor), staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
						t.Fatalf("after the owner's second withdrawal, staged=%t: %v", staged, err)
					}
				}
			}
		})
	}
	intact, err := restoredFrom(t, payload, successionOptions())
	if err != nil {
		t.Fatal(err)
	}
	mustSend(t, ctx, openOwned(t, intact, ownedSuccessor), false, room)
}

// The restore takes a publisher with unreadable entries out of the stored state,
// so no snapshot has its resource. The resource still has no new owner, also
// when its only publication is one of those entries, and when it was never
// current.
func TestOwnedSuccessorAfterUnreadableOwner(t *testing.T) {
	options := successionOptions()
	options.HostPublicationGrants[2].Assets = []v1.AssetID{ownedHomeB} // The competitor claims it in another home.
	run := func(t *testing.T, state string, folded bool, damage string) {
		ctx := context.Background()
		rt := openOwnedRuntime(t, t.TempDir(), options)
		owner := openOwned(t, rt, ownedSource)
		room := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
		if state == "first published as withdrawn" {
			room = withoutFacts(room)
			room.ResourceUpserts[0].State, room.IdentityLinkUpserts = v1.ResourceWithdrawn, nil
		}
		mustSend(t, ctx, owner, false, room)
		switch state {
		case "withdrawn":
			mustWithdraw(t, ctx, owner)
			owner = openOwned(t, rt, ownedSource)
		case "first published as withdrawn":
			// The readable state reserves it too, and names no last home.
			refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), nativeRoom(rt, ownedHomeA, ownedSuccessor, "2", "29315"), v1.DuplicateIdentity)
			if home := rt.recovery.lastHome(successorRoom); home.Asset != "" || home.Publisher != "" {
				t.Fatalf("a resource that was never current has the last home %+v", home)
			}
		}
		if folded {
			// Later entries of the owner in its other home fold the room.
			mustSend(t, ctx, owner, false, ownedVehicle(ownedHomeB, ownedSource, "vehicle.owner"))
			for range recoveryTail {
				mustSend(t, ctx, owner, false, v1.PublicationBatch{AssetID: ownedHomeB, SourceID: ownedSource})
			}
		}
		env := decodeEnv(rt.recovery.store.Recovery().Payload)
		publisher := life.InstanceID(ownedPublisherPrefix + string(ownedSource))
		if len(env.Owners) != 1 || env.Owners[0].Instance != publisher || env.State == nil || env.State.Homes[successorRoom].Holders[ownedHomeA].Publisher != publisher {
			t.Fatal("the stored state does not name the only publisher of the room")
		}
		entries, _ := readTail(env)
		if inTail := slices.ContainsFunc(entries, func(e *tailEntry) bool { return len(e.record.Batch.ResourceUpserts) != 0 }); inTail == folded {
			t.Fatalf("a publication of a resource in the tail: %t", inTail)
		}
		env.Owners[0].Records = json.RawMessage(damage)
		raw, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		damaged, err := restoredFrom(t, raw, options)
		if err == nil {
			t.Fatal("the damaged entries were restored")
		}
		refused := func(host *Runtime) {
			t.Helper()
			for source, home := range map[v1.SourceID]v1.AssetID{ownedSuccessor: ownedHomeA, ownedCompetitor: ownedHomeB} {
				claim := nativeRoom(rt, home, source, "1", "29315")
				for _, staged := range []bool{false, true} {
					if err := send(ctx, openOwned(t, host, source), staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
						t.Fatalf("%s claimed the room in %s, staged=%t: %v", source, home, staged, err)
					}
				}
			}
		}
		refused(damaged)
		// Another source still publishes its own subject, and the refusal
		// survives what it stores.
		peer := openOwned(t, damaged, ownedPeer)
		mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
		for range recoveryTail {
			mustSend(t, ctx, peer, true, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
		}
		refused(damaged)
		reopened, err := restoredFrom(t, damaged.recovery.store.Recovery().Payload, options)
		if err == nil {
			t.Fatal("the damaged entries were restored after a reopen")
		}
		refused(reopened)
	}
	for _, state := range []string{"current", "withdrawn", "first published as withdrawn"} {
		for _, folded := range []bool{false, true} {
			for _, damage := range []string{`"unreadable"`, `null`, `[null]`} {
				t.Run(state+" folded="+strconv.FormatBool(folded)+" "+damage, func(t *testing.T) { run(t, state, folded, damage) })
			}
		}
	}
}

// The stored state has the room from the earlier source and from its successor.
// When the later entries of the successor cannot be read, what it published
// leaves, and the earlier source, which withdrew the room, does not keep it
// current. That includes a relation and an absence statement that both sources
// published under one key, and the resources they name. The anchor of the room is
// free then: a room of the peer on it stays accepted, also once its entry has
// left the tail.
func TestOwnedSuccessorUnreadableAfterFoldedRestoration(t *testing.T) {
	run := func(observed, related bool) {
		t.Run("observed by the earlier source="+strconv.FormatBool(observed)+" related="+strconv.FormatBool(related), func(t *testing.T) {
			ctx, options := context.Background(), successionOptions()
			rt := openOwnedRuntime(t, t.TempDir(), options)
			earlier := openOwned(t, rt, ownedSource)
			room := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
			if !observed {
				room = withoutFacts(room)
			}
			peerZone := zoneOf(ownedPeer, "zone.peer", "room.peer", "1")
			if related {
				room = withZones(room, zoneOf(ownedSource, "zone.shared", successorRoom, "1"))
				peerZone = withResources(peerZone, namedRoom("room.peer"))
				mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, peerZone)
			}
			mustSend(t, ctx, earlier, false, withExtra(room))
			mustWithdraw(t, ctx, earlier)
			// Another home has a room of its own on an equal anchor.
			mustSend(t, ctx, openOwned(t, rt, ownedSource), false, roomOnSharedAnchor(rt, ownedHomeB, ownedSource, "room.elsewhere"))
			elsewhere := assetSnap(t, rt.svc, ownedHomeB)
			successor := openOwned(t, rt, ownedSuccessor)
			restoration := nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315")
			if related {
				restoration = withZones(restoration, zoneOf(ownedSuccessor, "zone.shared", successorRoom, "3"))
			}
			mustSend(t, ctx, successor, false, restoration)
			for range recoveryTail {
				mustSend(t, ctx, successor, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSuccessor})
			}
			payload := rt.recovery.store.Recovery().Payload
			env := decodeEnv(payload)
			entries, _ := readTail(env)
			if len(env.Owners) != 1 || env.Owners[0].Instance != life.InstanceID(ownedPublisherPrefix+string(ownedSuccessor)) ||
				slices.ContainsFunc(entries, func(e *tailEntry) bool { return len(e.record.Batch.ResourceUpserts) != 0 }) {
				t.Fatal("the tail has more than the later entries of the successor")
			}
			intact, err := restoredFrom(t, payload, options)
			if err != nil {
				t.Fatal(err)
			}
			assertServedBy(t, mustCaptureOwned(t, intact), ownedHomeA, ownedSuccessor, "3")
			if related {
				member := assetSnap(t, intact.svc, ownedHomeA)
				if len(member.Relations) != 2 || len(member.RelationAbsences) != 2 || resourceIn(t, member, "zone.shared").State != v1.ResourceCurrent {
					t.Fatalf("the readable state has relations %+v and absences %+v", member.Relations, member.RelationAbsences)
				}
			}

			replacement := roomOnSharedAnchor(rt, ownedHomeA, ownedPeer, "room.replacement")
			for _, staged := range []bool{false, true} {
				if err := send(ctx, openOwned(t, intact, ownedPeer), staged, replacement); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
					t.Fatalf("the peer took the anchor of the current room, staged=%t: %v", staged, err)
				}
			}
			assertServedBy(t, mustCaptureOwned(t, intact), ownedHomeA, ownedSuccessor, "3")

			env.Owners[0].Records = json.RawMessage(`"unreadable"`)
			raw, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			damaged, err := restoredFrom(t, raw, options)
			if err == nil {
				t.Fatal("the damaged entries were restored")
			}
			check := func(host *Runtime) {
				t.Helper()
				member := assetSnap(t, host.svc, ownedHomeA)
				if got := resourceIn(t, member, successorRoom); got.State != v1.ResourceWithdrawn || got.Revision != "4" {
					t.Fatalf("the room of the unreadable successor is %s at %s", got.State, got.Revision)
				}
				if related {
					for _, id := range []v1.ResourceID{"zone.shared", "zone.shared.empty"} {
						if got := resourceIn(t, member, id); got.State != v1.ResourceWithdrawn || got.Revision != "4" {
							t.Fatalf("%s of the unreadable successor is %s at %s", id, got.State, got.Revision)
						}
					}
					if !reflect.DeepEqual(member.Relations, peerZone.RelationUpserts) || !reflect.DeepEqual(member.RelationAbsences, peerZone.AbsenceUpserts) {
						t.Fatalf("relations %+v and absences %+v, want those of the peer", member.Relations, member.RelationAbsences)
					}
					for _, want := range peerZone.ResourceUpserts {
						if got := resourceIn(t, member, want.ResourceID); !reflect.DeepEqual(got, want) {
							t.Fatalf("the peer's %s is %+v", want.ResourceID, got)
						}
					}
				}
				if slices.ContainsFunc(member.Sources, func(d v1.SourceDescriptor) bool { return d.SourceID == ownedSuccessor }) {
					t.Fatal("the unreadable successor is still a source")
				}
				if kept := len(member.Retained); observed != (kept == 1) {
					t.Fatalf("%d retained observations of the earlier source", kept)
				}
				if got := currentCandidates(member); len(got) != 0 {
					t.Fatalf("current observations %v", got)
				}
				if got := resourceIn(t, member, "vehicle.extra"); got.State != v1.ResourceWithdrawn || got.Revision != "2" {
					t.Fatalf("the other resource of the earlier source is %s at %s", got.State, got.Revision)
				}
				// What the lost entries did with the room is unknown.
				for _, source := range []v1.SourceID{ownedSource, ownedCompetitor} {
					claim := withoutFacts(nativeRoom(rt, ownedHomeA, source, "5", "29515"))
					onBinding(&claim, v1.NativeBindingID("binding:claim:"+string(source)))
					for _, staged := range []bool{false, true} {
						if err := send(ctx, openOwned(t, host, source), staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
							t.Fatalf("%s claimed the room, staged=%t: %v", source, staged, err)
						}
					}
				}
				if !reflect.DeepEqual(assetSnap(t, host.svc, ownedHomeA), member) {
					t.Fatal("a refused claim changed the home")
				}
				if !reflect.DeepEqual(assetSnap(t, host.svc, ownedHomeB), elsewhere) {
					t.Fatal("the other home changed")
				}
			}
			checkReplaced := func(host *Runtime) {
				t.Helper()
				check(host)
				member := assetSnap(t, host.svc, ownedHomeA)
				for id, revision := range map[v1.ResourceID]v1.Uint64{"room.replacement": "1", "vehicle.peer": "1"} {
					if got := resourceIn(t, member, id); got.State != v1.ResourceCurrent || got.Revision != revision {
						t.Fatalf("the peer's %s is %s at %s", id, got.State, got.Revision)
					}
				}
				// The anchor has a holder again.
				third := roomOnSharedAnchor(rt, ownedHomeA, ownedCompetitor, "room.third")
				for _, staged := range []bool{false, true} {
					if err := send(ctx, openOwned(t, host, ownedCompetitor), staged, third); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
						t.Fatalf("a second room on the anchor, staged=%t: %v", staged, err)
					}
				}
				if !reflect.DeepEqual(assetSnap(t, host.svc, ownedHomeA), member) {
					t.Fatal("a refused room changed the home")
				}
			}
			check(damaged)
			// Another source goes on, also from what it stores after the damage.
			peer := openOwned(t, damaged, ownedPeer)
			mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
			mustSend(t, ctx, peer, false, replacement)
			checkReplaced(damaged)
			checkReplaced(mustFail(t, damaged.recovery.store.Recovery().Payload, options)) // The replacement is in the tail.
			host := damaged
			for range 2 {
				peer = openOwned(t, host, ownedPeer)
				for range recoveryTail {
					mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
				}
				payload := host.recovery.store.Recovery().Payload
				entries, _ := readTail(decodeEnv(payload))
				if slices.ContainsFunc(entries, func(e *tailEntry) bool { return len(e.record.Batch.ResourceUpserts) != 0 }) {
					t.Fatal("the replacement is still in the tail")
				}
				checkReplaced(host)
				host = mustFail(t, payload, options)
				checkReplaced(host)
			}
		})
	}
	for _, observed := range []bool{false, true} {
		run(observed, false)
		run(observed, true)
	}
}

// roomOnSharedAnchor is another room on the anchor of the shared one, without an
// observation.
func roomOnSharedAnchor(rt *Runtime, asset v1.AssetID, source v1.SourceID, id v1.ResourceID) v1.PublicationBatch {
	batch := withoutFacts(nativeRoom(rt, asset, source, "1", "29415"))
	batch.ResourceUpserts[0].ResourceID, batch.IdentityLinkUpserts[0].Resource = id, &id
	return batch
}

// zoneOf is a zone with a configured relation to the room, and a zone that is
// stated to have none.
func zoneOf(source v1.SourceID, zone, room v1.ResourceID, revision v1.Uint64) v1.PublicationBatch {
	batch := ownedVehicle(ownedHomeA, source, string(zone))
	batch.ResourceUpserts = append(batch.ResourceUpserts, ownedVehicle(ownedHomeA, source, string(zone)+".empty").ResourceUpserts...)
	for i := range batch.ResourceUpserts {
		resource := &batch.ResourceUpserts[i]
		resource.Kind, resource.Anchor.Class, resource.Revision = "resource.zone", v1.AnchorFunction, revision
	}
	definition := v1.PackElement(v1.DefinitionRef{Pack: labPack, ID: "thermal.relation.zone_room", Version: "1.0.0"})
	origin, basis := batch.ResourceUpserts[0].Origin, []v1.EvidenceRef{testEvidence("relation")}
	batch.RelationUpserts = []v1.RelationInstance{{Definition: definition, From: zone, To: room,
		State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1"}}
	batch.AbsenceUpserts = []v1.RelationAbsence{{Definition: definition, Resource: zone + ".empty", Side: v1.AbsenceFrom,
		State: v1.LinkQualified, BasisClass: v1.RelationConfiguration, Basis: basis, Origin: origin, Revision: "1"}}
	return batch
}

// withZones adds the records of zones to the batch.
func withZones(batch, zones v1.PublicationBatch) v1.PublicationBatch {
	batch.RelationUpserts, batch.AbsenceUpserts = zones.RelationUpserts, zones.AbsenceUpserts
	return withResources(batch, zones.ResourceUpserts...)
}

// withResources adds the resources to the batch in canonical order.
func withResources(batch v1.PublicationBatch, resources ...v1.Resource) v1.PublicationBatch {
	batch.ResourceUpserts = append(batch.ResourceUpserts, resources...)
	slices.SortFunc(batch.ResourceUpserts, func(a, b v1.Resource) int { return cmp.Compare(a.ResourceID, b.ResourceID) })
	return batch
}

// namedRoom is a room on an operator slot.
func namedRoom(id v1.ResourceID) v1.Resource {
	room := ownedVehicle(ownedHomeA, ownedPeer, string(id)).ResourceUpserts[0]
	room.Kind, room.Anchor.Class = "resource.room", v1.AnchorFunction
	return room
}

// Two sources published one relation key in turn, between resources that the
// earlier source has current all along. When the later entries of the second one
// cannot be read, the relation leaves only if the second one was the last to
// publish it.
func TestOwnedRelationOfUnreadableSourceFollowsItsLastPublisher(t *testing.T) {
	for _, returned := range []bool{false, true} {
		t.Run("taken back by the earlier source="+strconv.FormatBool(returned), func(t *testing.T) {
			ctx, options := context.Background(), successionOptions()
			rt := openOwnedRuntime(t, t.TempDir(), options)
			earlier, second := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedSuccessor)
			first, other := zoneOf(ownedSource, "zone.shared", successorRoom, "1"), zoneOf(ownedSource, "zone.other", "room.other", "1")
			mustSend(t, ctx, earlier, false, withResources(first, namedRoom(successorRoom)), withResources(other, namedRoom("room.other")))
			relation := first.RelationUpserts[0]
			move := func(from, to *OwnedPublication) {
				t.Helper()
				mustSend(t, ctx, from, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: from.source,
					RelationWithdrawals: []v1.RelationKey{{Definition: relation.Definition, From: relation.From, To: relation.To}}})
				mustSend(t, ctx, to, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: to.source,
					SourceUpserts:   []v1.SourceDescriptor{descriptorOf(SessionSpec{Source: to.source}, "owned")},
					RelationUpserts: []v1.RelationInstance{relation}})
			}
			move(earlier, second)
			want := other.RelationUpserts
			if returned {
				move(second, earlier)
				want = assetSnap(t, rt.svc, ownedHomeA).Relations
			}
			for range recoveryTail {
				mustSend(t, ctx, second, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSuccessor})
			}
			before := assetSnap(t, rt.svc, ownedHomeA)
			if len(before.Relations) != 2 {
				t.Fatalf("relations %+v", before.Relations)
			}
			env := decodeEnv(rt.recovery.store.Recovery().Payload)
			if len(env.Owners) != 1 || env.Owners[0].Instance != life.InstanceID(ownedPublisherPrefix+string(ownedSuccessor)) {
				t.Fatal("the tail has more than the later entries of the second source")
			}
			env.Owners[0].Records = json.RawMessage(`"unreadable"`)
			raw, err := json.Marshal(env)
			if err != nil {
				t.Fatal(err)
			}
			damaged, err := restoredFrom(t, raw, options)
			if err == nil {
				t.Fatal("the damaged entries were restored")
			}
			after := assetSnap(t, damaged.svc, ownedHomeA)
			if !reflect.DeepEqual(after.Relations, want) {
				t.Fatalf("relations %+v, want %+v", after.Relations, want)
			}
			if !reflect.DeepEqual(after.Resources, before.Resources) || !reflect.DeepEqual(after.RelationAbsences, before.RelationAbsences) {
				t.Fatalf("the records of the earlier source changed: %+v %+v", after.Resources, after.RelationAbsences)
			}
		})
	}
}

// One successor restored the room, and another one the zones and the relation
// that names the room. When the later entries of both cannot be read, the
// relation of the one does not keep the room of the other current.
func TestOwnedSuccessorsUnreadableTogether(t *testing.T) {
	ctx, options := context.Background(), successionOptions()
	rt := openOwnedRuntime(t, t.TempDir(), options)
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, withZones(withoutFacts(nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")),
		zoneOf(ownedSource, "zone.shared", successorRoom, "1")))
	mustWithdraw(t, ctx, earlier)
	ofRoom, ofZones := openOwned(t, rt, ownedCompetitor), openOwned(t, rt, ownedSuccessor)
	mustSend(t, ctx, ofRoom, false, nativeRoom(rt, ownedHomeA, ownedCompetitor, "3", "29515"))
	mustSend(t, ctx, ofZones, false, zoneOf(ownedSuccessor, "zone.shared", successorRoom, "3"))
	for range recoveryTail {
		mustSend(t, ctx, ofRoom, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedCompetitor})
		mustSend(t, ctx, ofZones, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSuccessor})
	}
	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	if len(env.Owners) != 2 {
		t.Fatalf("the tail has the entries of %d sources", len(env.Owners))
	}
	for i := range env.Owners {
		env.Owners[i].Records = json.RawMessage(`"unreadable"`)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	damaged, err := restoredFrom(t, raw, options)
	if err == nil {
		t.Fatal("the damaged entries were restored")
	}
	member := assetSnap(t, damaged.svc, ownedHomeA)
	if len(member.Relations)+len(member.RelationAbsences) != 0 {
		t.Fatalf("relations %+v and absences %+v", member.Relations, member.RelationAbsences)
	}
	for _, id := range []v1.ResourceID{successorRoom, "zone.shared", "zone.shared.empty"} {
		if got := resourceIn(t, member, id); got.State != v1.ResourceWithdrawn || got.Revision != "4" {
			t.Fatalf("%s is %s at %s", id, got.State, got.Revision)
		}
	}
}

// The unreadable owner still holds the resource in its home after another source
// made it current, and withdrew it, in a second home.
func TestOwnedSuccessorAfterUnreadableEarlierHolder(t *testing.T) {
	ctx := context.Background()
	options := successionOptions()
	options.HostPublicationGrants[2].Assets = []v1.AssetID{ownedHomeB}
	rt := openOwnedRuntime(t, t.TempDir(), options)
	owner, mover := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedCompetitor)
	mustSend(t, ctx, owner, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	mustWithdraw(t, ctx, owner)
	mustSend(t, ctx, mover, false, nativeRoom(rt, ownedHomeB, ownedCompetitor, "1", "29515"))
	mustWithdraw(t, ctx, mover)
	refuseBoth(t, ctx, rt, openOwned(t, rt, ownedSuccessor), nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"), v1.DuplicateIdentity)

	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	publisher := life.InstanceID(ownedPublisherPrefix + string(ownedSource))
	at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == publisher })
	if at < 0 {
		t.Fatal("the stored state has no entries of the owner")
	}
	env.Owners[at].Records = json.RawMessage(`"unreadable"`)
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	damaged, err := restoredFrom(t, raw, options)
	if err == nil {
		t.Fatal("the damaged entries were restored")
	}
	claim := nativeRoom(rt, ownedHomeA, ownedSuccessor, "1", "29315")
	for _, staged := range []bool{false, true} {
		if err := send(ctx, openOwned(t, damaged, ownedSuccessor), staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
			t.Fatalf("staged=%t: %v", staged, err)
		}
	}
}

// The kernel's replacement of an epoch by the same source changes no resource.
func TestKernelEpochReplacementKeepsResources(t *testing.T) {
	ctx := context.Background()
	rt := openOwnedRuntime(t, t.TempDir(), successionOptions())
	owner := openOwned(t, rt, ownedSource)
	first := withExtra(nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	mustSend(t, ctx, owner, false, first)
	mustSend(t, ctx, owner, false, departingRoom(first))
	session, before := owner.session(ownedHomeA)
	kernel, err := rt.svc.kernels[ownedHomeA].Fork()
	if err != nil {
		t.Fatal(err)
	}
	spec := session.spec
	old := spec.Epoch
	spec.Epoch = "epoch:replacement"
	batch := blankBatch(spec, 1, before.Revisions.Semantic, rt.svc.wall())
	batch.SourceRetirements = []v1.SourceEpochID{old}
	batch.SourceUpserts = []v1.SourceDescriptor{descriptorOf(spec, "owned")}
	if batch.BatchDigest, err = batch.ComputedDigest(); err != nil {
		t.Fatal(err)
	}
	mono, err := rt.svc.liveMono()
	if err != nil {
		t.Fatal(err)
	}
	after, _, err := kernel.Apply(batch, mono)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Resources) != 2 || !reflect.DeepEqual(after.Resources, before.Resources) {
		t.Fatalf("the replacement changed the resources: %+v", after.Resources)
	}
}

// damagedPayload is the stored state of the host after damage.
func damagedPayload(t *testing.T, rt *Runtime, damage func(*diskEnv)) []byte {
	t.Helper()
	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	damage(&env)
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// unreadable damages the entries of the source.
func unreadable(t *testing.T, source v1.SourceID) func(*diskEnv) {
	return func(env *diskEnv) {
		t.Helper()
		at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool {
			return o.Instance == life.InstanceID(ownedPublisherPrefix+string(source))
		})
		if at < 0 {
			t.Fatalf("the tail has no entry of %s", source)
		}
		env.Owners[at].Records = json.RawMessage(`"unreadable"`)
	}
}

// mustFail restores a host whose stored state has a damaged entry.
func mustFail(t *testing.T, payload []byte, options HostOptions) *Runtime {
	t.Helper()
	rt, err := restoredFrom(t, payload, options)
	if err == nil {
		t.Fatal("the damaged entries were restored")
	}
	return rt
}

// inMemory is a host without earlier state, on a store in memory.
func inMemory(t *testing.T, options HostOptions) *Runtime {
	t.Helper()
	rt, err := restoredFrom(t, []byte(`{}`), options)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// The source and the resources of an unreadable successor have identifiers of
// the full length. What it published leaves, and the peer in the same home keeps
// its records and goes on.
func TestOwnedUnreadableSuccessorWithLongestIdentifiers(t *testing.T) {
	ctx, options := context.Background(), successionOptions()
	long := func(prefix string) string { return prefix + strings.Repeat("x", 256-len(prefix)) }
	successor, room := v1.SourceID(long("source:")), v1.ResourceID(long("room."))
	options.HostPublicationGrants[1].Source = successor
	rt := openOwnedRuntime(t, t.TempDir(), options)
	peerZone := withResources(zoneOf(ownedPeer, "zone.peer", "room.peer", "1"), namedRoom("room.peer"))
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, peerZone)

	subject := func(source v1.SourceID, revision v1.Uint64) v1.PublicationBatch {
		shared := namedRoom("room.shared")
		shared.ResourceID, shared.Revision = room, revision
		return withResources(zoneOf(source, "zone.shared", room, revision), shared)
	}
	earlier := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, earlier, false, subject(ownedSource, "1"))
	mustWithdraw(t, ctx, earlier)
	p := openOwned(t, rt, successor)
	mustSend(t, ctx, p, false, subject(successor, "3"))
	for range recoveryTail {
		mustSend(t, ctx, p, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: successor})
	}

	damaged := mustFail(t, damagedPayload(t, rt, unreadable(t, successor)), options)
	check := func(host *Runtime) {
		t.Helper()
		member := assetSnap(t, host.svc, ownedHomeA)
		for _, id := range []v1.ResourceID{room, "zone.shared", "zone.shared.empty"} {
			if got := resourceIn(t, member, id); got.State != v1.ResourceWithdrawn || got.Revision != "4" {
				t.Fatalf("%.20s of the unreadable successor is %s at %s", id, got.State, got.Revision)
			}
		}
		if !reflect.DeepEqual(member.Relations, peerZone.RelationUpserts) || !reflect.DeepEqual(member.RelationAbsences, peerZone.AbsenceUpserts) {
			t.Fatalf("relations %+v and absences %+v, want those of the peer", member.Relations, member.RelationAbsences)
		}
		for _, want := range peerZone.ResourceUpserts {
			if got := resourceIn(t, member, want.ResourceID); !reflect.DeepEqual(got, want) {
				t.Fatalf("the peer's %s is %+v", want.ResourceID, got)
			}
		}
	}
	check(damaged)
	mustSend(t, ctx, openOwned(t, damaged, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
	check(damaged)
	check(mustFail(t, damaged.recovery.store.Recovery().Payload, options))
}

// The stored state is from before it had the last homes. The assets still tell
// who holds a resource, also when its owner's later entries cannot be read, and
// that a home retired one.
func TestOwnedReservationWithoutStoredHomes(t *testing.T) {
	options := successionOptions()
	options.HostPublicationGrants[2].Assets = []v1.AssetID{ownedHomeB}
	run := func(t *testing.T, withdrawn, shared bool) {
		ctx := context.Background()
		rt := inMemory(t, options)
		owner := openOwned(t, rt, ownedSource)
		if shared {
			mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
		}
		mustSend(t, ctx, owner, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
		if withdrawn {
			mustWithdraw(t, ctx, owner)
			owner = openOwned(t, rt, ownedSource)
		}
		mustSend(t, ctx, owner, false, ownedVehicle(ownedHomeB, ownedSource, "vehicle.owner"))
		for range recoveryTail {
			mustSend(t, ctx, owner, false, v1.PublicationBatch{AssetID: ownedHomeB, SourceID: ownedSource})
		}
		damaged := mustFail(t, damagedPayload(t, rt, func(env *diskEnv) {
			env.State.Homes = nil
			unreadable(t, ownedSource)(env)
		}), options)
		refused := func(host *Runtime) {
			t.Helper()
			for source, home := range map[v1.SourceID]v1.AssetID{ownedSuccessor: ownedHomeA, ownedCompetitor: ownedHomeB} {
				before := mustCaptureOwned(t, host)
				for _, staged := range []bool{false, true} {
					if err := send(ctx, openOwned(t, host, source), staged, nativeRoom(rt, home, source, "1", "29315")); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
						t.Fatalf("%s claimed the room in %s, staged=%t: %v", source, home, staged, err)
					}
				}
				if got := mustCaptureOwned(t, host); !reflect.DeepEqual(got.Members, before.Members) {
					t.Fatal("a refused claim changed the host")
				}
			}
		}
		refused(damaged)
		// The peer goes on, and what it stores keeps the reservation.
		peer := openOwned(t, damaged, ownedPeer)
		mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.new"))
		stored := decodeEnv(damaged.recovery.store.Recovery().Payload).State.Homes[successorRoom]
		if stored.Holders[ownedHomeA].Publisher != life.InstanceID(ownedPublisherPrefix+string(ownedSource)) || stored.Asset != "" {
			t.Fatalf("the stored home of the room is %+v", stored)
		}
		for range recoveryTail {
			mustSend(t, ctx, peer, true, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
		}
		refused(damaged)
		reopened := mustFail(t, damaged.recovery.store.Recovery().Payload, options)
		refused(reopened)
		if got := resourceIn(t, assetSnap(t, reopened.svc, ownedHomeA), "vehicle.new"); got.State != v1.ResourceCurrent {
			t.Fatalf("the peer's vehicle is %s", got.State)
		}
	}
	for _, withdrawn := range []bool{false, true} {
		for _, shared := range []bool{false, true} {
			t.Run("withdrawn="+strconv.FormatBool(withdrawn)+" shared home="+strconv.FormatBool(shared), func(t *testing.T) { run(t, withdrawn, shared) })
		}
	}
}

// The driver retired the resource and has moved to another asset, so its state
// leaves the home. A state without last homes still has the retirement then, and
// what the host stores next keeps it.
func TestOwnedRetirementOfMovedDriverWithoutStoredHomes(t *testing.T) {
	ctx, options := context.Background(), driverSuccessionOptions()
	rt, ref := openOwnedDriver(t, t.TempDir(), options, ownedHomeA)
	mustPublishAsDriver(t, ctx, rt, ref, v1.ResourceCurrent, "1")
	mustPublishAsDriver(t, ctx, rt, ref, v1.ResourceRetired, "2")
	peer := openOwned(t, rt, ownedPeer)
	mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
	for range recoveryTail {
		mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
	}
	payload := damagedPayload(t, rt, func(env *diskEnv) {
		entries, _ := readTail(*env)
		if slices.ContainsFunc(entries, func(e *tailEntry) bool { return len(e.record.Batch.ResourceUpserts) != 0 }) {
			t.Fatal("a publication of a resource is still in the tail")
		}
		env.State.Homes = nil
	})
	moved := func(r *Recovery) { r.assets = map[life.InstanceID]v1.AssetID{ref.ID(): "asset:driver-moved"} }
	for _, stored := range []bool{false, true} {
		host, err := restoredFrom(t, payload, options, moved)
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(assetSnap(t, host.svc, ownedHomeA).Resources, func(r v1.Resource) bool { return r.ResourceID == "vehicle.owned" }) {
			t.Fatal("the driver's resource stayed in the home it left")
		}
		for _, staged := range []bool{false, true} {
			if err := send(ctx, openOwned(t, host, ownedSuccessor), staged, ownedVehicle(ownedHomeB, ownedSuccessor, "vehicle.owned")); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
				t.Fatalf("a claim of the retired resource, stored=%t staged=%t: %v", stored, staged, err)
			}
		}
		mustSend(t, ctx, openOwned(t, host, ownedPeer), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
		payload = host.recovery.store.Recovery().Payload
	}
}

// A tail entry of the peer names records of the healthy owner, and the restore
// refuses it. It changes nothing for the owner, neither in this run nor once the
// entry has left the tail.
func TestOwnedRefusedEntryLeavesRecordsOfAnotherSource(t *testing.T) {
	for _, state := range []v1.ResourceState{v1.ResourceRetired, v1.ResourceCurrent} {
		for _, sealed := range []bool{false, true} {
			t.Run(string(state)+" own digest="+strconv.FormatBool(sealed), func(t *testing.T) {
				ctx, options := context.Background(), successionOptions()
				options.HostPublicationGrants[3].Assets = []v1.AssetID{ownedHomeA, ownedHomeB}
				rt := inMemory(t, options)
				zone := withResources(zoneOf(ownedSource, "zone.shared", successorRoom, "1"), namedRoom(successorRoom))
				mustSend(t, ctx, openOwned(t, rt, ownedSource), false, zone)
				peer := openOwned(t, rt, ownedPeer)
				mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeB, ownedPeer, "vehicle.peer"))
				mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeB, SourceID: ownedPeer})

				payload := damagedPayload(t, rt, func(env *diskEnv) {
					at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == life.InstanceID(ownedPublisherPrefix+string(ownedPeer)) })
					var records []journalRecord
					if err := json.Unmarshal(env.Owners[at].Records, &records); err != nil {
						t.Fatal(err)
					}
					last := &records[len(records)-1]
					named := namedRoom(successorRoom)
					named.State, named.Revision = state, "2"
					last.Batch.ResourceUpserts = []v1.Resource{named}
					if sealed {
						last.Batch.ExpectedSemanticRevision = successorRevision(last.Batch.ExpectedSemanticRevision)
						digest, err := last.Batch.ComputedDigest()
						if err != nil {
							t.Fatal(err)
						}
						last.Batch.BatchDigest = digest
					}
					env.Owners[at].Records, _ = json.Marshal(records)
				})
				host := mustFail(t, payload, options)
				intact := rt.recovery.recordedHome(successorRoom)
				update := func(revision v1.Uint64) {
					t.Helper()
					if got := host.recovery.recordedHome(successorRoom); got.Retired || !reflect.DeepEqual(got.Holders, intact.Holders) {
						t.Fatalf("the refused entry left the home %+v, want %+v", got, intact)
					}
					room := namedRoom(successorRoom)
					room.Revision, room.Origin.Evidence = revision, []v1.EvidenceRef{testEvidence("revision " + string(revision))}
					mustSend(t, ctx, openOwned(t, host, ownedSource), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource, ResourceUpserts: []v1.Resource{room}})
					intact = host.recovery.recordedHome(successorRoom)
					member := assetSnap(t, host.svc, ownedHomeA)
					if got := resourceIn(t, member, successorRoom); got.State != v1.ResourceCurrent || got.Revision != revision {
						t.Fatalf("the owner's room is %s at %s", got.State, got.Revision)
					}
					if !reflect.DeepEqual(member.Relations, zone.RelationUpserts) || !reflect.DeepEqual(member.RelationAbsences, zone.AbsenceUpserts) {
						t.Fatalf("relations %+v and absences %+v", member.Relations, member.RelationAbsences)
					}
				}
				update("2")
				for range recoveryTail {
					mustSend(t, ctx, openOwned(t, host, ownedSource), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource})
				}
				entries, _ := readTail(decodeEnv(host.recovery.store.Recovery().Payload))
				if slices.ContainsFunc(entries, func(e *tailEntry) bool { return e.record.Source == ownedPeer }) {
					t.Fatal("the refused entry is still in the tail")
				}
				host = mustFail(t, host.recovery.store.Recovery().Payload, options)
				update("3")
			})
		}
	}
}

// beforeHomes is the payload as the writer before the last-home index stored it:
// without the index, without the mark of a retry, and without a state as long as
// no entry was folded.
func beforeHomes(t *testing.T, payload []byte) []byte {
	t.Helper()
	env := decodeEnv(payload)
	if env.State != nil {
		if env.State.Homes = nil; env.State.Position == 0 && len(env.State.Assets) == 0 {
			env.State = nil
		}
	}
	for i := range env.Owners {
		var records []map[string]json.RawMessage
		if err := json.Unmarshal(env.Owners[i].Records, &records); err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			delete(record, "repeated")
		}
		env.Owners[i].Records, _ = json.Marshal(records)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// damagedRecord changes the first stored entry of the source, so that this host
// cannot decode it.
func damagedRecord(t *testing.T, payload []byte, source v1.SourceID, damage func(record map[string]json.RawMessage)) []byte {
	t.Helper()
	env := decodeEnv(payload)
	for i := range env.Owners {
		if env.Owners[i].Instance != life.InstanceID(ownedPublisherPrefix+string(source)) {
			continue
		}
		var records []map[string]json.RawMessage
		if err := json.Unmarshal(env.Owners[i].Records, &records); err != nil {
			t.Fatal(err)
		}
		damage(records[0])
		env.Owners[i].Records, _ = json.Marshal(records)
		if json.Unmarshal(env.Owners[i].Records, new([]journalRecord)) == nil {
			t.Fatal("the damaged entries still decode")
		}
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The only record of the room is an entry that cannot be decoded, of a host that
// stored no last homes. The entry still names the room, so no other source
// claims it, while a peer goes on with its own subject.
func TestOwnedReservationInUnreadableEntryWithoutStoredHomes(t *testing.T) {
	ctx, options := context.Background(), successionOptions()
	options.HostPublicationGrants[2].Assets = []v1.AssetID{ownedHomeB}
	rt := inMemory(t, options)
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
	mustSend(t, ctx, openOwned(t, rt, ownedSource), false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	payload := beforeHomes(t, rt.recovery.store.Recovery().Payload)
	if env := decodeEnv(payload); env.State != nil {
		t.Fatal("an entry was folded")
	}
	intact, err := restoredFrom(t, payload, options)
	if err != nil {
		t.Fatal(err)
	}
	mustWithdraw(t, ctx, openOwned(t, intact, ownedSource))
	mustSend(t, ctx, openOwned(t, intact, ownedSuccessor), false, nativeRoom(rt, ownedHomeA, ownedSuccessor, "3", "29315"))

	inBatch := func(change func(batch map[string]json.RawMessage)) func(map[string]json.RawMessage) {
		return func(record map[string]json.RawMessage) {
			var batch map[string]json.RawMessage
			if err := json.Unmarshal(record["batch"], &batch); err != nil {
				t.Fatal(err)
			}
			change(batch)
			record["batch"], _ = json.Marshal(batch)
		}
	}
	for name, damage := range map[string]func(map[string]json.RawMessage){
		"entry": func(record map[string]json.RawMessage) { record["receipt"] = json.RawMessage(`7`) },
		"batch": inBatch(func(batch map[string]json.RawMessage) { batch["binding_upserts"] = json.RawMessage(`7`) }),
		"resource": inBatch(func(batch map[string]json.RawMessage) {
			var resources []map[string]json.RawMessage
			if err := json.Unmarshal(batch["resource_upserts"], &resources); err != nil {
				t.Fatal(err)
			}
			resources[0]["anchor"] = json.RawMessage(`7`)
			batch["resource_upserts"], _ = json.Marshal(resources)
		}),
	} {
		t.Run(name, func(t *testing.T) {
			host := mustFail(t, damagedRecord(t, payload, ownedSource, damage), options)
			for _, reopened := range []bool{false, true} {
				if reopened {
					host = mustFail(t, host.recovery.store.Recovery().Payload, options)
				}
				for _, claim := range []v1.PublicationBatch{
					nativeRoom(rt, ownedHomeA, ownedSuccessor, "1", "29315"), nativeRoom(rt, ownedHomeB, ownedCompetitor, "1", "29315"),
				} {
					before := mustCaptureOwned(t, host)
					for _, staged := range []bool{false, true} {
						if err := send(ctx, openOwned(t, host, claim.SourceID), staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
							t.Fatalf("%s claimed the room in %s, reopened=%t staged=%t: %v", claim.SourceID, claim.AssetID, reopened, staged, err)
						}
					}
					if got := mustCaptureOwned(t, host); !reflect.DeepEqual(got.Members, before.Members) {
						t.Fatal("a refused claim changed the host")
					}
				}
				if got := host.recovery.recordedHome(successorRoom); got.Asset != "" || got.Retired {
					t.Fatalf("the unverified entry set the last home %+v", got)
				}
				peer := openOwned(t, host, ownedPeer)
				mustSend(t, ctx, peer, reopened, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.new."+strconv.FormatBool(reopened)))
				for range recoveryTail {
					mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
				}
				if got := resourceIn(t, assetSnap(t, host.svc, ownedHomeA), "vehicle.peer"); got.State != v1.ResourceCurrent {
					t.Fatalf("the peer's vehicle is %s", got.State)
				}
			}
		})
	}
}

// An entry the writer never got accepted published nothing, so the unreadable
// intent of a resource reserves nothing.
func TestOwnedUnreadableIntentReservesNothing(t *testing.T) {
	ctx, options := context.Background(), successionOptions()
	rt := inMemory(t, options)
	mustSend(t, ctx, openOwned(t, rt, ownedSource), false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	host := mustFail(t, damagedRecord(t, beforeHomes(t, rt.recovery.store.Recovery().Payload), ownedSource, func(record map[string]json.RawMessage) {
		record["receipt"], record["outcome"], record["applied"] = json.RawMessage(`7`), json.RawMessage(`""`), json.RawMessage(`false`)
	}), options)
	mustSend(t, ctx, openOwned(t, host, ownedSuccessor), false, nativeRoom(rt, ownedHomeA, ownedSuccessor, "1", "29315"))
}

// The control store has a digest of the payload. Bytes that changed after the
// writer stored them reach no recovery, and the host publishes nothing.
func TestOwnedChangedPayloadStartsNoPublication(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openOwnedRuntime(t, state, successionOptions())
	mustSend(t, ctx, openOwned(t, rt, ownedSource), false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	payload := rt.recovery.store.Recovery().Payload
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	changed := decodeEnv(payload)
	changed.Owners[0].Records = json.RawMessage(`"unreadable"`)
	raw, err := json.Marshal(changed)
	if err != nil {
		t.Fatal(err)
	}
	replaced := 0
	if err := filepath.WalkDir(state, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		before, after := base64.StdEncoding.EncodeToString(payload), base64.StdEncoding.EncodeToString(raw)
		if !bytes.Contains(content, []byte(before)) {
			return nil
		}
		replaced++
		return os.WriteFile(path, bytes.ReplaceAll(content, []byte(before), []byte(after)), 0o600)
	}); err != nil || replaced == 0 {
		t.Fatalf("%d files changed, %v", replaced, err)
	}
	host, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: newTestClock(),
	}, successionOptions())
	if err == nil {
		defer func() { _ = host.Close(ctx) }()
		if err = host.Start(ctx); err == nil {
			var p *OwnedPublication
			if p, err = host.OpenOwnedPublication(ctx, ownedSuccessor); err == nil {
				err = p.Publish(ctx, nativeRoom(host, ownedHomeA, ownedSuccessor, "1", "29315"))
			}
		}
	}
	if err == nil {
		t.Fatal("the host published over a payload without its digest")
	}
	t.Log(err)
}

// The checkpoint names a publisher without what it brought. The host starts, the
// other home stays readable, and nobody takes the resource of that publisher.
func TestOwnedNullPublisherMetadata(t *testing.T) {
	publisher := life.InstanceID(ownedPublisherPrefix + string(ownedSource))
	for _, indexed := range []bool{false, true} {
		for _, damaged := range []bool{false, true} {
			t.Run("stored homes="+strconv.FormatBool(indexed)+" unreadable tail="+strconv.FormatBool(damaged), func(t *testing.T) {
				ctx, options := context.Background(), successionOptions()
				options.HostPublicationGrants[3].Assets = []v1.AssetID{ownedHomeA, ownedHomeB}
				rt := inMemory(t, options)
				peer := openOwned(t, rt, ownedPeer)
				mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"), ownedVehicle(ownedHomeB, ownedPeer, "vehicle.other"))
				owner := openOwned(t, rt, ownedSource)
				mustSend(t, ctx, owner, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
				for range recoveryTail {
					mustSend(t, ctx, owner, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource})
				}
				payload := rt.recovery.store.Recovery().Payload
				if !indexed {
					payload = beforeHomes(t, payload)
				}
				env := decodeEnv(payload)
				at := slices.IndexFunc(env.State.Assets, func(a *assetRecovery) bool { return a.Asset == ownedHomeA })
				if env.State.Assets[at].Published[publisher] == nil {
					t.Fatal("the checkpoint does not have the publisher")
				}
				env.State.Assets[at].Published[publisher] = nil
				if damaged {
					unreadable(t, ownedSource)(&env)
				}
				raw, err := json.Marshal(env)
				if err != nil {
					t.Fatal(err)
				}
				host, err := restoredFrom(t, raw, options)
				if damaged != (err != nil) {
					t.Fatalf("restore: %v", err)
				}
				for _, reopened := range []bool{false, true} {
					if reopened {
						host, err = restoredFrom(t, host.recovery.store.Recovery().Payload, options)
						if damaged != (err != nil) {
							t.Fatalf("restore after a reopen: %v", err)
						}
					}
					for home, id := range map[v1.AssetID]v1.ResourceID{ownedHomeA: "vehicle.peer", ownedHomeB: "vehicle.other"} {
						if got := resourceIn(t, assetSnap(t, host.svc, home), id); got.State != v1.ResourceCurrent {
							t.Fatalf("%s is %s", id, got.State)
						}
					}
					room, want := resourceIn(t, assetSnap(t, host.svc, ownedHomeA), successorRoom), v1.ResourceCurrent
					if damaged {
						want = v1.ResourceWithdrawn
					}
					if room.State != want {
						t.Fatalf("the room is %s, want %s", room.State, want)
					}
					claim := nativeRoom(rt, ownedHomeA, ownedSuccessor, successorRevision(room.Revision), "29315")
					for _, staged := range []bool{false, true} {
						if err := send(ctx, openOwned(t, host, ownedSuccessor), staged, claim); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
							t.Fatalf("a claim of the room, reopened=%t staged=%t: %v", reopened, staged, err)
						}
					}
					peer := openOwned(t, host, ownedPeer)
					for range recoveryTail + 1 {
						mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
						mustSend(t, ctx, peer, true, v1.PublicationBatch{AssetID: ownedHomeB, SourceID: ownedPeer})
					}
				}
			})
		}
	}
}
