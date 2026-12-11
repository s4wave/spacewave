package provider_local_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/net/peer"
)

// targetedInvite is an owner's shared object holding a one-use writer invite
// that references an independent reader session.
type targetedInvite struct {
	reader        *provider_local.ProviderAccount
	readerSession session.Session
	host          sobject.InviteHost
	invite        *sobject.SOInviteMessage
}

// newTargetedInvite mounts the owner account and an independent reader account
// and session, then invites the reader's session for one use.
func newTargetedInvite(ctx context.Context, t *testing.T) *targetedInvite {
	t.Helper()
	tb, _, owner, ownerSession, releaseOwner := setupProviderAndSession(ctx, t)
	t.Cleanup(releaseOwner)
	rawProvider, providerRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(providerRef.Release)
	local := rawProvider.(*provider_local.Provider)
	readerRef, err := local.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	rawReader, releaseReader, err := local.AccessProviderAccount(ctx, readerRef.GetProviderResourceRef().GetProviderAccountId(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseReader)
	reader := rawReader.(*provider_local.ProviderAccount)
	readerSession, releaseSession, err := reader.MountSession(ctx, readerRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSession)

	// Invite the reader's session to the owner's shared object for one use.
	meta, err := space.NewSharedObjectMeta(targetedInviteSpaceName)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := owner.CreateSharedObject(ctx, "redeem-again", meta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	object, releaseObject, err := owner.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseObject)
	host := object.(sobject.InviteHost)
	invite, err := host.CreateSOInviteOp(ctx, host.GetPrivKey(), "local", &sobject.SOInvite{Role: sobject.SOParticipantRole_SOParticipantRole_WRITER, TargetPeerId: readerSession.GetPeerId().String(), MaxUses: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.PrepareDirectInvite(ctx, ownerSession.GetPrivKey(), host.GetPrivKey(), invite); err != nil {
		t.Fatal(err)
	}
	return &targetedInvite{reader: reader, readerSession: readerSession, host: host, invite: invite}
}

// targetedInviteSpaceName is the name the owner gives the invited Space.
const targetedInviteSpaceName = "Planner ensemble"

// TestTargetedInviteRedeemedAgain proves an enrolled peer redeems its used,
// then revoked, invite again for the same grant without counting a use, and
// lists the joined Space under the owner's name.
func TestTargetedInviteRedeemedAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f := newTargetedInvite(ctx, t)

	// Redeem the invite, then redeem it again as a canceled enrollment would.
	first, err := f.reader.JoinViaInvite(ctx, f.readerSession.GetPrivKey(), f.invite, "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.reader.JoinViaInvite(ctx, f.readerSession.GetPrivKey(), f.invite, "")
	if err != nil {
		t.Fatalf("redeem a used targeted invite again: %v", err)
	}
	if again.Grant == nil || again.SharedObjectID != first.SharedObjectID {
		t.Fatal("repeat redemption did not return the grant of the first")
	}
	if again.Grant.GetPeerId() != first.Grant.GetPeerId() {
		t.Fatalf("repeat grant peer = %q, want %q", again.Grant.GetPeerId(), first.Grant.GetPeerId())
	}
	if first.Outcome != sobject.SOParticipantAddOutcome_SOParticipantAddOutcome_ADDED || again.Outcome != sobject.SOParticipantAddOutcome_SOParticipantAddOutcome_UNCHANGED {
		t.Fatalf("outcomes = %v then %v, want added then unchanged", first.Outcome, again.Outcome)
	}

	// The reader lists the joined Space under the owner's name.
	spaces, err := space.FilterSharedObjectList(f.reader.GetSharedObjectList().GetSharedObjects(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var listed string
	for _, sp := range spaces {
		if sp.GetEntry().GetRef().GetProviderResourceRef().GetId() == first.SharedObjectID {
			listed = sp.GetSpaceMeta().GetName()
		}
	}
	if listed != targetedInviteSpaceName {
		t.Fatalf("joined Space listed as %q, want %q", listed, targetedInviteSpaceName)
	}

	// The owner revokes the invite after admitting the peer, as a Device's
	// grant may be, and the peer's repeat still receives its grant.
	if err := f.host.GetSOHost().RevokeInvite(ctx, f.host.GetPrivKey(), f.invite.GetInviteId()); err != nil {
		t.Fatal(err)
	}
	revoked, err := f.reader.JoinViaInvite(ctx, f.readerSession.GetPrivKey(), f.invite, "")
	if err != nil {
		t.Fatalf("redeem a revoked invite as an enrolled peer: %v", err)
	}
	if revoked.Grant.GetPeerId() != first.Grant.GetPeerId() {
		t.Fatalf("revoked repeat grant peer = %q, want %q", revoked.Grant.GetPeerId(), first.Grant.GetPeerId())
	}

	// The repeats leave the use count at the first redemption.
	state, err := f.host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if uses := sobject.FindInvite(state, f.invite.GetInviteId()).GetUses(); uses != 1 {
		t.Fatalf("invite uses = %d, want 1", uses)
	}
}

// TestTargetedInviteRefusedAfterRemoval proves removing the named peer closes
// its targeted invite, so it cannot redeem the invite to re-enroll.
func TestTargetedInviteRefusedAfterRemoval(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f := newTargetedInvite(ctx, t)
	if _, err := f.reader.JoinViaInvite(ctx, f.readerSession.GetPrivKey(), f.invite, ""); err != nil {
		t.Fatal(err)
	}

	// The owner removes the named peer from the shared object.
	removed, err := sobject.RemoveSOParticipant(ctx, f.host.GetSOHost(), f.readerSession.GetPeerId().String(), f.host.GetPrivKey(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !removed {
		t.Fatal("named peer was not a participant")
	}
	state, err := f.host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !sobject.FindInvite(state, f.invite.GetInviteId()).GetRevoked() {
		t.Fatal("removal left the named peer's invite live")
	}

	// The repeat redemption is refused.
	_, err = f.reader.JoinViaInvite(ctx, f.readerSession.GetPrivKey(), f.invite, "")
	if err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Fatalf("repeat redemption error = %v, want a revoked invite", err)
	}
}

// TestReaderRedeemsWriterInviteRaised proves a reader that redeems a writer
// invite is raised to writer, since the owner signed the invite at that role,
// and that the redemption spends one use.
func TestReaderRedeemsWriterInviteRaised(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	f := newTargetedInvite(ctx, t)

	// The owner adds the invited session as a reader first.
	readerID := f.readerSession.GetPeerId()
	readerPriv := f.readerSession.GetPrivKey()
	var readerBundle *peer.PeerKeyBundle
	if bpk, ok := readerPriv.(peer.BundlePrivKey); ok {
		readerBundle = bpk.GetKeyBundle()
	}
	ownerID := f.host.(sobject.SharedObject).GetPeerID().String()
	if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, f.host.GetSOHost(), f.invite.GetSharedObjectId(), f.host.GetPrivKey(), ownerID, readerID.String(), readerPriv.GetPublic(), readerBundle, sobject.SOParticipantRole_SOParticipantRole_READER, "", "", nil); err != nil {
		t.Fatal(err)
	}

	// The reader redeems the writer invite and is told it was raised.
	joined, err := f.reader.JoinViaInvite(ctx, f.readerSession.GetPrivKey(), f.invite, "")
	if err != nil {
		t.Fatal(err)
	}
	if joined.Outcome != sobject.SOParticipantAddOutcome_SOParticipantAddOutcome_RAISED || joined.ParticipantRole != sobject.SOParticipantRole_SOParticipantRole_WRITER {
		t.Fatalf("join reply = %v as %v, want raised to writer", joined.Outcome, joined.ParticipantRole)
	}

	// The reader is now a writer and the invite spent one use.
	state, err := f.host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if role := state.GetConfig().GetParticipantRole(readerID.String()); role != sobject.SOParticipantRole_SOParticipantRole_WRITER {
		t.Fatalf("role after redeeming a writer invite = %v, want writer", role)
	}
	if uses := sobject.FindInvite(state, f.invite.GetInviteId()).GetUses(); uses != 1 {
		t.Fatalf("invite uses = %d, want 1", uses)
	}
}
