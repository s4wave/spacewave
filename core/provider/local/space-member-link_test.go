package provider_local_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	track_server "github.com/s4wave/spacewave/media/track/server"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
)

// TestSpaceMemberLinkAdmission checks the account's UDP listener and a pose
// track served to one Space's readers against the members of its Spaces: a
// reader of a listed Space links without gaining account authority and
// receives the track, a reader of another Space links but is refused the
// track, a peer no Space lists is refused, and a member whose participation
// is removed loses its link and its subscription. A reader removed from the
// track's Space while another Space keeps its link loses the subscription
// alone. The serving Session subscribes to its own track without a network
// link.
func TestSpaceMemberLinkAdmission(t *testing.T) {
	// Bound the test and start the owner, a member, a stranger, and a
	// neighbor who reads another of the owner's Spaces.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ownerTb, _, owner, ownerSess, release := setupProviderAndSession(ctx, t)
	defer release()
	memberTb, _, memberAcc, memberSess, releaseMember := setupProviderAndSession(ctx, t)
	defer releaseMember()
	_, _, strangerAcc, strangerSess, releaseStranger := setupProviderAndSession(ctx, t)
	defer releaseStranger()
	neighborTb, _, neighborAcc, neighborSess, releaseNeighbor := setupProviderAndSession(ctx, t)
	defer releaseNeighbor()
	memberID := memberSess.GetPeerId()
	strangerID := strangerSess.GetPeerId()
	neighborID := neighborSess.GetPeerId()

	// Create a Space whose config declares the member as a reader, and a
	// second Space whose config declares the neighbor as one.
	createSpace := func(name string, reader *provider_local.Session) (sobject.SharedObject, sobject.InviteHost) {
		ref, err := owner.CreateSharedObject(ctx, name, &sobject.SharedObjectMeta{BodyType: "space"}, "", "")
		if err != nil {
			t.Fatal(err)
		}
		object, releaseObject, err := owner.MountSharedObject(ctx, ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(releaseObject)
		host := object.(sobject.InviteHost)
		addReader(ctx, t, object, host, reader)
		return object, host
	}
	object, host := createSpace("member-link-space", memberSess)
	_, _ = createSpace("member-link-neighbor-space", neighborSess)

	// Start each Session's transport and listen on the owner's.
	transports := make(map[peer.ID]*transport.SessionTransport, 4)
	for _, s := range []struct {
		acc  *provider_local.ProviderAccount
		sess *provider_local.Session
	}{{owner, ownerSess}, {memberAcc, memberSess}, {strangerAcc, strangerSess}, {neighborAcc, neighborSess}} {
		if err := s.acc.EnsureConfiguredSessionTransport(ctx, s.sess.GetPrivKey()); err != nil {
			t.Fatal(err)
		}
		defer s.acc.StopSessionTransport()
		st := s.acc.GetSessionTransport()
		if err := st.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
		transports[s.sess.GetPeerId()] = st
	}
	listener := transports[ownerSess.GetPeerId()]
	addr, err := listener.StartUDP(ctx, transport.UDPConfig{ListenAddr: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}

	// The stranger dials first, then the member and the neighbor.
	for _, id := range []peer.ID{strangerID, memberID, neighborID} {
		st := transports[id]
		if _, err := st.StartUDP(ctx, transport.UDPConfig{ListenAddr: "127.0.0.1:0", Peers: map[peer.ID]string{
			listener.GetPeerID(): addr.String(),
		}}); err != nil {
			t.Fatal(err)
		}
		_, elRef, err := st.GetChildBus().AddDirective(ctx, link.NewEstablishLinkWithPeer(id, listener.GetPeerID()), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer elRef.Release()
	}

	// The member links. The stranger does not, and no rule admits the
	// stranger.
	ids := []peer.ID{strangerID, memberID}
	waitLinked(ctx, t, listener, ids, func(linked map[peer.ID]struct{}) bool {
		_, ok := linked[memberID]
		return ok
	}, "member did not link")
	linked, _ := listener.GetLinkedPeerIDsSnapshotWithWait(ids)
	if _, ok := linked[strangerID]; ok {
		t.Fatal("listener linked a peer no Space names")
	}
	if err := listener.AuthorizeLink(ctx, strangerID); err == nil {
		t.Fatal("link rule admitted a peer no Space names")
	}

	// Membership admits the link and its own Space's streams, never account
	// authority or another Space's streams.
	spaceID := object.GetSharedObjectID()
	if err := listener.AuthorizePeer(ctx, memberID); err == nil {
		t.Fatal("Space member gained account authority")
	}
	if err := listener.AuthorizeSpacePeer(ctx, spaceID, neighborID); err == nil {
		t.Fatal("a reader of another Space gained this Space's authority")
	}

	// Serve a pose track to the Space's readers. The member, of another
	// account, receives it.
	poses := posetrack.NewSource(posetrack.KeyframeInterval)
	poses.Publish(&posetrack.Pose{FrameKey: "frame/rover", Transform: s4wave_scene.IdentityTransform()})
	trackID := protocol.ID("test/space-reader-poses")
	serveCtx, stopServe := context.WithCancel(ctx)
	defer stopServe()
	go func() {
		_ = track_server.Serve(serveCtx, ownerTb.Logger, ownerTb.Bus, transport.SpaceReaders(spaceID), trackID, poses, 4, nil)
	}()
	member := watchTrack(ctx, memberTb.Bus, memberID, listener.GetPeerID(), trackID)
	member.waitPacket(ctx, t, "Space reader of another account did not receive the track")

	// The owner's own Session reaches the track on its loopback link, as a
	// detector reaches a camera placed on the same Device.
	self := watchTrack(ctx, ownerTb.Bus, listener.GetPeerID(), listener.GetPeerID(), trackID)
	self.waitPacket(ctx, t, "the serving Session did not receive its own track")
	self.stop()

	// The neighbor links, but its Space does not admit it to the track.
	waitLinked(ctx, t, listener, []peer.ID{neighborID}, func(linked map[peer.ID]struct{}) bool {
		_, ok := linked[neighborID]
		return ok
	}, "reader of another Space did not link")
	neighbor := watchTrack(ctx, neighborTb.Bus, neighborID, listener.GetPeerID(), trackID)
	neighbor.waitRefused(ctx, t, "reader of another Space received the track")
	neighbor.stop()

	// Removing the member closes its link and subscription and refuses it
	// again.
	if _, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), memberID.String(), host.GetPrivKey(), nil); err != nil {
		t.Fatal(err)
	}
	waitLinked(ctx, t, listener, ids, func(linked map[peer.ID]struct{}) bool {
		_, ok := linked[memberID]
		return !ok
	}, "removed member kept its link")
	if err := listener.AuthorizeLink(ctx, memberID); err == nil {
		t.Fatal("link rule admitted a removed member")
	}
	member.waitEnded(ctx, t, "removed member kept its subscription")
	member.stop()

	// Adding the neighbor to the Space admits it to the track. Removing it
	// again ends the subscription while its own Space keeps the link.
	addReader(ctx, t, object, host, neighborSess)
	neighbor = watchTrack(ctx, neighborTb.Bus, neighborID, listener.GetPeerID(), trackID)
	defer neighbor.stop()
	neighbor.waitPacket(ctx, t, "added reader did not receive the track")
	if _, err := sobject.RemoveSOParticipant(ctx, host.GetSOHost(), neighborID.String(), host.GetPrivKey(), nil); err != nil {
		t.Fatal(err)
	}
	neighbor.waitEnded(ctx, t, "removed reader kept its subscription")
	neighbor.waitRefused(ctx, t, "removed reader subscribed again")
	if linked, _ := listener.GetLinkedPeerIDsSnapshotWithWait([]peer.ID{neighborID}); len(linked) == 0 {
		t.Fatal("removing a reader from one Space closed the link its other Space admits")
	}
}

// addReader declares the Session sess a reader of the Space object.
func addReader(ctx context.Context, t *testing.T, object sobject.SharedObject, host sobject.InviteHost, sess *provider_local.Session) {
	t.Helper()
	var bundle *peer.PeerKeyBundle
	if bpk, ok := sess.GetPrivKey().(peer.BundlePrivKey); ok {
		bundle = bpk.GetKeyBundle()
	}
	if _, _, _, err := sobject.AddSOParticipantWithBundle(ctx, host.GetSOHost(), object.GetSharedObjectID(), host.GetPrivKey(), object.GetPeerID().String(), sess.GetPeerId().String(), sess.GetPrivKey().GetPublic(), bundle, sobject.SOParticipantRole_SOParticipantRole_READER, "", "", nil); err != nil {
		t.Fatal(err)
	}
}

// trackWatch subscribes to a track again after each subscription ends, until
// stopped, and reports each packet and each end.
type trackWatch struct {
	// stop ends the subscriptions.
	stop func()
	// packets receives a packet of the current subscription.
	packets chan *track.Packet
	// ends receives the result of each ended subscription.
	ends chan error
}

// watchTrack subscribes from the Session local on b to the track id that
// remote serves. A subscription opened before the track serves fails and is
// retried.
func watchTrack(ctx context.Context, b bus.Bus, local, remote peer.ID, id protocol.ID) *trackWatch {
	ctx, cancel := context.WithCancel(ctx)
	w := &trackWatch{stop: cancel, packets: make(chan *track.Packet, 1), ends: make(chan error, 1)}
	go func() {
		for ctx.Err() == nil {
			err := track_client.Subscribe(ctx, b, local, remote, id, 4,
				func(stream.Stream) error { return nil },
				func(packet *track.Packet) error {
					select {
					case w.packets <- packet:
					default:
					}
					return nil
				})
			select {
			case w.ends <- err:
			case <-ctx.Done():
				return
			}
			select {
			case <-time.After(20 * time.Millisecond):
			case <-ctx.Done():
			}
		}
	}()
	return w
}

// waitPacket waits for a packet, failing with fail if ctx ends first.
func (w *trackWatch) waitPacket(ctx context.Context, t *testing.T, fail string) {
	t.Helper()
	for {
		select {
		case <-w.packets:
			return
		case <-w.ends:
		case <-ctx.Done():
			t.Fatal(fail)
		}
	}
}

// waitEnded waits for the current subscription to end, then drops the
// packets it received. Subscribe returns after its last recv, so none
// arrives later.
func (w *trackWatch) waitEnded(ctx context.Context, t *testing.T, fail string) {
	t.Helper()
	select {
	case <-w.ends:
	case <-ctx.Done():
		t.Fatal(fail)
	}
	for len(w.packets) != 0 {
		<-w.packets
	}
}

// waitRefused waits for a subscription to end with no packet received.
func (w *trackWatch) waitRefused(ctx context.Context, t *testing.T, fail string) {
	t.Helper()
	select {
	case <-w.packets:
		t.Fatal(fail)
	case err := <-w.ends:
		if err == nil {
			t.Fatal(fail + ": the track ended instead of refusing")
		}
	case <-ctx.Done():
		t.Fatal(fail)
	}
}

// waitLinked waits until done accepts the listener's links to ids.
func waitLinked(ctx context.Context, t *testing.T, listener *transport.SessionTransport, ids []peer.ID, done func(map[peer.ID]struct{}) bool, fail string) {
	t.Helper()
	for {
		linked, waitChs := listener.GetLinkedPeerIDsSnapshotWithWait(ids)
		if done(linked) {
			return
		}
		woke := make(chan struct{})
		var once sync.Once
		for _, ch := range waitChs {
			go func() {
				select {
				case <-ch:
					once.Do(func() { close(woke) })
				case <-ctx.Done():
				}
			}()
		}
		select {
		case <-woke:
		case <-ctx.Done():
			t.Fatal(fail)
		}
	}
}
