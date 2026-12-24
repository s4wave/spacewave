//go:build !js && !tinygo

package provider_local_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

// TestRendezvousUpdatesOnMountRotationAndUnmount verifies that ProviderAccount
// updates its RendezvousSet on Account settings mount, Space mount, SOKeyEpoch
// rotation (via participant removal), and Space unmount.
func TestRendezvousUpdatesOnMountRotationAndUnmount(t *testing.T) {
	// Start the owner account and a second member account.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, _, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	_, _, _, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()

	// Mount the Account settings SharedObject and verify its ScopeAccount token
	// is published in the account's RendezvousSet.
	acctRef, err := owner.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	acctSO, relAcct, err := owner.MountSharedObject(ctx, acctRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relAcct()
	acctToken := mustCurrentSOToken(ctx, t, acctSO)
	gotAcct, ok := owner.GetRendezvousSet().Match(acctToken)
	if !ok || gotAcct.Scope != rendezvous.ScopeAccount {
		t.Fatalf("account settings token match = (%+v, %v), want ScopeAccount", gotAcct, ok)
	}

	// Create and mount a Space and verify its ScopeSpace token is published.
	spaceRef, err := owner.CreateSharedObject(ctx, "rendezvous-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	spaceID := spaceSO.GetSharedObjectID()
	epoch0Token := mustCurrentSOToken(ctx, t, spaceSO)
	gotSpace, ok := owner.GetRendezvousSet().Match(epoch0Token)
	if !ok || gotSpace.Scope != rendezvous.ScopeSpace || gotSpace.ID != spaceID {
		t.Fatalf("space epoch 0 token match = (%+v, %v), want ScopeSpace %s", gotSpace, ok, spaceID)
	}

	// Add and remove a Space member, then rotate SOKeyEpoch; verify the old
	// epoch token retires and the rotated epoch token matches.
	host := spaceSO.(sobject.InviteHost)
	addReader(ctx, t, spaceSO, host, memberSess)
	if _, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), memberSess.GetPeerId().String(), host.GetPrivKey(), nil); err != nil {
		t.Fatal(err)
	}
	rotateSpaceKeyEpoch(ctx, t, spaceSO, host)
	epoch1Token := mustCurrentSOToken(ctx, t, spaceSO)
	if epoch1Token == epoch0Token {
		t.Fatal("SOKeyEpoch rotation did not produce a distinct rendezvous token")
	}
	waitRendezvousCondition(ctx, t, owner.GetRendezvousSet(), func(set *rendezvous.Set) bool {
		_, oldMatched := set.Match(epoch0Token)
		entry, newMatched := set.Match(epoch1Token)
		return !oldMatched && newMatched && entry.Scope == rendezvous.ScopeSpace && entry.ID == spaceID
	}, "rendezvous set did not rotate from old epoch token to new epoch token")

	// Unmount and remove the Space from the account and verify its token is
	// dropped while the Account settings token remains live.
	relSpace()
	if err := owner.DeleteSharedObject(ctx, spaceID); err != nil {
		t.Fatal(err)
	}
	waitRendezvousCondition(ctx, t, owner.GetRendezvousSet(), func(set *rendezvous.Set) bool {
		_, spaceMatched := set.Match(epoch1Token)
		_, acctMatched := set.Match(acctToken)
		return !spaceMatched && acctMatched
	}, "unmounting Space did not remove its token from rendezvous set")
}

// TestRendezvousWatchSeesEarlierRotation verifies that a mount registers the
// current token when the key rotated between its first read of the state and the
// start of its watch.
func TestRendezvousWatchSeesEarlierRotation(t *testing.T) {
	// Create and mount a Space.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, _, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	spaceRef, err := owner.CreateSharedObject(ctx, "rendezvous-rewatch-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()

	// Rotate the key and wait for the mount's own watch to follow.
	host := spaceSO.(sobject.InviteHost)
	state, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	priorEpoch := state.CurrentKeyEpoch().GetEpoch()
	rotateSpaceKeyEpoch(ctx, t, spaceSO, host)
	token := mustCurrentSOToken(ctx, t, spaceSO)
	registered := func(set *rendezvous.Set) bool {
		_, ok := set.Match(token)
		return ok
	}
	waitRendezvousCondition(ctx, t, owner.GetRendezvousSet(), registered, "mount did not follow the rotation")

	// Drop the token and watch again from the epoch before the rotation. Stop
	// the watch before the Space unmounts.
	mounted := spaceSO.(*provider_local.SharedObject)
	owner.DropRendezvous(mounted)
	watchCtx, stopWatch := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		owner.WatchRendezvous(watchCtx, mounted, priorEpoch)
	}()
	defer func() {
		stopWatch()
		<-watchDone
	}()

	// The rotated token must return without another commit.
	waitRendezvousCondition(ctx, t, owner.GetRendezvousSet(), registered, "the watch missed the earlier rotation")
}

// TestRendezvousRevocationTeardown verifies that removing a Space member rotates
// the Space's SOKeyEpoch token out of RendezvousSet and triggers
// SessionTransport.Reauthorize to close the member's live PathLAN UDP link and
// admitted Space stream immediately.
func TestRendezvousRevocationTeardown(t *testing.T) {
	// Start owner and member accounts and sessions.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, owner, ownerSess, releaseOwner := setupProviderAndSession(ctx, t)
	defer releaseOwner()
	_, _, memberAcc, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()
	memberID := memberSess.GetPeerId()

	// Create and mount a Space with memberSess admitted as a reader.
	spaceRef, err := owner.CreateSharedObject(ctx, "rendezvous-revoke-space", &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceSO, relSpace, err := owner.MountSharedObject(ctx, spaceRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relSpace()
	spaceID := spaceSO.GetSharedObjectID()
	host := spaceSO.(sobject.InviteHost)
	addReader(ctx, t, spaceSO, host, memberSess)
	oldToken := mustCurrentSOToken(ctx, t, spaceSO)

	// Start both SessionTransports and link member to owner over UDP/QUIC.
	for _, s := range []struct {
		acc  *provider_local.ProviderAccount
		sess *provider_local.Session
	}{{owner, ownerSess}, {memberAcc, memberSess}} {
		if err := s.acc.EnsureConfiguredSessionTransport(ctx, s.sess.GetPrivKey()); err != nil {
			t.Fatal(err)
		}
		defer s.acc.StopSessionTransport()
		if err := s.acc.GetSessionTransport().AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}
	ownerST := owner.GetSessionTransport()
	memberST := memberAcc.GetSessionTransport()
	addr, err := ownerST.StartUDP(ctx, transport.UDPConfig{ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := memberST.StartUDP(ctx, transport.UDPConfig{
		ListenAddr: "127.0.0.1:0",
		Peers:      map[peer.ID]string{ownerST.GetPeerID(): addr.String()},
	}); err != nil {
		t.Fatal(err)
	}
	_, elRef, err := memberST.GetChildBus().AddDirective(
		ctx, link.NewEstablishLinkWithPeer(memberID, ownerST.GetPeerID()), nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	defer elRef.Release()
	waitLinked(ctx, t, ownerST, []peer.ID{memberID}, func(linked map[peer.ID]struct{}) bool {
		_, ok := linked[memberID]
		return ok
	}, "member did not establish PathLAN link")

	// Open an authorized Space stream from member to owner and hold it open.
	const spaceProto = protocol.ID("test/rendezvous-revoke-stream/1")
	streamAdmitted := make(chan error, 1)
	streamClosed := make(chan struct{}, 1)
	spaceHandler := &spaceHoldStreamHandler{
		st:       ownerST,
		spaceID:  spaceID,
		admitted: streamAdmitted,
		closed:   streamClosed,
	}
	releaseHandler, err := ownerST.GetChildBus().AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(link.HandleMountedStream)
		if !ok ||
			dir.HandleMountedStreamProtocolID() != spaceProto ||
			dir.HandleMountedStreamLocalPeerID() != ownerST.GetPeerID() {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{spaceHandler}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer releaseHandler()
	ms, relStream, err := link.OpenStreamWithPeerEx(
		ctx, memberST.GetChildBus(), spaceProto, memberID, ownerST.GetPeerID(), 0, stream.OpenOpts{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer relStream()
	defer ms.GetStream().Close()

	// Wait for the owner to admit the stream. Opening returns before the
	// owner handles it, and revoking first would refuse it instead.
	select {
	case err := <-streamAdmitted:
		if err != nil {
			t.Fatalf("owner refused the member's Space stream: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("owner did not admit the member's Space stream")
	}

	// Remove the member from the Space and rotate SOKeyEpoch: RendezvousSet
	// drops the old token, and Reauthorize closes the live UDP link and Space stream.
	if _, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), memberID.String(), host.GetPrivKey(), nil); err != nil {
		t.Fatal(err)
	}
	rotateSpaceKeyEpoch(ctx, t, spaceSO, host)
	newToken := mustCurrentSOToken(ctx, t, spaceSO)
	waitRendezvousCondition(ctx, t, owner.GetRendezvousSet(), func(set *rendezvous.Set) bool {
		_, oldMatched := set.Match(oldToken)
		_, newMatched := set.Match(newToken)
		return !oldMatched && newMatched
	}, "revocation did not rotate Space token out of RendezvousSet")
	waitLinked(ctx, t, ownerST, []peer.ID{memberID}, func(linked map[peer.ID]struct{}) bool {
		_, ok := linked[memberID]
		return !ok
	}, "revoked member kept its live UDP link")
	select {
	case <-streamClosed:
	case <-ctx.Done():
		t.Fatal("revoked member's admitted Space stream did not close")
	}
}

// rotateSpaceKeyEpoch rotates so's SOKeyEpoch to the next epoch and applies
// it to the Space's SOHost. It seals through the key bundles in the config
// lineage, since hosting may have enrolled the owner's Session, whose peer ID
// does not embed its key. That Session is a second owner, so the Space's own
// RotateKeyEpoch would refuse.
func rotateSpaceKeyEpoch(ctx context.Context, t *testing.T, so sobject.SharedObject, host sobject.InviteHost) {
	t.Helper()

	// Read the held config and register the key bundles of its lineage.
	state, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lineage, err := host.GetSOHost().ReadConfigLineage(ctx, state.GetConfig().GetConfigChainHash())
	if err != nil {
		t.Fatal(err)
	}
	resolver := peer.NewMemoryKeyResolver()
	if err := sobject.RegisterConfigChainBundles(resolver, lineage); err != nil {
		t.Fatal(err)
	}

	// Seal the next epoch for every reader and merge it into the held state.
	soID := so.GetSharedObjectID()
	_, nextEpoch, err := sobject.PlanOwnerKeyRotation(
		host.GetPrivKey(), resolver, soID, state.GetConfig(), state.CurrentKeyEpoch().GetEpoch(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.GetSOHost().UpdateSOState(ctx, func(st *sobject.SOState) error {
		return st.MergeKeyEpochs(soID, []*sobject.SOKeyEpoch{nextEpoch})
	}); err != nil {
		t.Fatal(err)
	}
}

// mustCurrentSOToken derives the current epoch rendezvous token from so's
// latest SOKeyEpoch encryption key.
func mustCurrentSOToken(ctx context.Context, t *testing.T, so sobject.SharedObject) rendezvous.Token {
	t.Helper()
	host := so.(sobject.InviteHost)
	state, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	grant := state.CurrentKeyEpoch().FindGrant(so.GetPeerID().String())
	if grant == nil {
		t.Fatalf("no local grant in current key epoch for %s", so.GetSharedObjectID())
	}
	inner, err := grant.DecryptInnerData(host.GetPrivKey(), so.GetSharedObjectID())
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range inner.GetTransformConf().GetSteps() {
		if step.GetId() != transform_blockenc.ConfigID {
			continue
		}
		conf := &transform_blockenc.Config{}
		data := step.GetConfig()
		if len(data) > 0 && data[0] == '{' {
			if err := conf.UnmarshalJSON(data); err != nil {
				t.Fatal(err)
			}
		}
		if len(data) == 0 || data[0] != '{' {
			if err := conf.UnmarshalVT(data); err != nil {
				t.Fatal(err)
			}
		}
		keys, err := rendezvous.DeriveKeys(conf.GetKey())
		if err != nil {
			t.Fatal(err)
		}
		return rendezvous.TokenAt(keys.Token, rendezvous.EpochAt(time.Now()))
	}
	t.Fatalf("no blockenc key found in current key epoch for %s", so.GetSharedObjectID())
	return rendezvous.Token{}
}

// waitRendezvousCondition waits until cond(set) becomes true or ctx ends.
func waitRendezvousCondition(ctx context.Context, t *testing.T, set *rendezvous.Set, cond func(*rendezvous.Set) bool, failMsg string) {
	t.Helper()
	for {
		waitCh := set.WaitChange()
		if cond(set) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(failMsg)
		case <-waitCh:
		}
	}
}

// spaceHoldStreamHandler admits Space streams via AdmitSpaceStream and signals
// closed when the admitted stream terminates.
type spaceHoldStreamHandler struct {
	// st authorizes and tracks admitted Space streams.
	st *transport.SessionTransport
	// spaceID is the Space whose readers are admitted.
	spaceID string
	// admitted receives each stream's admission result.
	admitted chan error
	// closed receives once an admitted stream closes.
	closed chan struct{}
}

// HandleMountedStream admits ms for spaceID and blocks until it closes.
func (h *spaceHoldStreamHandler) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	go func() {
		strm, err := h.st.AdmitSpaceStream(ctx, ms, h.spaceID)
		select {
		case h.admitted <- err:
		default:
		}
		if err != nil {
			_ = ms.GetStream().Close()
			return
		}
		defer func() {
			_ = strm.Close()
			select {
			case h.closed <- struct{}{}:
			default:
			}
		}()
		buf := make([]byte, 16)
		_, _ = strm.Read(buf)
	}()
	return nil
}
