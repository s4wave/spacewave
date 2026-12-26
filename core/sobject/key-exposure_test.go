package sobject

import (
	"bytes"
	"context"
	"encoding/hex"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// localKeyHost is a local Space host that retains its config records.
type localKeyHost struct {
	*SOHost
	// states holds the committed state.
	states *ccontainer.CContainer[*SOState]
	// end ends the mount.
	end context.CancelFunc
	// writes counts the committed state writes. Guarded by the state lock.
	writes int
}

// newLocalKeyHost hosts a copy of state for the storage identity priv, whose
// records so far are retained.
func newLocalKeyHost(t *testing.T, state *SOState, priv crypto.PrivKey, retained ...*SOConfigChange) *localKeyHost {
	// Retain records by hash behind the lock the state uses.
	t.Helper()
	lifetime, end := context.WithCancel(t.Context())
	h := &localKeyHost{states: ccontainer.NewCContainer(state.Clone()), end: end}
	entries := make(map[string]*SOConfigChange)
	retain := func(changes []*SOConfigChange) error {
		for _, change := range slices.Concat(changes, AbsorbedConfigChanges(changes)) {
			hash, err := HashSOConfigChange(change)
			if err != nil {
				return err
			}
			entries[hex.EncodeToString(hash)] = change.CloneVT()
		}
		return nil
	}
	if err := retain(retained); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	entry := func(_ context.Context, _ string, head []byte) (*SOConfigChange, error) {
		mu.Lock()
		defer mu.Unlock()
		return entries[hex.EncodeToString(head)], nil
	}

	// Serve and replace the state under one lock.
	watch := func(context.Context, string, func()) (ccontainer.Watchable[*SOState], func(), error) {
		return h.states, func() {}, nil
	}
	lock := func(context.Context, string) (SOStateLock, error) {
		mu.Lock()
		return NewSOStateLock(h.states.GetValue(), func(_ context.Context, next *SOState, changes ...*SOConfigChange) error {
			if err := retain(changes); err != nil {
				return err
			}
			h.writes++
			h.states.SetValue(next)
			return nil
		}, mu.Unlock), nil
	}
	history := func(ctx context.Context, id string, base, target []byte) ([]*SOConfigChange, error) {
		var changes []*SOConfigChange
		for head := target; !bytes.Equal(head, base); {
			change, err := entry(ctx, id, head)
			if err != nil {
				return nil, err
			}
			if change == nil {
				return nil, ErrConfigHistoryUnavailable
			}
			changes = append(changes, change)
			head = change.GetPreviousHash()
		}
		slices.Reverse(changes)
		return changes, nil
	}
	h.SOHost = NewSOHost(t.Context(), watch, lock, mockSharedObjectID, &SOHostSyncFuncs{
		Entry:          entry,
		History:        history,
		LocalAuthority: &SOLocalAuthority{PrivKey: priv, Lifetime: lifetime},
	})
	return h
}

// record returns the retained record of the host's config head.
func (h *localKeyHost) record(t *testing.T) *SOConfigChange {
	t.Helper()
	entry, err := h.ReadConfigEntry(t.Context(), h.states.GetValue().GetConfig().GetConfigChainHash())
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

// peerID returns the peer of priv.
func (h *localKeyHost) peerID(t *testing.T, priv crypto.PrivKey) peer.ID {
	t.Helper()
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// wantExposure fails unless the host's current key has the exposure want.
func (h *localKeyHost) wantExposure(t *testing.T, want SOKeyExposure) {
	t.Helper()
	got, err := h.KeyExposure(t.Context(), h.states.GetValue())
	if err != nil || got != want {
		t.Fatalf("key exposure %v, %v; want %v", got, err, want)
	}
}

// removeWithoutRotation commits at host, as owner, the removal of peerID as a
// build that does not replace the key does.
func removeWithoutRotation(t *testing.T, host *localKeyHost, owner crypto.PrivKey, peerID string) {
	t.Helper()
	authority := host.syncFuncs.LocalAuthority
	host.syncFuncs.LocalAuthority = nil
	defer func() { host.syncFuncs.LocalAuthority = authority }()
	if removed, err := RemoveSOParticipant(t.Context(), host.SOHost, peerID, owner, nil); err != nil || !removed {
		t.Fatalf("removal: %v, %v", removed, err)
	}
}

// opensOperation reports whether the grant that priv holds in before opens the
// data of op, as a removed peer with a copy of the ciphertext would try.
func opensOperation(t *testing.T, before *SOState, priv crypto.PrivKey, op *SOOperation) bool {
	t.Helper()
	inner := mustInner(t, op)
	handle := testHandle(t, before, priv)
	for _, epoch := range before.GetKeyEpochs() {
		xfrm, err := handle.epochTransformer(epoch.GetEpoch())
		if err != nil {
			t.Fatal(err)
		}
		if data, err := xfrm.DecodeBlock(slices.Clone(inner.GetOpData())); err == nil && bytes.Equal(data, []byte("after removal")) {
			return true
		}
	}
	return false
}

// TestRemovalReplacesLocalKey checks that removing a reader, or taking its
// leave request, commits the removal and a fresh key epoch in one write, that
// the removed reader holds no grant of it, and that no key it held opens what
// is written afterwards.
func TestRemovalReplacesLocalKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(t *testing.T, host *SOHost, owner, member crypto.PrivKey) error
	}{
		{"removed", func(t *testing.T, host *SOHost, owner, member crypto.PrivKey) error {
			_, err := RemoveSOParticipant(t.Context(), host, mustPeerID(t, member).String(), owner, nil)
			return err
		}},
		{"left", func(t *testing.T, host *SOHost, owner, member crypto.PrivKey) error {
			state, err := host.GetHostState(t.Context())
			if err != nil {
				return err
			}
			request, err := BuildSOLeaveRequest(mockSharedObjectID, state.GetConfig().GetConfigChainHash(), member)
			if err != nil {
				return err
			}
			_, err = LeaveSOParticipants(t.Context(), host, owner, request)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Host a Space with an owner, a writer that stays and one that goes.
			peers := createMockPeers(t, 3)
			keys := mustPrivKeys(t, peers)
			before, genesis := newTestSOState(t, peers)
			host := newLocalKeyHost(t, before, keys[0], genesis)
			if err := tc.remove(t, host.SOHost, keys[0], keys[2]); err != nil {
				t.Fatal(err)
			}

			// One write carries both, and the key belongs to the new config.
			state := host.states.GetValue()
			if host.writes != 1 {
				t.Fatalf("the removal took %d writes", host.writes)
			}
			epoch := state.CurrentKeyEpoch()
			if epoch.GetConfigChainSeqno() != 1 || epoch.GetEpoch()>>16 != 1 {
				t.Fatalf("current epoch %d was issued under config %d", epoch.GetEpoch(), epoch.GetConfigChainSeqno())
			}
			for i, want := range []bool{true, true, false} {
				if got := epoch.FindGrant(peers[i].GetPeerID().String()) != nil; got != want {
					t.Fatalf("peer %d granted: %v", i, got)
				}
			}
			if err := state.Validate(mockSharedObjectID); err != nil {
				t.Fatal(err)
			}
			host.wantExposure(t, SOKeyFresh)

			// A later write opens for the remaining writer only.
			le := logrus.New().WithField("test", t.Name())
			if _, _, err := host.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], []byte("after removal")); err != nil {
				t.Fatal(err)
			}
			state = host.states.GetValue()
			if len(state.GetOps()) != 1 {
				t.Fatalf("state holds %d operations", len(state.GetOps()))
			}
			if !opensOperation(t, state, keys[1], state.GetOps()[0]) {
				t.Fatal("the remaining writer cannot read the write")
			}
			if opensOperation(t, before, keys[2], state.GetOps()[0]) {
				t.Fatal("the removed writer reads a write made after its removal")
			}
		})
	}
}

// TestExposedKeyHoldsWrites checks that a device that learns of a removal
// without a new key holds its writes, but not its acknowledgments, until the
// epoch arrives, and that a held write ends with the mount.
func TestExposedKeyHoldsWrites(t *testing.T) {
	// Owner A removes C on a build that keeps the key.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	state, genesis := newTestSOState(t, peers)
	a := newLocalKeyHost(t, state, keys[0], genesis)
	b := newLocalKeyHost(t, state, keys[1], genesis)
	removeWithoutRotation(t, a, keys[0], peers[2].GetPeerID().String())
	a.wantExposure(t, SOKeyExposed)

	// B takes the removal and acknowledges it.
	pull := func(changes ...*SOConfigChange) {
		t.Helper()
		if err := b.ImportPeerSnapshot(t.Context(), a.states.GetValue(), changes, peers[1].GetPeerID(), nil); err != nil {
			t.Fatal(err)
		}
	}
	pull(a.record(t))
	b.wantExposure(t, SOKeyExposed)
	le := logrus.New().WithField("test", t.Name())
	if _, _, err := b.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[1], nil); err != nil {
		t.Fatalf("acknowledgment: %v", err)
	}

	// B's write and group of writes wait, and store nothing.
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, _, err := b.AddLocalOperation(short, le, testStepFactorySet(), keys[1], []byte("after removal")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write with an exposed key: %v", err)
	}
	group := &GroupedOperation{Encode: func() ([]byte, error) { return []byte("grouped"), nil }}
	b.AddLocalOperations(short, le, testStepFactorySet(), keys[1], []*GroupedOperation{group})
	if !errors.Is(group.Err, context.DeadlineExceeded) {
		t.Fatalf("grouped write with an exposed key: %v", group.Err)
	}
	if n := len(b.states.GetValue().GetOps()); n != 1 {
		t.Fatalf("state holds %d operations; want the acknowledgment", n)
	}

	// A write that waits lands under the new key once it arrives.
	wrote := make(chan error, 1)
	go func() {
		_, _, err := b.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[1], []byte("after removal"))
		wrote <- err
	}()
	epoch, err := RotateSOHostKeyEpoch(t.Context(), a.SOHost, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	pull()
	if err := <-wrote; err != nil {
		t.Fatalf("held write: %v", err)
	}
	for _, op := range b.states.GetValue().GetOps() {
		if inner := mustInner(t, op); len(inner.GetOpData()) != 0 && inner.GetKeyEpoch() != epoch.GetEpoch() {
			t.Fatalf("held write used epoch %d; want %d", inner.GetKeyEpoch(), epoch.GetEpoch())
		}
	}

	// A write held at the end of the mount reports that nothing was written.
	late := newLocalKeyHost(t, state, keys[0], genesis)
	removeWithoutRotation(t, late, keys[0], peers[2].GetPeerID().String())
	late.end()
	if _, _, err := late.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], []byte("late")); !errors.Is(err, ErrMountReloading) {
		t.Fatalf("write at the end of the mount: %v", err)
	}
}

// TestExposedKeyHoldsCheckpoint checks that the checkpointer signs no
// checkpoint while a removed reader holds the key it would encrypt with, also
// when the removal lands after the driver checked, and signs one once the key
// is replaced.
func TestExposedKeyHoldsCheckpoint(t *testing.T) {
	// The sole writer left after a removal holds enough stable operations.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, genesis := newTestSOState(t, peers)
	host := newLocalKeyHost(t, state, keys[0], genesis)
	le := logrus.New().WithField("test", t.Name())
	removeWithoutRotation(t, host, keys[0], peers[1].GetPeerID().String())
	exposed := host.states.GetValue().Clone()
	for range MinCheckpointOperations + 1 {
		writeTestOp(t, exposed, keys[0], "edit")
	}
	host.states.SetValue(exposed)

	// The driver skips the checkpoint, and the locked step refuses it.
	so := &testDriverSharedObject{peerID: peers[0].GetPeerID()}
	checkpointer := NewBodyCheckpointer(host.SOHost, keys[0], testStepFactorySet(), 0)
	driver := NewBodyDriver(le, so, &testBody{hashed: true}, nil, checkpointer)
	if err := driver.Step(t.Context(), testHandle(t, exposed, keys[0], genesis, host.record(t))); err != nil {
		t.Fatal(err)
	}
	if driver.storing {
		t.Fatal("the driver started a checkpoint with an exposed key")
	}
	prefix := mustOperationSet(t, exposed).StablePoint(exposed.GetConfig().TrimRoster())
	if err := checkpointer.adoptHeld(t.Context(), le, so, prefix, nil, []byte("state"), 0); !errors.Is(err, errCheckpointStale) {
		t.Fatalf("checkpoint with an exposed key: %v", err)
	}

	// The new key lifts it.
	epoch, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	host.wantExposure(t, SOKeyFresh)
	if err := checkpointer.adoptHeld(t.Context(), le, so, prefix, nil, []byte("state"), 0); err != nil {
		t.Fatal(err)
	}
	inner, err := host.states.GetValue().GetCheckpointInner()
	if err != nil || inner.GetHeight() != 1 || inner.GetKeyEpoch() != epoch.GetEpoch() {
		t.Fatalf("checkpoint %d under epoch %d: %v", inner.GetHeight(), inner.GetKeyEpoch(), err)
	}
}

// TestFullEpochListKeepsRemoval checks that a removal commits when the new key
// does not fit the epoch list, and that the key it leaves holds writes.
func TestFullEpochListKeepsRemoval(t *testing.T) {
	// Fill the epoch list until less than one more grant fits. The new epoch
	// needs three, and the removal frees one.
	peers := createMockPeers(t, 4)
	keys := mustPrivKeys(t, peers)
	state, genesis := newTestSOState(t, peers)
	last := state.GetKeyEpochs()[0].CloneVT()
	last.Epoch = 1 << 15
	room := MaxKeyEpochsBytes - KeyEpochsSize(state.GetKeyEpochs()) - KeyEpochsSize([]*SOKeyEpoch{last})
	grant := state.GetKeyEpochs()[0].FindGrant(peers[0].GetPeerID().String())
	for n := uint64(1); ; n++ {
		epoch := &SOKeyEpoch{Epoch: n, Grants: []*SOGrant{grant}}
		if room -= KeyEpochsSize([]*SOKeyEpoch{epoch}); room < 0 {
			break
		}
		state.KeyEpochs = append(state.KeyEpochs, epoch)
	}
	state.KeyEpochs = append(state.KeyEpochs, last)
	host := newLocalKeyHost(t, state, keys[0], genesis)

	// The removal commits without a new epoch.
	if removed, err := RemoveSOParticipant(t.Context(), host.SOHost, peers[3].GetPeerID().String(), keys[0], nil); err != nil || !removed {
		t.Fatalf("removal: %v, %v", removed, err)
	}
	held := host.states.GetValue()
	if len(held.GetConfig().GetParticipants()) != 3 || len(held.GetKeyEpochs()) != len(state.GetKeyEpochs()) {
		t.Fatalf("state has %d participants and %d epochs", len(held.GetConfig().GetParticipants()), len(held.GetKeyEpochs()))
	}
	host.wantExposure(t, SOKeyExposed)

	// A rotation says why, and a write waits.
	if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, keys[0]); !errors.Is(err, ErrMaxSizeExceeded) {
		t.Fatalf("rotation: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	le := logrus.New().WithField("test", t.Name())
	if _, _, err := host.AddLocalOperation(ctx, le, testStepFactorySet(), keys[0], []byte("edit")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("write: %v", err)
	}
}

// TestMergeExposesKeyOfOtherBranch checks that an epoch a second owner issued
// before it learned of a removal counts as exposed after the merge, and that
// the owner that signed the merge replaces it.
func TestMergeExposesKeyOfOtherBranch(t *testing.T) {
	// Owners A and B work apart. A removes C, and B, who still lists C,
	// changes the roster twice and rotates.
	peers := createMockPeers(t, 4)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	ids := make([]string, len(peers))
	for i, p := range peers {
		ids[i] = p.GetPeerID().String()
	}
	a := newLocalKeyHost(t, state, keys[0], genesis)
	b := newLocalKeyHost(t, state, keys[1], genesis)
	if _, err := RemoveSOParticipant(t.Context(), a.SOHost, ids[2], keys[0], nil); err != nil {
		t.Fatal(err)
	}
	var branch []*SOConfigChange
	for _, dropped := range [][]string{ids[3:], nil} {
		if _, err := SetSORoster(t.Context(), b.SOHost, dropped, keys[1]); err != nil {
			t.Fatal(err)
		}
		branch = append(branch, b.record(t))
	}
	other, err := RotateSOHostKeyEpoch(t.Context(), b.SOHost, keys[1])
	if err != nil {
		t.Fatal(err)
	}
	if other.FindGrant(ids[2]) == nil {
		t.Fatal("B's epoch does not grant C")
	}

	// A merges B's longer branch. C stays out and holds the newest key.
	cursor := genesisHash(t, genesis)
	if err := a.MergePeerBranch(t.Context(), b.states.GetValue(), cursor, branch, keys[0], nil); err != nil {
		t.Fatal(err)
	}
	merged := a.states.GetValue()
	if merged.CurrentKeyEpoch().GetEpoch() != other.GetEpoch() || merged.GetConfig().GetParticipantRole(ids[2]) != SOParticipantRole_SOParticipantRole_UNKNOWN {
		t.Fatalf("merged state has epoch %d and C as %v", merged.CurrentKeyEpoch().GetEpoch(), merged.GetConfig().GetParticipantRole(ids[2]))
	}
	a.wantExposure(t, SOKeyExposed)

	// A signed the merge, so A issues the next key.
	epoch, err := RotateSOHostKeyEpoch(t.Context(), a.SOHost, keys[0])
	if err != nil {
		t.Fatal(err)
	}
	if epoch.FindGrant(ids[2]) != nil || epoch.FindGrant(ids[1]) == nil {
		t.Fatal("the new key does not go to the merged readers")
	}
	a.wantExposure(t, SOKeyFresh)
}

// TestMergeExposesKeyOfAbsorbedBranch checks that an epoch issued on the branch
// a merge absorbs counts as exposed when the winning branch had removed one of
// its readers, although no record of the winning branch lists that reader.
func TestMergeExposesKeyOfAbsorbedBranch(t *testing.T) {
	// A changes the roster and rotates while it still lists C.
	peers := createMockPeers(t, 4)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	c, d := peers[2].GetPeerID().String(), peers[3].GetPeerID().String()
	a := newLocalKeyHost(t, state, keys[0], genesis)
	b := newLocalKeyHost(t, state, keys[1], genesis)
	if _, err := SetSORoster(t.Context(), a.SOHost, []string{d}, keys[0]); err != nil {
		t.Fatal(err)
	}
	epoch, err := RotateSOHostKeyEpoch(t.Context(), a.SOHost, keys[0])
	if err != nil {
		t.Fatal(err)
	}

	// Apart, B removes C on a build that keeps the key, on a longer branch.
	removeWithoutRotation(t, b, keys[1], c)
	branch := []*SOConfigChange{b.record(t)}
	if _, err := SetSORoster(t.Context(), b.SOHost, []string{d}, keys[1]); err != nil {
		t.Fatal(err)
	}
	branch = append(branch, b.record(t))

	// A merges B's branch and keeps its own epoch as the newest.
	if err := a.MergePeerBranch(t.Context(), b.states.GetValue(), genesisHash(t, genesis), branch, keys[0], nil); err != nil {
		t.Fatal(err)
	}
	if got := a.states.GetValue().CurrentKeyEpoch().GetEpoch(); got != epoch.GetEpoch() {
		t.Fatalf("merged state has epoch %d; want %d", got, epoch.GetEpoch())
	}
	a.wantExposure(t, SOKeyExposed)
}

// genesisHash returns the config head genesis produced.
func genesisHash(t *testing.T, genesis *SOConfigChange) []byte {
	t.Helper()
	hash, err := HashSOConfigChange(genesis)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

// TestKeyExposureWithoutRecords checks that missing records leave the exposure
// open rather than fresh, and that this holds no write.
func TestKeyExposureWithoutRecords(t *testing.T) {
	// Change the config twice on a host that lost the record between.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	host := newLocalKeyHost(t, state, keys[0])
	if _, err := SetSORoster(t.Context(), host.SOHost, []string{peers[1].GetPeerID().String()}, keys[0]); err != nil {
		t.Fatal(err)
	}
	host.wantExposure(t, SOKeyUnproven)
	le := logrus.New().WithField("test", t.Name())
	if _, _, err := host.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], []byte("edit")); err != nil {
		t.Fatal(err)
	}

	// A new key settles it.
	if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, keys[0]); err != nil {
		t.Fatal(err)
	}
	host.wantExposure(t, SOKeyFresh)
}

// TestImportRefusesSecondKeyForEpoch checks that a state with another key for
// a held epoch number is refused whole in either order, that a grant of the
// same key sealed again is not, and that an epoch the local peer cannot
// compare leaves the held one as it was.
func TestImportRefusesSecondKeyForEpoch(t *testing.T) {
	// Two owners issue epoch 7 with different keys.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	base, genesis := newTestSOState(t, peers, owner, owner)
	issue := func(signer crypto.PrivKey, epoch uint64) *SOState {
		t.Helper()
		state := base.Clone()
		_, next, err := PlanOwnerKeyRotation(signer, nil, mockSharedObjectID, state.GetConfig(), epoch-1)
		if err != nil {
			t.Fatal(err)
		}
		if err := addLocalEpoch(mockSharedObjectID, state, next); err != nil {
			t.Fatal(err)
		}
		return state
	}
	first, second := issue(keys[0], 7), issue(keys[1], 7)

	// The third peer keeps whichever it holds, with an edit of the other
	// owner left out too.
	for _, order := range [][2]*SOState{{first, second}, {second, first}} {
		host := newLocalKeyHost(t, order[0], keys[2], genesis)
		held := host.states.GetValue()
		incoming := order[1].Clone()
		writeTestOp(t, incoming, keys[1], "other key")
		if err := host.ImportPeerSnapshot(t.Context(), incoming, nil, peers[2].GetPeerID(), nil); !errors.Is(err, ErrKeyEpochConflict) {
			t.Fatalf("import of a second key: %v", err)
		}
		if host.states.GetValue() != held {
			t.Fatal("the refused import changed the state")
		}
	}

	// The same key sealed again for every reader merges.
	inner, err := first.CurrentKeyEpoch().FindGrant(peers[0].GetPeerID().String()).DecryptInnerData(keys[0], mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	resealed := first.CloneVT()
	for i, grant := range resealed.CurrentKeyEpoch().GetGrants() {
		resealed.CurrentKeyEpoch().Grants[i], err = encryptGrantForPeerID(keys[0], nil, grant.GetPeerId(), mockSharedObjectID, inner)
		if err != nil {
			t.Fatal(err)
		}
	}
	host := newLocalKeyHost(t, first, keys[2], genesis)
	if err := host.ImportPeerSnapshot(t.Context(), resealed, nil, peers[2].GetPeerID(), nil); err != nil {
		t.Fatalf("import of the same key: %v", err)
	}

	// A peer whose held epoch lacks its own grant cannot compare the keys, so
	// that epoch stays too.
	ungranted := first.CloneVT()
	current := ungranted.CurrentKeyEpoch()
	current.Grants = slices.DeleteFunc(current.Grants, func(g *SOGrant) bool { return g.GetPeerId() == peers[2].GetPeerID().String() })
	blind := newLocalKeyHost(t, ungranted, keys[2], genesis)
	if err := blind.ImportPeerSnapshot(t.Context(), second, nil, peers[2].GetPeerID(), nil); err != nil {
		t.Fatal(err)
	}
	if !blind.states.GetValue().CurrentKeyEpoch().EqualVT(current) {
		t.Fatal("a second key entered the held epoch")
	}

	// Its own grant still arrives with the grants it holds.
	if err := blind.ImportPeerSnapshot(t.Context(), first, nil, peers[2].GetPeerID(), nil); err != nil {
		t.Fatal(err)
	}
	if blind.states.GetValue().CurrentKeyEpoch().FindGrant(peers[2].GetPeerID().String()) == nil {
		t.Fatal("the missing grant did not merge")
	}

	// Without a grant to compare, the held epoch stays and the rest merges.
	hidden := second.CloneVT()
	epoch := hidden.CurrentKeyEpoch()
	epoch.Grants = slices.DeleteFunc(epoch.Grants, func(g *SOGrant) bool { return g.GetPeerId() == peers[2].GetPeerID().String() })
	writeTestOp(t, hidden, keys[1], "other key")
	if err := host.ImportPeerSnapshot(t.Context(), hidden, nil, peers[2].GetPeerID(), nil); err != nil {
		t.Fatal(err)
	}
	if state := host.states.GetValue(); !state.CurrentKeyEpoch().EqualVT(first.CurrentKeyEpoch()) || len(state.GetOps()) != 1 {
		t.Fatalf("the hidden epoch changed the held one, or %d operations merged", len(state.GetOps()))
	}
}

// TestPriorLocalEpoch checks where a local Space's epoch numbers start, that
// they stay in the config's range and that they never wrap.
func TestPriorLocalEpoch(t *testing.T) {
	// hash ends in the bytes 0x01 0x02 in network order.
	hash := append(make([]byte, 30), 1, 2)
	for _, tc := range []struct {
		name    string
		seqno   uint64
		hash    []byte
		current uint64
		want    uint64
		err     error
	}{
		{"genesis has no offset", 0, hash, 0, 1, nil},
		{"offset by the hash", 1, hash, 0, 65536 + 258, nil},
		{"after the newest", 1, hash, 65536 + 300, 65536 + 301, nil},
		{"last of the range", 1, hash, 2*65536 - 2, 2*65536 - 1, nil},
		{"range used up", 1, hash, 2*65536 - 1, 0, ErrKeyEpochsUsedUp},
		{"newer than the config", 1, hash, 9 * 65536, 0, ErrKeyEpochsUsedUp},
		{"no wrap", 1<<48 - 1, hash, 0, 0, ErrKeyEpochsUsedUp},
		{"newest is the last number", 1, hash, ^uint64(0), 0, ErrKeyEpochsUsedUp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &SOState{
				Config:    &SharedObjectConfig{ConfigChainSeqno: tc.seqno, ConfigChainHash: tc.hash},
				KeyEpochs: []*SOKeyEpoch{{Epoch: tc.current}},
			}
			prior, err := priorLocalEpoch(state)
			if !errors.Is(err, tc.err) || err == nil && prior+1 != tc.want {
				t.Fatalf("next epoch %d, %v; want %d, %v", prior+1, err, tc.want, tc.err)
			}
		})
	}
}

// TestSignerOfHeadIssuesEpochs checks that, of two paired owners, only the one
// that signed the held config rotates the key, and that this moves with the
// next config change.
func TestSignerOfHeadIssuesEpochs(t *testing.T) {
	// Owner A signed the genesis.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	host := newLocalKeyHost(t, state, keys[0], genesis)
	want := func(issuer, other crypto.PrivKey) {
		t.Helper()
		if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, other); !errors.Is(err, ErrKeyRotationShared) {
			t.Fatalf("rotation by the other owner: %v", err)
		}
		if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, issuer); err != nil {
			t.Fatalf("rotation by the signer: %v", err)
		}
	}
	want(keys[0], keys[1])

	// B changes the roster, and issues from there.
	if _, err := SetSORoster(t.Context(), host.SOHost, []string{peers[2].GetPeerID().String()}, keys[1]); err != nil {
		t.Fatal(err)
	}
	want(keys[1], keys[0])
}

// TestSessionSignerLeavesEpochToItsDevice checks that a departure which a
// device commits with its Session's key leaves the next key to the storage
// identity of that device, and to no other owner.
func TestSessionSignerLeavesEpochToItsDevice(t *testing.T) {
	// Owner A shares a Space with owner B, and with a Session and the storage
	// identity of one more device.
	peers := createMockPeers(t, 4)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	host := newLocalKeyHost(t, state, keys[3], genesis)
	session := peers[2].GetPeerID()

	// A hands over to the Session, which commits A's departure.
	request, err := BuildSOLeaveRequest(mockSharedObjectID, state.GetConfig().GetConfigChainHash(), keys[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TransferSOOwnership(t.Context(), host.SOHost, keys[0], session.String(), request); err != nil {
		t.Fatal(err)
	}
	if done, err := CompleteSOOwnershipTransfer(t.Context(), host.SOHost, keys[2], peers[3].GetPeerID().String()); err != nil || !done {
		t.Fatalf("departure: %v, %v", done, err)
	}
	host.wantExposure(t, SOKeyExposed)

	// B leaves the key alone, and so does the device before it knows the
	// Session as its own.
	for _, key := range []crypto.PrivKey{keys[1], keys[3]} {
		if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, key); !errors.Is(err, ErrKeyRotationShared) {
			t.Fatalf("rotation by another owner: %v", err)
		}
	}

	// The device replaces the key.
	if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, keys[3], session); err != nil {
		t.Fatalf("rotation by the Session's device: %v", err)
	}
	host.wantExposure(t, SOKeyFresh)
}

// TestRecoveredConfigHasOneIssuer checks that a config which no owner signed,
// as a quorum recovery leaves one, gives its epochs to the device that holds
// the checkpointer's key, whether as its storage identity or as its Session.
func TestRecoveredConfigHasOneIssuer(t *testing.T) {
	for _, tc := range []struct {
		name string
		// issuer is the index of the storage identity that issues, and own
		// those of its Sessions.
		issuer int
		own    []int
	}{
		{"storage identity", 0, nil},
		{"own Session", 1, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Host three owners and a reader with a recovery envelope.
			peers := createMockPeers(t, 4)
			keys := mustPrivKeys(t, peers)
			state, genesis, shares, err := BuildGenesisSOStateWithRecovery(nil, testStepFactorySet(), mockSharedObjectID, keys[0], []byte("initial"))
			if err != nil {
				t.Fatal(err)
			}
			host := newLocalKeyHost(t, state, keys[tc.issuer], genesis)
			for i, role := range []SOParticipantRole{
				SOParticipantRole_SOParticipantRole_OWNER,
				SOParticipantRole_SOParticipantRole_OWNER,
				SOParticipantRole_SOParticipantRole_READER,
			} {
				if _, _, _, err := AddSOParticipant(t.Context(), host.SOHost, mockSharedObjectID, keys[0], peers[0].GetPeerID().String(), peers[i+1].GetPeerID().String(), keys[i+1].GetPublic(), role, "", "", nil); err != nil {
					t.Fatal(err)
				}
			}

			// The recovery key removes the reader.
			res, err := RecoverSOQuorum(t.Context(), host.SOHost, shares[:2], []string{peers[3].GetPeerID().String()}, SOControl_SO_CONTROL_OWNER)
			if err != nil || !res.Recovered {
				t.Fatalf("recovery: %+v, %v", res, err)
			}
			host.wantExposure(t, SOKeyExposed)

			// Only the issuing device replaces the key.
			var own []peer.ID
			for _, i := range tc.own {
				own = append(own, peers[i].GetPeerID())
			}
			for i, key := range keys[:3] {
				if i == tc.issuer || slices.Contains(tc.own, i) {
					continue
				}
				if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, key); !errors.Is(err, ErrKeyRotationShared) {
					t.Fatalf("rotation by owner %d: %v", i, err)
				}
			}
			if _, err := RotateSOHostKeyEpoch(t.Context(), host.SOHost, keys[tc.issuer], own...); err != nil {
				t.Fatalf("rotation by the issuer: %v", err)
			}
			host.wantExposure(t, SOKeyFresh)
			if host.states.GetValue().CurrentKeyEpoch().FindGrant(peers[3].GetPeerID().String()) != nil {
				t.Fatal("the removed reader received the new key")
			}
		})
	}
}
