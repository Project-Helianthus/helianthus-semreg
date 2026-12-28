package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/Project-Helianthus/helianthus-semreg/semreg/runtime/life"
	v1 "github.com/Project-Helianthus/helianthus-semreg/semreg/v1"
	"github.com/Project-Helianthus/helianthus-semreg/semreg/v1/driver"
)

// evidenceOptions grants both homes to every source of these tests.
func evidenceOptions() HostOptions {
	homes := []v1.AssetID{ownedHomeA, ownedHomeB}
	var grants []HostPublicationGrant
	for _, source := range []v1.SourceID{ownedSource, ownedSuccessor, ownedCompetitor, ownedPeer} {
		grants = append(grants, HostPublicationGrant{Source: source, Assets: homes})
	}
	return HostOptions{HostPublicationGrants: grants}
}

func publisherOf(source v1.SourceID) life.InstanceID {
	return life.InstanceID(ownedPublisherPrefix + string(source))
}

// changeStored stores the host's state after change, closes the host and opens
// it again from the state directory.
func changeStored(t *testing.T, rt *Runtime, state string, change func(*diskEnv)) *Runtime {
	t.Helper()
	ctx := context.Background()
	// The host stops here as in a crash: what a close still writes is replaced.
	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	if err := rt.Close(ctx); err != nil {
		t.Fatal(err)
	}
	store, err := life.OpenFileStore(filepath.Join(state, "lifecycle"))
	if err != nil {
		t.Fatal(err)
	}
	material := store.Recovery()
	change(&env)
	if material.Payload, err = json.Marshal(env); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitRecovery(ctx, material); err != nil {
		t.Fatal(err)
	}
	store.Close()
	store.Release()
	return openEvidence(t, state)
}

// openEvidence is a host with a managed driver on an asset of its own. A host
// without one does not start on damaged entries.
func openEvidence(t *testing.T, state string) *Runtime {
	t.Helper()
	ctx, ref := context.Background(), life.Ref{Driver: binderKind, Instance: "binder.one"}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: newTestClock(),
		Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Asset: "asset:driver",
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
	}, evidenceOptions(), binderFactory{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	var damaged *life.RestoreError
	if err := rt.Start(ctx); err != nil && !errors.As(err, &damaged) {
		t.Fatal(err)
	}
	if err := rt.WaitInitial(ctx); err != nil {
		t.Fatal(err)
	}
	return rt
}

// tailOf is the stored entries of the source, as bytes.
func tailOf(t *testing.T, rt *Runtime, source v1.SourceID) json.RawMessage {
	t.Helper()
	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == publisherOf(source) })
	if at < 0 {
		t.Fatalf("the tail has no entry of %s", source)
	}
	return slices.Clone(env.Owners[at].Records)
}

// withTail replaces the stored entries of the source.
func withTail(source v1.SourceID, records json.RawMessage) func(*diskEnv) {
	return func(env *diskEnv) {
		env.Owners = slices.DeleteFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == publisherOf(source) })
		env.Owners = append(env.Owners, ownerBlob{Instance: publisherOf(source), Records: records})
		slices.SortFunc(env.Owners, func(a, b ownerBlob) int {
			if a.Instance < b.Instance {
				return -1
			}
			return 1
		})
	}
}

func unavailableOwner(rt *Runtime, source v1.SourceID) bool {
	rt.svc.mu.Lock()
	defer rt.svc.mu.Unlock()
	return rt.svc.failed[publisherOf(source)]
}

// peerWrites are healthy publications, enough to fold every earlier entry.
func peerWrites(t *testing.T, rt *Runtime, home v1.AssetID, name string) {
	t.Helper()
	ctx := context.Background()
	peer := openOwned(t, rt, ownedPeer)
	mustSend(t, ctx, peer, false, ownedVehicle(home, ownedPeer, name))
	for i := range recoveryTail + 1 {
		mustSend(t, ctx, peer, i%2 == 0, v1.PublicationBatch{AssetID: home, SourceID: ownedPeer})
	}
}

// The earlier source withdrew the room in the first home, and the later one
// published it in the second. The entry that opened the later source there is
// lost, so its publication of the room is not replayed. Nobody else takes the
// room, whatever healthy sources store, until the entries are whole again.
func TestOwnedLeftOutHolderKeepsReservation(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		for _, written := range []bool{false, true} {
			t.Run("stored homes="+strconv.FormatBool(indexed)+" healthy writes="+strconv.FormatBool(written), func(t *testing.T) {
				ctx, state := context.Background(), t.TempDir()
				rt := openEvidence(t, state)
				earlier, holder := openOwned(t, rt, ownedSource), openOwned(t, rt, ownedSuccessor)
				room := nativeRoom(rt, ownedHomeB, ownedSuccessor, "1", "29315")
				mustSend(t, ctx, earlier, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
				mustWithdraw(t, ctx, earlier)
				mustSend(t, ctx, holder, false, ownedVehicle(ownedHomeB, ownedSuccessor, "vehicle.holder"))
				room.SourceUpserts = nil
				mustSend(t, ctx, holder, false, room)
				want := assetSnap(t, rt.svc, ownedHomeB)

				whole := tailOf(t, rt, ownedSuccessor)
				var records []json.RawMessage
				if err := json.Unmarshal(whole, &records); err != nil || len(records) != 2 {
					t.Fatalf("%d entries, %v", len(records), err)
				}
				lost, _ := json.Marshal(records[1:])
				host := changeStored(t, rt, state, func(env *diskEnv) {
					if !indexed {
						env.State.Homes = nil
					}
					withTail(ownedSuccessor, lost)(env)
				})
				if !unavailableOwner(host, ownedSuccessor) {
					t.Fatal("the entries without their opening were restored")
				}
				refused := func() {
					t.Helper()
					if !unavailableOwner(host, ownedSuccessor) {
						t.Fatal("the holder is available without its entries")
					}
					for _, home := range []v1.AssetID{ownedHomeA, ownedHomeB} {
						claim := nativeRoom(rt, home, ownedCompetitor, "1", "29515")
						if home == ownedHomeA {
							claim.ResourceUpserts[0].Revision = "3"
						}
						refuseBoth(t, ctx, host, openOwned(t, host, ownedCompetitor), claim, v1.DuplicateIdentity)
					}
				}
				refused()
				if written {
					for i, home := range []v1.AssetID{ownedHomeA, ownedHomeB} {
						peerWrites(t, host, home, "vehicle.peer"+strconv.Itoa(i))
						refused()
						if host = changeStored(t, host, state, func(*diskEnv) {}); !unavailableOwner(host, ownedSuccessor) {
							t.Fatal("the entries without their opening were restored after a reopen")
						}
						refused()
					}
				}
				if host = changeStored(t, host, state, withTail(ownedSuccessor, whole)); unavailableOwner(host, ownedSuccessor) {
					t.Fatal("the repaired entries were not restored")
				}
				for _, reopened := range []bool{false, true} {
					if reopened {
						peerWrites(t, host, ownedHomeB, "vehicle.after")
						if host = changeStored(t, host, state, func(*diskEnv) {}); unavailableOwner(host, ownedSuccessor) {
							t.Fatal("the repaired entries were not restored")
						}
					}
					got := assetSnap(t, host.svc, ownedHomeB)
					if !written && !reopened && !reflect.DeepEqual(got.Resources, want.Resources) {
						t.Fatalf("the repaired home has %+v, want %+v", got.Resources, want.Resources)
					}
					assertServedBy(t, mustCaptureOwned(t, host), ownedHomeB, ownedSuccessor, "1")
				}
				// A real withdrawal releases the room to an admitted successor.
				mustWithdraw(t, ctx, openOwned(t, host, ownedSuccessor))
				mustSend(t, ctx, openOwned(t, host, ownedCompetitor), true, nativeRoom(rt, ownedHomeB, ownedCompetitor, "3", "29515"))
			})
		}
	}
}

// foldedRoom is a host whose checkpoint has the room of the owner, while the
// tail has only later entries of the owner. A peer has a vehicle in the home.
func foldedRoom(t *testing.T, state string) *Runtime {
	t.Helper()
	ctx := context.Background()
	rt := openEvidence(t, state)
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.first"))
	owner := openOwned(t, rt, ownedSource)
	mustSend(t, ctx, owner, false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	for range recoveryTail {
		mustSend(t, ctx, owner, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedSource})
	}
	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	entries, _ := readTail(env)
	if len(env.Owners) != 1 || slices.ContainsFunc(entries, func(e *tailEntry) bool { return len(e.record.Batch.ResourceUpserts) != 0 }) {
		t.Fatal("the room is still in the tail")
	}
	return rt
}

// Only the tail of the owner is damaged. What healthy sources publish, in
// another home or in the same one, does not take the readable checkpoint of the
// owner away: with its entries repaired, the owner serves the room again.
func TestOwnedUnreadableTailKeepsCheckpoint(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		for _, home := range []v1.AssetID{ownedHomeB, ownedHomeA} {
			t.Run("stored homes="+strconv.FormatBool(indexed)+" healthy writes in "+string(home), func(t *testing.T) {
				ctx, state := context.Background(), t.TempDir()
				rt := foldedRoom(t, state)
				want, whole := assetSnap(t, rt.svc, ownedHomeA), tailOf(t, rt, ownedSource)
				host := changeStored(t, rt, state, func(env *diskEnv) {
					if !indexed {
						env.State.Homes = nil
					}
					withTail(ownedSource, json.RawMessage(`"unreadable"`))(env)
				})
				if !unavailableOwner(host, ownedSource) {
					t.Fatal("the damaged entries were restored")
				}
				for i := range 2 {
					peerWrites(t, host, home, "vehicle.peer"+strconv.Itoa(i))
					if !unavailableOwner(host, ownedSource) || slices.ContainsFunc(assetSnap(t, host.svc, ownedHomeA).Resources, func(r v1.Resource) bool {
						return r.ResourceID == successorRoom && r.State != v1.ResourceWithdrawn
					}) {
						t.Fatal("the unavailable owner still serves the room")
					}
					for _, claimed := range []v1.AssetID{ownedHomeA, ownedHomeB} {
						claim := nativeRoom(rt, claimed, ownedCompetitor, "1", "29515")
						if claimed == ownedHomeA {
							claim.ResourceUpserts[0].Revision = "3"
						}
						refuseBoth(t, ctx, host, openOwned(t, host, ownedCompetitor), claim, v1.DuplicateIdentity)
					}
					if host = changeStored(t, host, state, func(*diskEnv) {}); !unavailableOwner(host, ownedSource) {
						t.Fatal("the damaged entries were restored after a reopen")
					}
				}
				if host = changeStored(t, host, state, withTail(ownedSource, whole)); unavailableOwner(host, ownedSource) {
					t.Fatal("the repaired entries were not restored")
				}
				for _, reopened := range []bool{false, true} {
					if reopened {
						peerWrites(t, host, home, "vehicle.after")
						if host = changeStored(t, host, state, func(*diskEnv) {}); unavailableOwner(host, ownedSource) {
							t.Fatal("the repaired entries were not restored")
						}
					}
					got := assetSnap(t, host.svc, ownedHomeA)
					if home != ownedHomeA && !reflect.DeepEqual(got, want) {
						t.Fatalf("the repaired snapshot is\n%+v\nwant\n%+v", got, want)
					}
					assertServedBy(t, mustCaptureOwned(t, host), ownedHomeA, ownedSource, "1")
					for _, name := range []v1.ResourceID{"vehicle.peer0", "vehicle.peer1"} {
						if vehicle := resourceIn(t, assetSnap(t, host.svc, home), name); vehicle.State != v1.ResourceCurrent {
							t.Fatalf("the healthy source's %s is %s", name, vehicle.State)
						}
					}
				}
				owner := openOwned(t, host, ownedSource)
				mustWithdraw(t, ctx, owner)
				claim := nativeRoom(rt, ownedHomeA, ownedCompetitor, "3", "29515")
				if !indexed {
					// The stored state never told the last home of the room.
					refuseBoth(t, ctx, host, openOwned(t, host, ownedCompetitor), claim, v1.DuplicateIdentity)
					return
				}
				mustSend(t, ctx, openOwned(t, host, ownedCompetitor), true, claim)
			})
		}
	}
}

// While the owner was unavailable, a healthy source published what does not fit
// beside its checkpoint: another room on its anchor, in the tail or folded. The
// healthy source keeps its room, and the owner stays unavailable with its
// checkpoint still in the file.
func TestOwnedReturningOwnerYieldsToHealthySource(t *testing.T) {
	for _, folded := range []bool{false, true} {
		t.Run("folded="+strconv.FormatBool(folded), func(t *testing.T) {
			ctx, state := context.Background(), t.TempDir()
			rt := foldedRoom(t, state)
			whole := tailOf(t, rt, ownedSource)
			host := changeStored(t, rt, state, withTail(ownedSource, json.RawMessage(`"unreadable"`)))
			peer := openOwned(t, host, ownedPeer)
			mustSend(t, ctx, peer, false, roomOnSharedAnchor(rt, ownedHomeA, ownedPeer, "room.replacement"))
			if folded {
				peerWrites(t, host, ownedHomeA, "vehicle.peer")
			}
			for _, repaired := range []json.RawMessage{whole, nil} {
				host = changeStored(t, host, state, func(env *diskEnv) {
					if repaired != nil {
						withTail(ownedSource, repaired)(env)
					}
				})
				if unavailableOwner(host, ownedPeer) || !unavailableOwner(host, ownedSource) {
					t.Fatal("the owner took the place of the healthy source")
				}
				if got := resourceIn(t, assetSnap(t, host.svc, ownedHomeA), "room.replacement"); got.State != v1.ResourceCurrent {
					t.Fatalf("the healthy source's room is %s", got.State)
				}
				peerWrites(t, host, ownedHomeB, "vehicle.other")
				env := decodeEnv(host.recovery.store.Recovery().Payload)
				at := slices.IndexFunc(env.State.Assets, func(a *assetRecovery) bool { return a.Asset == ownedHomeA })
				if kept := env.State.Assets[at].Kept; len(kept) != 1 || !slices.Contains(kept[0].Asset.Publishers, publisherOf(ownedSource)) {
					t.Fatalf("%d kept checkpoints", len(kept))
				}
				if !slices.Equal(tailOf(t, host, ownedSource), whole) {
					t.Fatal("the entries of the owner changed")
				}
			}
		})
	}
}

// The room moved from the first source's home to the owner's. While the owner is
// unavailable, the first source, the recorded owner in its own home, has the room
// current there again. The repaired owner does not make it current twice. It
// comes back once the first source has withdrawn.
func TestOwnedReturningOwnerAfterRoomWasTaken(t *testing.T) {
	for _, damaged := range []string{"unreadable", "without its opening"} {
		for _, folded := range []bool{false, true} {
			t.Run(damaged+" folded="+strconv.FormatBool(folded), func(t *testing.T) {
				ctx, state := context.Background(), t.TempDir()
				rt := openEvidence(t, state)
				first, owner := openOwned(t, rt, ownedCompetitor), openOwned(t, rt, ownedSource)
				mustSend(t, ctx, first, false, nativeRoom(rt, ownedHomeB, ownedCompetitor, "1", "29515"))
				mustSend(t, ctx, first, false, departingRoom(nativeRoom(rt, ownedHomeB, ownedCompetitor, "1", "29515")))
				room := nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115")
				mustSend(t, ctx, owner, false, ownedVehicle(ownedHomeA, ownedSource, "vehicle.owner"))
				room.SourceUpserts = nil
				mustSend(t, ctx, owner, false, room)
				whole := tailOf(t, rt, ownedSource)
				broken := json.RawMessage(`"unreadable"`)
				if damaged != "unreadable" {
					var records []json.RawMessage
					if err := json.Unmarshal(whole, &records); err != nil || len(records) != 2 {
						t.Fatalf("%d entries, %v", len(records), err)
					}
					broken, _ = json.Marshal(records[1:])
				}
				host := changeStored(t, rt, state, withTail(ownedSource, broken))
				again := nativeRoom(rt, ownedHomeB, ownedCompetitor, "3", "29515")
				onBinding(&again, "binding:again")
				again.SourceUpserts = nil
				first = openOwned(t, host, ownedCompetitor)
				mustSend(t, ctx, first, false, again)
				if folded {
					peerWrites(t, host, ownedHomeB, "vehicle.peer")
				}
				host = changeStored(t, host, state, withTail(ownedSource, whole))
				if !unavailableOwner(host, ownedSource) || unavailableOwner(host, ownedCompetitor) {
					t.Fatal("the repaired owner made the room current twice")
				}
				assertServedBy(t, mustCaptureOwned(t, host), ownedHomeB, ownedCompetitor, "3")
				mustWithdraw(t, ctx, openOwned(t, host, ownedCompetitor))
				host = changeStored(t, host, state, func(*diskEnv) {})
				if unavailableOwner(host, ownedSource) {
					t.Fatal("the owner did not come back after the withdrawal")
				}
				assertServedBy(t, mustCaptureOwned(t, host), ownedHomeA, ownedSource, "1")
			})
		}
	}
}

// The lost holder staged its room for both homes together. Its set stays
// beside the state, so healthy sources in those homes still fold their entries.
func TestOwnedLeftOutStagedSetBlocksNoOtherSource(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openEvidence(t, state)
	holder := openOwned(t, rt, ownedSuccessor)
	mustSend(t, ctx, holder, false, ownedVehicle(ownedHomeB, ownedSuccessor, "vehicle.b"))
	room := nativeRoom(rt, ownedHomeB, ownedSuccessor, "1", "29315")
	room.SourceUpserts = nil
	mustSend(t, ctx, holder, true, ownedVehicle(ownedHomeA, ownedSuccessor, "vehicle.a"), room)
	whole := tailOf(t, rt, ownedSuccessor)
	var records []json.RawMessage
	if err := json.Unmarshal(whole, &records); err != nil || len(records) != 3 {
		t.Fatalf("%d entries, %v", len(records), err)
	}
	lost, _ := json.Marshal(records[1:])
	host := changeStored(t, rt, state, withTail(ownedSuccessor, lost))
	for i, home := range []v1.AssetID{ownedHomeA, ownedHomeB} {
		peerWrites(t, host, home, "vehicle.peer"+strconv.Itoa(i))
		if entries, _ := readTail(decodeEnv(host.recovery.store.Recovery().Payload)); len(entries) > recoveryTail {
			t.Fatalf("%d entries in the tail", len(entries))
		}
		refuseBoth(t, ctx, host, openOwned(t, host, ownedCompetitor), nativeRoom(rt, ownedHomeB, ownedCompetitor, "1", "29515"), v1.DuplicateIdentity)
		if host = changeStored(t, host, state, func(*diskEnv) {}); !unavailableOwner(host, ownedSuccessor) || unavailableOwner(host, ownedPeer) {
			t.Fatal("the restore failed another publisher than the holder")
		}
	}
	if host = changeStored(t, host, state, withTail(ownedSuccessor, whole)); unavailableOwner(host, ownedSuccessor) {
		t.Fatal("the repaired set was not restored")
	}
	assertServedBy(t, mustCaptureOwned(t, host), ownedHomeB, ownedSuccessor, "1")
}
