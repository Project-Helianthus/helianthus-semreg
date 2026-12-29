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
	storeChanged(t, rt, state, change)
	return openEvidence(t, state)
}

// storeChanged is changeStored without the reopen.
func storeChanged(t *testing.T, rt *Runtime, state string, change func(*diskEnv)) {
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
}

// openEvidence is a host with a managed driver on an asset of its own. A host
// without one does not start on damaged entries.
func openEvidence(t *testing.T, state string) *Runtime {
	t.Helper()
	return openEvidenceOn(t, state, "asset:driver", binderFactory{})
}

func openEvidenceOn(t *testing.T, state string, asset v1.AssetID, factory binderFactory) *Runtime {
	t.Helper()
	ctx, ref := context.Background(), life.Ref{Driver: binderKind, Instance: "binder.one"}
	rt, err := OpenHost(ctx, life.Installation{
		Key: "installation.owned", Bridge: "bridge.owned", StateDir: state, Clock: newTestClock(),
		Instances: []life.InstanceConfig{{Driver: ref.Driver, Instance: ref.Instance, Enabled: true, Asset: asset,
			Config: driver.Config{Instance: string(ref.Instance), Enabled: true}}},
	}, evidenceOptions(), factory)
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

// The only entry of the room is in the tail. A null there is no empty journal:
// the owner is unavailable, its bytes stay, and it serves the room again once
// they are repaired. An explicit empty array is a journal without entries.
func TestOwnedNullJournalIsUnreadable(t *testing.T) {
	ctx, options := context.Background(), evidenceOptions()
	rt := inMemory(t, options)
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.first"))
	mustSend(t, ctx, openOwned(t, rt, ownedSource), false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	whole := tailOf(t, rt, ownedSource)
	for _, damage := range []string{`null`, `[null]`, `[null,` + string(whole[1:]), string(whole[:len(whole)-1]) + `,null]`} {
		t.Run(damage[:min(len(damage), 8)], func(t *testing.T) {
			damaged := json.RawMessage(damage)
			host := mustFail(t, damagedPayload(t, rt, withTail(ownedSource, damaged)), options)
			for i := range 2 {
				if !unavailableOwner(host, ownedSource) || unavailableOwner(host, ownedPeer) {
					t.Fatal("the restore did not fail the damaged owner alone")
				}
				for _, home := range []v1.AssetID{ownedHomeA, ownedHomeB} {
					for _, staged := range []bool{false, true} {
						if err := send(ctx, openOwned(t, host, ownedCompetitor), staged, nativeRoom(rt, home, ownedCompetitor, "1", "29515")); v1.ErrorIdentifier(err) != v1.DuplicateIdentity {
							t.Fatalf("the competitor claimed the room in %s, staged=%t: %v", home, staged, err)
						}
					}
				}
				peerWrites(t, host, ownedHomeB, "vehicle.peer"+strconv.Itoa(i))
				if got := tailOf(t, host, ownedSource); string(got) != damage {
					t.Fatalf("the damaged entries became %s", got)
				}
				host = mustFail(t, host.recovery.store.Recovery().Payload, options)
			}
			host, err := restoredFrom(t, damagedPayload(t, host, withTail(ownedSource, whole)), options)
			if err != nil {
				t.Fatal(err)
			}
			assertServedBy(t, mustCaptureOwned(t, host), ownedHomeA, ownedSource, "1")
			for home, name := range map[v1.AssetID]v1.ResourceID{ownedHomeA: "vehicle.first", ownedHomeB: "vehicle.peer1"} {
				if !vehicleCurrent(t, host, home, name) {
					t.Fatalf("the healthy source's %s is not current", name)
				}
			}
		})
	}
	t.Run("empty array", func(t *testing.T) {
		host, err := restoredFrom(t, damagedPayload(t, rt, withTail(ownedCompetitor, json.RawMessage(`[]`))), options)
		if err != nil || unavailableOwner(host, ownedCompetitor) {
			t.Fatalf("the empty journal was refused: %v", err)
		}
		mustSend(t, ctx, openOwned(t, host, ownedCompetitor), false, ownedVehicle(ownedHomeB, ownedCompetitor, "vehicle.other"))
		if host, err = restoredFrom(t, host.recovery.store.Recovery().Payload, options); err != nil || !vehicleCurrent(t, host, ownedHomeB, "vehicle.other") {
			t.Fatalf("the publication after an empty journal was not restored: %v", err)
		}
		assertServedBy(t, mustCaptureOwned(t, host), ownedHomeA, ownedSource, "1")
	})
}

// Two sessions had the vehicle in the first home: one published it, the other
// withdrew it. The owner then published it in the second home, and the first
// session retried its batch. The retry places nothing, so either publisher comes
// back once its entries are repaired. A publication of the vehicle in the first
// home, made while the owner was unavailable, does keep the owner out.
func TestOwnedReturningOwnerAfterRetryInTheFormerHome(t *testing.T) {
	const vehicle v1.ResourceID = "vehicle.owned"
	ctx, options := context.Background(), evidenceOptions()
	open := func(t *testing.T, rt *Runtime, name string) *Session {
		t.Helper()
		session, err := rt.svc.OpenSession(SessionSpec{Driver: binderKind, Instance: driver.InstanceKey("retry." + name), Asset: ownedHomeA,
			Source: v1.SourceID("source:retry-" + name), Epoch: v1.SourceEpochID("epoch:retry-" + name), Generation: "1", Graph: true, Validators: hostValidators()})
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	commit := func(t *testing.T, session *Session, batch v1.PublicationBatch) {
		t.Helper()
		tx, err := session.Begin(ctx)
		if err == nil {
			err = errors.Join(tx.Stage(batch), tx.Commit(ctx))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(t *testing.T, session *Session, state v1.ResourceState, revision v1.Uint64) v1.PublicationBatch {
		t.Helper()
		batch, err := session.Prepare(func(b *v1.PublicationBatch) {
			b.SourceUpserts = []v1.SourceDescriptor{descriptorOf(session.spec, "retry")}
			b.ResourceUpserts = ownedVehicle(ownedHomeA, session.spec.Source, string(vehicle)).ResourceUpserts
			b.ResourceUpserts[0].State, b.ResourceUpserts[0].Revision = state, revision
		})
		if err != nil {
			t.Fatal(err)
		}
		commit(t, session, batch)
		return batch
	}
	former := life.Ref{Driver: binderKind, Instance: "retry.1"}.ID()
	for _, tc := range []struct {
		name      string
		returning life.InstanceID
		taken     bool
	}{
		{"the owner returns", publisherOf(ownedSource), false},
		{"the former publisher returns", former, false},
		{"the owner returns to a taken vehicle", publisherOf(ownedSource), true},
	} {
		for _, marked := range []bool{true, false} {
			t.Run(tc.name+" marked="+strconv.FormatBool(marked), func(t *testing.T) {
				rt := openOwnedRuntime(t, t.TempDir(), options)
				first := open(t, rt, "1")
				published := write(t, first, v1.ResourceCurrent, "1")
				write(t, open(t, rt, "2"), v1.ResourceWithdrawn, "2")
				mustSend(t, ctx, openOwned(t, rt, ownedSource), false, ownedVehicle(ownedHomeB, ownedSource, string(vehicle)))
				before := acceptedOwned(t, ctx, rt)
				commit(t, first, published)
				assertAcceptedOwned(t, ctx, rt, before)

				payload := rt.recovery.store.Recovery().Payload
				if !marked {
					payload = beforeHomes(t, payload)
				}
				tail := func(payload []byte, records json.RawMessage) ([]byte, json.RawMessage) {
					env := decodeEnv(payload)
					at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == tc.returning })
					if at < 0 {
						t.Fatalf("the tail has no entry of %s", tc.returning)
					}
					had := slices.Clone(env.Owners[at].Records)
					env.Owners[at].Records = records
					raw, err := json.Marshal(env)
					if err != nil {
						t.Fatal(err)
					}
					return raw, had
				}
				damaged, whole := tail(payload, json.RawMessage(`"unreadable"`))
				host := mustFail(t, damaged, options)
				if tc.taken {
					write(t, open(t, host, "3"), v1.ResourceCurrent, "3")
				} else {
					peer := openOwned(t, host, ownedPeer)
					mustSend(t, ctx, peer, false, ownedVehicle(ownedHomeA, ownedPeer, "vehicle.peer"))
					if tc.returning == former {
						// Its checkpoint, kept aside, takes the withdrawal.
						mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
					}
				}
				repaired, _ := tail(host.recovery.store.Recovery().Payload, whole)
				if tc.taken {
					host = mustFail(t, repaired, options)
					if !host.svc.failedInstance(tc.returning) || !vehicleCurrent(t, host, ownedHomeA, vehicle) || vehicleCurrent(t, host, ownedHomeB, vehicle) {
						t.Fatal("the repaired owner made the vehicle current twice")
					}
					return
				}
				host, err := restoredFrom(t, repaired, options)
				if err != nil {
					t.Fatalf("the repaired publisher did not come back: %v", err)
				}
				for _, reopened := range []bool{false, true} {
					if reopened {
						next := ownedVehicle(ownedHomeB, ownedSource, string(vehicle))
						next.SourceUpserts, next.ResourceUpserts[0].Revision = nil, "2"
						next.ResourceUpserts[0].Origin.Evidence = []v1.EvidenceRef{testEvidence("a later publication")}
						mustSend(t, ctx, openOwned(t, host, ownedSource), false, next)
						if host, err = restoredFrom(t, host.recovery.store.Recovery().Payload, options); err != nil {
							t.Fatal(err)
						}
					}
					if vehicleCurrent(t, host, ownedHomeA, vehicle) || !vehicleCurrent(t, host, ownedHomeB, vehicle) || !vehicleCurrent(t, host, ownedHomeA, "vehicle.peer") {
						t.Fatal("the vehicle is not current in the second home alone")
					}
				}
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

var evidenceDriver = life.Ref{Driver: binderKind, Instance: "binder.one"}

func driverFailed(rt *Runtime) bool { return rt.svc.failedInstance(evidenceDriver.ID()) }

// driverTail are the stored entries of the managed driver.
func driverTail(t *testing.T, env diskEnv) json.RawMessage {
	t.Helper()
	at := slices.IndexFunc(env.Owners, func(o ownerBlob) bool { return o.Instance == evidenceDriver.ID() })
	if at < 0 {
		t.Fatal("the tail has no entry of the driver")
	}
	return slices.Clone(env.Owners[at].Records)
}

func withDriverTail(records json.RawMessage) func(*diskEnv) {
	return func(env *diskEnv) {
		for i := range env.Owners {
			if env.Owners[i].Instance == evidenceDriver.ID() {
				env.Owners[i].Records = records
			}
		}
	}
}

// driverTurn publishes for the driver in the first home, and changes no record.
func driverTurn(t *testing.T, rt *Runtime) {
	t.Helper()
	ctx, port := context.Background(), &hostPublisher{session: sessionOf(t, rt, evidenceDriver), rt: rt}
	tx, err := port.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(tx.Stage(v1.PublicationBatch{AssetID: ownedHomeA, SourceID: port.session.spec.Source}), tx.Commit(ctx)); err != nil {
		t.Fatal(err)
	}
}

// foldedVehicle is a host whose checkpoint has a vehicle of the managed driver
// in the first home, while the tail has only later entries of the driver.
func foldedVehicle(t *testing.T, state string) *Runtime {
	t.Helper()
	ctx := context.Background()
	rt := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	mustPublishAsDriver(t, ctx, rt, evidenceDriver, v1.ResourceCurrent, "1")
	for range recoveryTail {
		driverTurn(t, rt)
	}
	env := decodeEnv(rt.recovery.store.Recovery().Payload)
	entries, _ := readTail(env)
	if len(env.Owners) != 1 || slices.ContainsFunc(entries, func(e *tailEntry) bool { return len(e.record.Batch.ResourceUpserts) != 0 }) {
		t.Fatal("the vehicle is still in the tail")
	}
	return rt
}

func vehicleCurrent(t *testing.T, rt *Runtime, home v1.AssetID, id v1.ResourceID) bool {
	t.Helper()
	for _, snapshot := range mustCaptureOwned(t, rt).Members {
		if snapshot.AssetID == home {
			return slices.ContainsFunc(snapshot.Resources, func(r v1.Resource) bool { return r.ResourceID == id && r.State == v1.ResourceCurrent })
		}
	}
	return false
}

// Only the tail of a managed driver is damaged. Like that of a host-owned
// source, its readable checkpoint outlives what healthy sources publish, in
// another home or in the same one.
func TestManagedDriverUnreadableTailKeepsCheckpoint(t *testing.T) {
	for _, home := range []v1.AssetID{ownedHomeB, ownedHomeA} {
		t.Run("healthy writes in "+string(home), func(t *testing.T) {
			ctx, state := context.Background(), t.TempDir()
			rt := foldedVehicle(t, state)
			want, source := assetSnap(t, rt.svc, ownedHomeA), sessionOf(t, rt, evidenceDriver).spec.Source
			whole := driverTail(t, decodeEnv(rt.recovery.store.Recovery().Payload))
			reopen := func(host *Runtime, change func(*diskEnv)) *Runtime {
				t.Helper()
				storeChanged(t, host, state, change)
				return openEvidenceOn(t, state, ownedHomeA, binderFactory{})
			}
			host := reopen(rt, withDriverTail(json.RawMessage(`"unreadable"`)))
			for i := range 2 {
				peerWrites(t, host, home, "vehicle.peer"+strconv.Itoa(i))
				if !driverFailed(host) || vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") {
					t.Fatal("the unavailable driver still serves its vehicle")
				}
				claim := ownedVehicle(ownedHomeB, ownedCompetitor, "vehicle.owned")
				refuseBoth(t, ctx, host, openOwned(t, host, ownedCompetitor), claim, v1.DuplicateIdentity)
				if host = reopen(host, func(*diskEnv) {}); !driverFailed(host) {
					t.Fatal("the damaged entries were restored after a reopen")
				}
			}

			// The repaired file, before the driver starts again.
			restored, err := restoredFrom(t, damagedPayload(t, host, withDriverTail(whole)), evidenceOptions(), func(r *Recovery) {
				r.note(SessionSpec{Driver: evidenceDriver.Driver, Instance: evidenceDriver.Instance, Validators: hostValidators()})
			})
			if err != nil {
				t.Fatal(err)
			}
			got := assetSnap(t, restored.svc, ownedHomeA)
			if home != ownedHomeA && !reflect.DeepEqual(got, want) {
				t.Fatalf("the repaired snapshot is\n%+v\nwant\n%+v", got, want)
			}
			cursorOf := func(snapshot v1.Snapshot) v1.Uint64 {
				at := slices.IndexFunc(snapshot.Cursors, func(c v1.PublicationCursor) bool { return c.SourceID == source })
				if at < 0 {
					t.Fatal("the driver has no cursor")
				}
				return snapshot.Cursors[at].LastSequence
			}
			if cursorOf(got) != cursorOf(want) {
				t.Fatalf("the repaired driver is at %s, want %s", cursorOf(got), cursorOf(want))
			}

			host = reopen(host, withDriverTail(whole))
			for range 2 {
				if driverFailed(host) || !vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") {
					t.Fatal("the repaired driver does not serve its vehicle")
				}
				if status, err := host.Snapshot(evidenceDriver); err != nil || status.ObservedState != life.ObservedRunning {
					t.Fatalf("the repaired driver = %+v, %v", status, err)
				}
				for _, name := range []v1.ResourceID{"vehicle.peer0", "vehicle.peer1"} {
					if !vehicleCurrent(t, host, home, name) {
						t.Fatalf("the healthy source's %s is not current", name)
					}
				}
				peerWrites(t, host, home, "vehicle.after"+strconv.Itoa(len(assetSnap(t, host.svc, home).Resources)))
				host = reopen(host, func(*diskEnv) {})
			}
		})
	}
}

// While the driver was unavailable, the recorded owner of the vehicle in the
// other home made it current there again. The repaired driver does not make it
// current twice. Planned on another asset, it has left the vehicle and starts.
func TestManagedDriverReturningAfterVehicleWasTaken(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	first := openOwned(t, rt, ownedSource)
	taken := ownedVehicle(ownedHomeB, ownedSource, "vehicle.owned")
	mustSend(t, ctx, first, false, taken)
	taken.SourceUpserts, taken.ResourceUpserts[0].State, taken.ResourceUpserts[0].Revision = nil, v1.ResourceWithdrawn, "2"
	mustSend(t, ctx, first, false, taken)
	mustPublishAsDriver(t, ctx, rt, evidenceDriver, v1.ResourceCurrent, "1")
	peerWrites(t, rt, ownedHomeB, "vehicle.peer")
	driverTurn(t, rt) // The vehicle itself is in the checkpoint only.
	whole := driverTail(t, decodeEnv(rt.recovery.store.Recovery().Payload))
	storeChanged(t, rt, state, withDriverTail(json.RawMessage(`"unreadable"`)))
	host := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	taken.ResourceUpserts[0].State, taken.ResourceUpserts[0].Revision = v1.ResourceCurrent, "3"
	mustSend(t, ctx, openOwned(t, host, ownedSource), false, taken)
	peerWrites(t, host, ownedHomeB, "vehicle.later")

	storeChanged(t, host, state, withDriverTail(whole))
	host = openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	if !driverFailed(host) || vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") || !vehicleCurrent(t, host, ownedHomeB, "vehicle.owned") {
		t.Fatal("the repaired driver took the vehicle back")
	}
	for range 2 {
		storeChanged(t, host, state, func(*diskEnv) {})
		host = openEvidenceOn(t, state, "asset:driver-moved", binderFactory{})
		if status, err := host.Snapshot(evidenceDriver); err != nil || driverFailed(host) || status.ObservedState != life.ObservedRunning {
			t.Fatalf("the moved driver = %+v, %v", status, err)
		}
		if vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") || !vehicleCurrent(t, host, ownedHomeB, "vehicle.owned") {
			t.Fatal("the moved driver kept the vehicle")
		}
	}
	for _, asset := range decodeEnv(host.recovery.store.Recovery().Payload).State.Assets {
		if len(asset.Kept) != 0 {
			t.Fatal("the checkpoint of the moved driver is still kept")
		}
	}
}

// The only accepted entries are one staged set, and they cannot be read. The
// next staged set of another source gets a later position, so both are restored,
// each once, when the entries are whole again.
func TestOwnedUnreadableStagedSetKeepsItsPosition(t *testing.T) {
	silent := binderFactory{links: &linkPlan{silent: true}}
	for _, damaged := range []string{"unreadable", "one entry without a stored mark"} {
		t.Run(damaged, func(t *testing.T) {
			ctx, state := context.Background(), t.TempDir()
			rt := openEvidenceOn(t, state, "asset:driver", silent)
			reopen := func(host *Runtime, change func(*diskEnv)) *Runtime {
				t.Helper()
				storeChanged(t, host, state, change)
				return openEvidenceOn(t, state, "asset:driver", silent)
			}
			mustSend(t, ctx, openOwned(t, rt, ownedSource), true, ownedVehicle(ownedHomeA, ownedSource, "vehicle.owned"))
			whole := tailOf(t, rt, ownedSource)
			host := reopen(rt, func(env *diskEnv) {
				broken := json.RawMessage(`"unreadable"`)
				if damaged != "unreadable" {
					var records []map[string]json.RawMessage
					if err := json.Unmarshal(whole, &records); err != nil {
						t.Fatal(err)
					}
					records[0]["receipt"] = json.RawMessage(`7`)
					broken, _ = json.Marshal(records)
					env.Position = 0
				}
				withTail(ownedSource, broken)(env)
			})
			if !unavailableOwner(host, ownedSource) {
				t.Fatal("the damaged entries were restored")
			}
			mustSend(t, ctx, openOwned(t, host, ownedPeer), true, ownedVehicle(ownedHomeB, ownedPeer, "vehicle.peer"))

			host = reopen(host, withTail(ownedSource, whole))
			positions := map[uint64]life.InstanceID{}
			entries, _ := readTail(decodeEnv(host.recovery.store.Recovery().Payload))
			for _, entry := range entries {
				if other, used := positions[entry.record.Position]; used {
					t.Fatalf("%s and %s share position %d", other, entry.record.Instance, entry.record.Position)
				}
				positions[entry.record.Position] = entry.record.Instance
			}
			for range 2 {
				if len(entries) != 2 || unavailableOwner(host, ownedSource) || unavailableOwner(host, ownedPeer) {
					t.Fatalf("the repaired sets were not restored from %d entries", len(entries))
				}
				for home, name := range map[v1.AssetID]v1.ResourceID{ownedHomeA: "vehicle.owned", ownedHomeB: "vehicle.peer"} {
					snapshot := assetSnap(t, host.svc, home)
					if !vehicleCurrent(t, host, home, name) || len(snapshot.Cursors) != 1 || snapshot.Cursors[0].LastSequence != "1" {
						t.Fatalf("%s has %+v at %+v", home, snapshot.Resources, snapshot.Cursors)
					}
				}
				host = reopen(host, func(*diskEnv) {})
			}

			// A file whose sets do share a position is refused for both sources, and
			// a source in the same homes goes on.
			host = reopen(host, func(env *diskEnv) {
				var records []map[string]json.RawMessage
				if err := json.Unmarshal(tailOf(t, host, ownedPeer), &records); err != nil {
					t.Fatal(err)
				}
				for position, owner := range positions {
					if owner == publisherOf(ownedSource) {
						records[0]["position"], _ = json.Marshal(position)
					}
				}
				raw, _ := json.Marshal(records)
				withTail(ownedPeer, raw)(env)
			})
			if !unavailableOwner(host, ownedSource) || !unavailableOwner(host, ownedPeer) ||
				vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") || vehicleCurrent(t, host, ownedHomeB, "vehicle.peer") {
				t.Fatal("a set of two sources was restored")
			}
			mustSend(t, ctx, openOwned(t, host, ownedCompetitor), true, ownedVehicle(ownedHomeB, ownedCompetitor, "vehicle.other"))
		})
	}
}

// While the driver was unavailable, a healthy source took the slot of a vehicle
// that only an unreadable entry of the driver had. The repaired entry does not
// fit beside it. It stays in the file, and the healthy source keeps its vehicle
// when the entries of both are folded.
func TestManagedDriverReturningEntryYieldsToHealthySource(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	mustPublishAsDriver(t, ctx, rt, evidenceDriver, v1.ResourceCurrent, "1")
	whole := driverTail(t, decodeEnv(rt.recovery.store.Recovery().Payload))
	storeChanged(t, rt, state, withDriverTail(json.RawMessage(`"unreadable"`)))
	host := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	slot, replacement := "vehicle.owned", ownedVehicle(ownedHomeA, ownedPeer, "vehicle.replacement")
	replacement.ResourceUpserts[0].Anchor.Slot = &slot
	mustSend(t, ctx, openOwned(t, host, ownedPeer), false, replacement)

	storeChanged(t, host, state, withDriverTail(whole))
	for i := range 3 {
		host = openEvidenceOn(t, state, ownedHomeA, binderFactory{})
		if !driverFailed(host) || unavailableOwner(host, ownedPeer) ||
			!vehicleCurrent(t, host, ownedHomeA, "vehicle.replacement") || vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") {
			t.Fatalf("start %d: the driver took the place of the healthy source", i)
		}
		peerWrites(t, host, ownedHomeB, "vehicle.peer"+strconv.Itoa(i))
		env, held := decodeEnv(host.recovery.store.Recovery().Payload), 0
		entries, _ := readTail(env)
		for _, entry := range entries {
			if entry.record.Instance == evidenceDriver.ID() {
				held += len(entry.record.Batch.ResourceUpserts)
			}
		}
		for _, asset := range env.State.Assets {
			for _, record := range asset.LeftOut {
				held += len(record.Batch.ResourceUpserts)
			}
		}
		if held == 0 {
			t.Fatal("the entry of the driver left the file")
		}
		storeChanged(t, host, state, func(*diskEnv) {})
	}
}

// A healthy source took the slot of the vehicle in the driver's checkpoint. The
// repaired driver stays out as long as the plan has it there. Once it has moved,
// its checkpoint is given up, and it can move back as a new publisher.
func TestManagedDriverMovesAwayFromReplacedCheckpoint(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := foldedVehicle(t, state)
	whole := driverTail(t, decodeEnv(rt.recovery.store.Recovery().Payload))
	storeChanged(t, rt, state, withDriverTail(json.RawMessage(`"unreadable"`)))
	host := openEvidenceOn(t, state, ownedHomeA, binderFactory{})
	slot, replacement := "vehicle.owned", ownedVehicle(ownedHomeA, ownedPeer, "vehicle.replacement")
	replacement.ResourceUpserts[0].Anchor.Slot = &slot
	mustSend(t, ctx, openOwned(t, host, ownedPeer), false, replacement)
	peerWrites(t, host, ownedHomeA, "vehicle.peer")
	storeChanged(t, host, state, withDriverTail(whole))
	for i, step := range []struct {
		asset v1.AssetID
		runs  bool
	}{{ownedHomeA, false}, {"asset:driver-moved", true}, {ownedHomeA, true}} {
		host = openEvidenceOn(t, state, step.asset, binderFactory{})
		status, err := host.Snapshot(evidenceDriver)
		if err != nil || driverFailed(host) == step.runs || (status.ObservedState == life.ObservedRunning) != step.runs {
			t.Fatalf("step %d: the driver = %+v, %v", i, status, err)
		}
		if !vehicleCurrent(t, host, ownedHomeA, "vehicle.replacement") || vehicleCurrent(t, host, ownedHomeA, "vehicle.owned") {
			t.Fatalf("step %d: the driver took the place of the healthy source", i)
		}
		peerWrites(t, host, ownedHomeB, "vehicle.other"+strconv.Itoa(i))
		storeChanged(t, host, state, func(*diskEnv) {})
	}
}

// Entries of a publisher that comes back follow those of the others. An
// observation made after such an entry on its asset still follows it.
func TestReplayOrderOfReturningPublisher(t *testing.T) {
	back, observer, peer := instanceOf("unit.back"), instanceOf("unit.observer"), instanceOf("unit.peer")
	item := func(owner life.InstanceID, asset v1.AssetID, delegated bool, position uint64) replayItem {
		return replayItem{owner: owner, record: journalRecord{Instance: owner, Asset: asset, Delegated: delegated, Position: position}}
	}
	items := []replayItem{
		item(observer, ownedHomeA, true, 4), item(peer, ownedHomeA, false, 5), item(back, ownedHomeA, false, 3),
		item(observer, ownedHomeB, true, 6), item(observer, ownedHomeA, true, 2),
	}
	orderReplay(items, map[life.InstanceID]bool{back: true})
	var got []uint64
	for _, item := range items {
		got = append(got, item.record.Position)
	}
	if want := []uint64{2, 5, 6, 3, 4}; !slices.Equal(got, want) {
		t.Fatalf("replayed at %v, want %v", got, want)
	}
}

func evidenceCheckpointPosition(rt *Runtime) uint64 {
	if state := decodeEnv(rt.recovery.store.Recovery().Payload).State; state != nil {
		return state.Position
	}
	return 0
}

func reopenCompactedEvidence(t *testing.T, rt *Runtime, state string, before uint64) *Runtime {
	t.Helper()
	if after := evidenceCheckpointPosition(rt); after <= before {
		t.Fatalf("the checkpoint stayed at %d after writes from %d", after, before)
	}
	return changeStored(t, rt, state, func(*diskEnv) {})
}

func TestOwnedRepairPreservesTemporaryAnchorPublication(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := openEvidence(t, state)
	mustSend(t, ctx, openOwned(t, rt, ownedSource), false, nativeRoom(rt, ownedHomeA, ownedSource, "1", "29115"))
	whole := tailOf(t, rt, ownedSource)
	host := changeStored(t, rt, state, withTail(ownedSource, json.RawMessage(`"unreadable"`)))
	if !unavailableOwner(host, ownedSource) {
		t.Fatal("the damaged entries were restored")
	}
	peer := openOwned(t, host, ownedPeer)
	room := roomOnSharedAnchor(rt, ownedHomeA, ownedPeer, "room.temporary")
	batch := room
	batch.ResourceUpserts = append(slices.Clone(room.ResourceUpserts), ownedVehicle(ownedHomeA, ownedPeer, "vehicle.independent").ResourceUpserts...)
	mustSend(t, ctx, peer, false, batch)
	resource, link := room.ResourceUpserts[0], room.IdentityLinkUpserts[0]
	resource.State, resource.Revision = v1.ResourceWithdrawn, "2"
	link.State, link.Revision = v1.LinkWithdrawn, "2"
	mustSend(t, ctx, peer, false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer,
		ResourceUpserts: []v1.Resource{resource}, IdentityLinkUpserts: []v1.IdentityLink{link}})

	host = changeStored(t, host, state, withTail(ownedSource, whole))
	check := func() {
		t.Helper()
		if owner, peer := unavailableOwner(host, ownedSource), unavailableOwner(host, ownedPeer); owner || peer {
			t.Fatalf("unavailable after repair: owner=%t peer=%t", owner, peer)
		}
		assertServedBy(t, mustCaptureOwned(t, host), ownedHomeA, ownedSource, "1")
		snapshot := assetSnap(t, host.svc, ownedHomeA)
		if got := resourceIn(t, snapshot, "vehicle.independent"); got.State != v1.ResourceCurrent {
			t.Fatalf("the independent record is %s", got.State)
		}
		if got := resourceIn(t, snapshot, "room.temporary"); got.State != v1.ResourceWithdrawn || got.Revision != "2" {
			t.Fatalf("the temporary room is %s at %s", got.State, got.Revision)
		}
	}
	check()
	before := evidenceCheckpointPosition(host)
	mustSend(t, ctx, openOwned(t, host, ownedCompetitor), false, ownedVehicle(ownedHomeB, ownedCompetitor, "vehicle.early"))
	host = reopenCompactedEvidence(t, host, state, before)
	check()
	for i := range 2 {
		before := evidenceCheckpointPosition(host)
		peerWrites(t, host, ownedHomeB, "vehicle.healthy"+strconv.Itoa(i))
		host = reopenCompactedEvidence(t, host, state, before)
		check()
		if !vehicleCurrent(t, host, ownedHomeB, v1.ResourceID("vehicle.healthy"+strconv.Itoa(i))) {
			t.Fatal("the healthy home lost its publication")
		}
	}
}

func TestOwnedRepairIsolatesConflictingCheckpointPublisher(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := foldedRoom(t, state)
	mustSend(t, ctx, openOwned(t, rt, ownedPeer), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
	peerTail := tailOf(t, rt, ownedPeer)
	host := changeStored(t, rt, state, func(env *diskEnv) {
		for _, owner := range []v1.SourceID{ownedSource, ownedPeer} {
			withTail(owner, json.RawMessage(`"unreadable"`))(env)
		}
	})
	if !unavailableOwner(host, ownedSource) || !unavailableOwner(host, ownedPeer) {
		t.Fatal("the damaged entries were restored")
	}
	mustSend(t, ctx, openOwned(t, host, ownedCompetitor), false, roomOnSharedAnchor(rt, ownedHomeA, ownedCompetitor, "room.replacement"))
	host = changeStored(t, host, state, withTail(ownedPeer, peerTail))
	check := func() {
		t.Helper()
		if owner, peer, competitor := unavailableOwner(host, ownedSource), unavailableOwner(host, ownedPeer), unavailableOwner(host, ownedCompetitor); !owner || peer || competitor {
			t.Fatalf("unavailable after peer repair: owner=%t peer=%t competitor=%t", owner, peer, competitor)
		}
		for _, resource := range []v1.ResourceID{"vehicle.first", "room.replacement"} {
			if !vehicleCurrent(t, host, ownedHomeA, resource) {
				t.Fatalf("lost current resource %s", resource)
			}
		}
		if vehicleCurrent(t, host, ownedHomeA, successorRoom) {
			t.Fatal("the blocked resource returned")
		}
	}
	check()
	for range 2 {
		before := evidenceCheckpointPosition(host)
		for range recoveryTail + 1 {
			mustSend(t, ctx, openOwned(t, host, ownedCompetitor), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedCompetitor})
		}
		host = reopenCompactedEvidence(t, host, state, before)
		check()
	}
}

func TestOwnedRepairIgnoresPlacementWithInvalidDigest(t *testing.T) {
	ctx, state := context.Background(), t.TempDir()
	rt := foldedRoom(t, state)
	whole := tailOf(t, rt, ownedSource)
	host := changeStored(t, rt, state, withTail(ownedSource, json.RawMessage(`"unreadable"`)))
	mustSend(t, ctx, openOwned(t, host, ownedCompetitor), false, ownedVehicle(ownedHomeB, ownedCompetitor, "vehicle.unrelated"))
	host = changeStored(t, host, state, func(env *diskEnv) {
		withTail(ownedSource, whole)(env)
		for i, owner := range env.Owners {
			if owner.Instance != publisherOf(ownedCompetitor) {
				continue
			}
			records, err := decodeJournal(owner.Records)
			if err != nil || len(records) != 1 {
				t.Fatalf("unrelated journal: %d entries, %v", len(records), err)
			}
			records[0].Batch.ResourceUpserts[0].ResourceID = successorRoom
			if id := v1.ErrorIdentifier(records[0].Batch.Validate()); id != v1.DigestMismatch {
				t.Fatalf("corrupted batch validation = %s", id)
			}
			env.Owners[i].Records, err = json.Marshal(records)
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatal("missing unrelated journal")
	})
	check := func() {
		t.Helper()
		if owner, peer, competitor := unavailableOwner(host, ownedSource), unavailableOwner(host, ownedPeer), unavailableOwner(host, ownedCompetitor); owner || peer || !competitor {
			t.Fatalf("unavailable with malformed entry: owner=%t peer=%t competitor=%t", owner, peer, competitor)
		}
		assertServedBy(t, mustCaptureOwned(t, host), ownedHomeA, ownedSource, "1")
		if !vehicleCurrent(t, host, ownedHomeA, "vehicle.first") {
			t.Fatal("the healthy peer lost its resource")
		}
		if snapshot, ok := host.svc.committed(ownedHomeB); ok && len(snapshot.Resources) != 0 {
			t.Fatalf("the malformed publication added resources: %+v", snapshot.Resources)
		}
	}
	check()
	for range 2 {
		before := evidenceCheckpointPosition(host)
		for range recoveryTail + 1 {
			mustSend(t, ctx, openOwned(t, host, ownedPeer), false, v1.PublicationBatch{AssetID: ownedHomeA, SourceID: ownedPeer})
		}
		host = reopenCompactedEvidence(t, host, state, before)
		check()
	}
}
