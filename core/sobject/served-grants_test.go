package sobject

import (
	"slices"
	"testing"
)

// TestSettleServedGrantsAfterRemoval removes a creator and a writer from a
// shared object with two key epochs, then serves the state as the Cloud does:
// with the older epoch as it was before the removal.
func TestSettleServedGrantsAfterRemoval(t *testing.T) {
	// The creator grants two epochs to a second owner, a reader and a writer.
	ctx := t.Context()
	peers := createMockPeers(t, 4)
	keys := mustPrivKeys(t, peers)
	initial, genesis := newTestSOState(t, peers,
		SOParticipantRole_SOParticipantRole_OWNER,
		SOParticipantRole_SOParticipantRole_OWNER,
		SOParticipantRole_SOParticipantRole_READER,
	)
	_, epoch, err := RotateTransformKey(keys[0], mockSharedObjectID, initial.GetConfig().GetParticipants(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	initial.SetKeyEpoch(epoch)
	ids := make([]string, len(peers))
	for i, p := range peers {
		ids[i] = p.GetPeerID().String()
	}

	// The second owner removes the creator and the writer.
	host, state := newLeaveTestHost(t, initial.GetConfig(), genesis)
	*state = initial.CloneVT()
	if _, err := RemoveSOParticipants(ctx, host, []string{ids[0], ids[3]}, keys[1], nil); err != nil {
		t.Fatal(err)
	}
	remover := *state

	// serve returns the removal's state with the first n epochs unchanged.
	serve := func(n int) *SOState {
		served := remover.Clone()
		for _, held := range initial.GetKeyEpochs()[:n] {
			served.SetKeyEpoch(held.CloneVT())
		}
		if served.Validate(mockSharedObjectID) == nil {
			t.Fatal("the served state holds no grant of a former reader")
		}
		return served
	}

	// settle settles served against held and requires a valid state.
	settle := func(served, held *SOState) {
		t.Helper()
		if err := served.SettleServedGrants(held); err != nil {
			t.Fatal(err)
		}
		if err := served.Validate(mockSharedObjectID); err != nil {
			t.Fatal(err)
		}
	}

	// The remover keeps the grants it wrapped again, all with authority.
	served := serve(1)
	settle(served, remover)
	if err := served.ValidateAuthority(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}
	if !served.EqualVT(remover) {
		t.Fatal("the remover lost a grant it had wrapped again")
	}

	// A reader that held the older epoch still opens its key.
	served = serve(1)
	settle(served, initial)
	grant := served.GetKeyEpoch(0).FindGrant(ids[2])
	if grant == nil {
		t.Fatal("the reader lost its grant to the older epoch")
	}
	if _, err := grant.DecryptInnerData(keys[2], mockSharedObjectID); err != nil {
		t.Fatal(err)
	}

	// A replica that has the grants the remover wrapped again keeps them when
	// the served state settles without them, but takes no epoch from a rotation
	// the served state lacks.
	served = serve(1)
	settle(served, nil)
	if err := served.MergeKeyEpochs(mockSharedObjectID, remover.GrantsMissingFrom(served)); err != nil {
		t.Fatal(err)
	}
	if !served.EqualVT(remover) {
		t.Fatal("the replica lost a grant the remover had wrapped again")
	}
	rotated := remover.Clone()
	_, extra, err := RotateTransformKey(keys[1], mockSharedObjectID, remover.GetConfig().GetParticipants(), remover.CurrentKeyEpoch().GetEpoch(), 0)
	if err != nil {
		t.Fatal(err)
	}
	rotated.SetKeyEpoch(extra)
	if missing := rotated.GrantsMissingFrom(served); len(missing) != 0 {
		t.Fatalf("took %d epochs the served state lacks", len(missing))
	}

	// A replica that holds nothing takes no key from the removed creator, also
	// when the removal posted no epoch at all.
	for n := range 2 {
		served = serve(n + 1)
		settle(served, nil)
		if err := served.ValidateAuthority(mockSharedObjectID); err != nil {
			t.Fatal(err)
		}
		if got := len(served.GetKeyEpoch(0).GetGrants()); got != 0 {
			t.Fatalf("kept %d grants of a signer without authority", got)
		}
	}
	if got := len(served.CurrentKeyEpoch().GetGrants()); got != 0 {
		t.Fatalf("kept %d current grants of a signer without authority", got)
	}
}

// TestInviteSnapshotAfterGrantorRemoval installs an invitation whose older key
// epoch was granted by an owner that a removal took out of the config.
func TestInviteSnapshotAfterGrantorRemoval(t *testing.T) {
	// The creator grants an epoch to a second owner, who removes the creator.
	ctx := t.Context()
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	initial, genesis := newTestSOState(t, peers,
		SOParticipantRole_SOParticipantRole_OWNER,
		SOParticipantRole_SOParticipantRole_OWNER,
	)
	host, state := newLeaveTestHost(t, initial.GetConfig(), genesis)
	*state = initial.CloneVT()
	if _, err := RemoveSOParticipants(ctx, host, []string{peers[0].GetPeerID().String()}, keys[1], nil); err != nil {
		t.Fatal(err)
	}

	// The candidate carries the creator's grants in the older epoch.
	candidate := (*state).Clone()
	for _, epoch := range initial.GetKeyEpochs() {
		candidate.SetKeyEpoch(epoch.CloneVT())
	}
	if candidate.ValidateAuthority(mockSharedObjectID) == nil {
		t.Fatal("the candidate holds no grant of the removed owner")
	}
	if err := candidate.SettleServedGrants(nil); err != nil {
		t.Fatal(err)
	}
	if err := candidate.Validate(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}
	if err := candidate.ValidateAuthority(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}
}

// TestRemovalGrantsReaderWithoutGrant removes a writer on a replica whose copy
// of the current key epoch lacks another reader's grant.
func TestRemovalGrantsReaderWithoutGrant(t *testing.T) {
	// The owner holds the current epoch without the reader's grant.
	ctx := t.Context()
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	initial, genesis := newTestSOState(t, peers,
		SOParticipantRole_SOParticipantRole_OWNER,
		SOParticipantRole_SOParticipantRole_READER,
	)
	readerID := peers[1].GetPeerID().String()
	epoch := initial.CurrentKeyEpoch()
	epoch.Grants = slices.DeleteFunc(epoch.Grants, func(grant *SOGrant) bool { return grant.GetPeerId() == readerID })
	host, state := newLeaveTestHost(t, initial.GetConfig(), genesis)
	*state = initial.CloneVT()

	// Removing the writer gives the reader the key again, with authority.
	if _, err := RemoveSOParticipants(ctx, host, []string{peers[2].GetPeerID().String()}, keys[0], nil); err != nil {
		t.Fatal(err)
	}
	grant := (*state).CurrentKeyEpoch().FindGrant(readerID)
	if grant == nil {
		t.Fatal("the removal posts an epoch without the reader's grant")
	}
	if _, err := grant.DecryptInnerData(keys[1], mockSharedObjectID); err != nil {
		t.Fatal(err)
	}
	if err := (*state).ValidateAuthority(mockSharedObjectID); err != nil {
		t.Fatal(err)
	}
}
