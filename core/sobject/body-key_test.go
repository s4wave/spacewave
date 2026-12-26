package sobject

import (
	"bytes"
	"errors"
	"testing"
)

// TestBodyKeyFollowsGrants checks that every member derives the same body key
// for an epoch, that another epoch gives another key, and that a removed member
// cannot derive the key of the epoch that replaced its own.
func TestBodyKeyFollowsGrants(t *testing.T) {
	// Host a shared object, then remove the third member.
	ctx := t.Context()
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	before, genesis := newTestSOState(t, peers)
	host := newLocalKeyHost(t, before, keys[0], genesis)
	if _, err := RemoveSOParticipant(ctx, host.SOHost, peers[2].GetPeerID().String(), keys[0], nil); err != nil {
		t.Fatal(err)
	}
	after := host.states.GetValue()
	epoch := after.CurrentKeyEpoch().GetEpoch()

	// The members that stay derive one key, which the snapshot reports current.
	owner, writer := testHandle(t, after, keys[0]), testHandle(t, after, keys[1])
	if got, err := owner.GetKeyEpoch(ctx); err != nil || got != epoch || epoch == 0 {
		t.Fatalf("current epoch = %d, %v, want %d after the removal", got, err, epoch)
	}
	next, err := owner.GetBodyKey(ctx, epoch)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := writer.GetBodyKey(ctx, epoch); err != nil || !bytes.Equal(got, next) {
		t.Fatalf("the members derive different body keys: %v", err)
	}

	// The removed member derives the key of its own epoch and no later one.
	removed := testHandle(t, before, keys[2])
	first, err := removed.GetBodyKey(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, next) {
		t.Fatal("two epochs share a body key")
	}
	if _, err := testHandle(t, after, keys[2]).GetBodyKey(ctx, epoch); !errors.Is(err, ErrKeyEpochUnavailable) {
		t.Fatalf("the removed member's body key = %v, want no grant", err)
	}

	// The same transform under another epoch number gives another key, so a
	// grant that repeats an older transform does not repeat its body key.
	renumbered := before.CloneVT()
	renumbered.KeyEpochs[0].Epoch = 9
	if got, err := testHandle(t, renumbered, keys[2]).GetBodyKey(ctx, 9); err != nil || bytes.Equal(got, first) {
		t.Fatalf("the epoch number does not change the body key: %v", err)
	}
}
