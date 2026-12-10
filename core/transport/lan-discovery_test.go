//go:build !js && !tinygo

package transport_test

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

// TestLANDiscoveryThirdPeerJoinPreservesExistingLinks starts two SessionTransports
// with a shared RendezvousSet and no pre-configured peer IPs, waits for mDNS
// discovery to establish a direct PathLAN UDP/QUIC link and an open stream,
// then joins a third peer with the same RendezvousSet and verifies that the
// third peer links at PathLAN while the original A<->B link UUID and open
// stream remain uninterrupted.
func TestLANDiscoveryThirdPeerJoinPreservesExistingLinks(t *testing.T) {
	// Share one Space symmetric key across three RendezvousSets.
	spaceKey := bytes.Repeat([]byte{0x42}, 32)
	entry := []rendezvous.Entry{{Scope: rendezvous.ScopeSpace, ID: "space-lan-third-peer", Key: spaceKey}}
	setA := rendezvous.NewSet()
	setB := rendezvous.NewSet()
	setC := rendezvous.NewSet()
	now := time.Now()
	setA.Rebuild(now, entry)
	setB.Rebuild(now, entry)

	// Start peerA and peerB with LAN mDNS discovery and no pre-configured IPs.
	allowAll := transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil })
	ctx, _, peerA := newTestSessionTransport(t, "", allowAll, transport.WithRendezvousSet(setA), transport.WithLANDiscovery())
	_, _, peerB := newTestSessionTransport(t, "", allowAll, transport.WithRendezvousSet(setB), transport.WithLANDiscovery())
	_, _, peerC := newTestSessionTransport(t, "", allowAll, transport.WithRendezvousSet(setC), transport.WithLANDiscovery())
	for _, st := range []*transport.SessionTransport{peerA, peerB} {
		go func() { _ = st.Execute(ctx) }()
		if err := st.AwaitReady(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Wait for peerA and peerB to discover each other via mDNS and link at PathLAN.
	waitPeerPathLAN(ctx, t, peerA, peerB.GetPeerID(), 15*time.Second)
	abLinkIDs := snapshotPeerLinkIDs(t, peerA, peerB.GetPeerID())

	// Open a persistent stream from peerA to peerB and verify it stays open
	// across a third peer joining.
	const echoProto = protocol.ID("test/lan-third-peer-echo/1")
	releaseEcho, err := peerB.ServeAuthorized(echoProto, echoStreamHandler{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseEcho()
	ms, relStream, err := link.OpenStreamWithPeerEx(
		ctx, peerA.GetChildBus(), echoProto, peerA.GetPeerID(), peerB.GetPeerID(), 0, stream.OpenOpts{},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer relStream()
	defer ms.GetStream().Close()
	assertStreamEcho(t, ms.GetStream(), []byte("before-third-peer"))

	// Bring peerC online with the same Space rendezvous key and wait for it to
	// discover and link to peerA over PathLAN.
	setC.Rebuild(time.Now(), entry)
	go func() { _ = peerC.Execute(ctx) }()
	if err := peerC.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	waitPeerPathLAN(ctx, t, peerA, peerC.GetPeerID(), 15*time.Second)

	// Confirm every existing A<->B QUIC link remained open across the
	// third-peer join (never restarted) and its open stream still transfers bytes.
	afterIDs := snapshotPeerLinkIDs(t, peerA, peerB.GetPeerID())
	for id := range abLinkIDs {
		if _, ok := afterIDs[id]; !ok {
			t.Fatalf("existing A<->B link %d was closed/reset on third-peer join (after=%v)", id, afterIDs)
		}
	}
	assertStreamEcho(t, ms.GetStream(), []byte("after-third-peer"))
}

// waitPeerPathLAN waits until st holds a PathLAN link to remote.
func waitPeerPathLAN(ctx context.Context, t *testing.T, st *transport.SessionTransport, remote peer.ID, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if path, ok := st.PeerPath(remote); ok && path == link.PathLAN {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("context canceled waiting for PathLAN link to %s: %v", remote.String(), ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
	t.Fatalf("timed out waiting for PathLAN link from %s to %s", st.GetPeerID().String(), remote.String())
}

// snapshotPeerLinkIDs returns the set of live LinkIDs from st to remote.
func snapshotPeerLinkIDs(t *testing.T, st *transport.SessionTransport, remote peer.ID) map[uint64]struct{} {
	t.Helper()
	snaps, _ := st.GetLinkSnapshotsWithWait()
	ids := make(map[uint64]struct{})
	for _, snap := range snaps {
		if snap.RemotePeerID == remote {
			ids[snap.LinkID] = struct{}{}
		}
	}
	if len(ids) == 0 {
		t.Fatalf("no live link snapshot from %s to %s", st.GetPeerID().String(), remote.String())
	}
	return ids
}

// echoStreamHandler echoes every received byte back on the stream until EOF.
type echoStreamHandler struct{}

// HandleMountedStream echoes bytes back on ms until the stream closes.
func (echoStreamHandler) HandleMountedStream(_ context.Context, ms link.MountedStream) error {
	defer ms.GetStream().Close()
	_, err := io.Copy(ms.GetStream(), ms.GetStream())
	return err
}

// assertStreamEcho writes msg to strm and verifies the exact echo comes back.
func assertStreamEcho(t *testing.T, strm stream.Stream, msg []byte) {
	t.Helper()
	if _, err := strm.Write(msg); err != nil {
		t.Fatalf("write echo message %q: %v", msg, err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(strm, got); err != nil {
		t.Fatalf("read echo reply for %q: %v", msg, err)
	}
	if !bytes.Equal(got, msg) {
		t.Fatalf("echo reply = %q, want %q", got, msg)
	}
}
