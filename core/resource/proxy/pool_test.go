//go:build !js && !wasip1

package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/daemon/localstorage"
	proxy_quic "github.com/s4wave/spacewave/core/resource/proxy/quic"
	"github.com/s4wave/spacewave/db/block"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestMultiTargetPoolConcurrentLocalAndQUIC mounts a real local Unix daemon
// (direct s4db.ReadOnly) and a real Bifrost LAN QUIC daemon simultaneously,
// verifies isolated remote drop/reconnect without disrupting local reads, and
// confirms remote targets never open local s4db files.
func TestMultiTargetPoolConcurrentLocalAndQUIC(t *testing.T) {
	// Prepare a local state directory with one real s4db Volume and one block.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.StandardLogger())
	stateDir, err := os.MkdirTemp("/tmp", "swmt-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	volPath := filepath.Join(stateDir, "local.s4wave")
	payload := bytes.Repeat([]byte("multi-target-block-"), 1024)
	ref := seedSingleBlockVolume(t, ctx, le, volPath, payload)

	// Start the local Unix daemon advertising local .s4wave Volumes.
	sockPath := filepath.Join(stateDir, "spacewave.sock")
	localCancel, localDone := startLocalUnixStorageDaemon(t, sockPath, stateDir)
	defer func() {
		localCancel()
		<-localDone
	}()

	// Start the remote Bifrost LAN QUIC daemon on loopback UDP (local storage refused).
	quicLis, err := proxy_quic.Listen("127.0.0.1:0", nil)
	if err != nil {
		t.Fatalf("proxy_quic.Listen: %v", err)
	}
	quicAddr := quicLis.Addr().String()
	quicPeerID := quicLis.PeerID().String()
	remoteCancel, remoteDone := serveQUICStorageDaemon(t, quicLis, stateDir)

	// Mount both local unix:// and remote quic://peerID@host:port concurrently.
	pool := NewPool(le)
	defer pool.CloseAll()
	localTarget, err := ParseRuntimeTarget("unix://" + sockPath)
	if err != nil {
		t.Fatalf("ParseRuntimeTarget(local): %v", err)
	}
	remoteURI := "quic://" + quicPeerID + "@" + quicAddr
	remoteTarget, err := ParseRuntimeTarget(remoteURI)
	if err != nil {
		t.Fatalf("ParseRuntimeTarget(remote): %v", err)
	}
	if err := pool.Mount(ctx, localTarget); err != nil {
		t.Fatalf("Mount(local): %v", err)
	}
	if err := pool.Mount(ctx, remoteTarget); err != nil {
		t.Fatalf("Mount(remote): %v", err)
	}

	// Verify a 2nd QUIC handshake to the SAME listener succeeds (no reused keyCh panic).
	secondConn, err := proxy_quic.Dial(ctx, quicAddr, quicPeerID)
	if err != nil {
		t.Fatalf("second QUIC dial to same listener failed: %v", err)
	}
	_ = secondConn.Close()

	// Verify peer allowlist enforcement rejects unauthorized clients and accepts allowed ones.
	allowedKey, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateEd25519Key: %v", err)
	}
	allowedID, err := peer.IDFromPrivateKey(allowedKey)
	if err != nil {
		t.Fatalf("IDFromPrivateKey: %v", err)
	}
	restrictedLis, err := proxy_quic.Listen("127.0.0.1:0", nil, allowedID)
	if err != nil {
		t.Fatalf("proxy_quic.Listen(allowed): %v", err)
	}
	defer func() { _ = restrictedLis.Close() }()
	if badConn, dialErr := proxy_quic.Dial(ctx, restrictedLis.Addr().String(), restrictedLis.PeerID().String()); dialErr == nil {
		// In TLS 1.3 QUIC, server client-cert rejection arrives as a post-handshake crypto alert on the stream.
		_, _ = badConn.Write([]byte("ping"))
		buf := make([]byte, 4)
		_ = badConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, readErr := badConn.Read(buf); readErr == nil {
			_ = badConn.Close()
			t.Fatal("expected unauthorized QUIC peer to receive TLS rejection error")
		}
		_ = badConn.Close()
	}
	goodConn, err := proxy_quic.DialWithKey(ctx, restrictedLis.Addr().String(), restrictedLis.PeerID().String(), allowedKey)
	if err != nil {
		t.Fatalf("authorized QUIC peer was rejected: %v", err)
	}
	defer func() { _ = goodConn.Close() }()
	_, _ = goodConn.Write([]byte("ok"))
	acceptedConn, err := restrictedLis.Accept(ctx)
	if err != nil {
		t.Fatalf("restrictedLis.Accept did not admit authorized peer: %v", err)
	}
	_ = acceptedConn.Close()

	// Verify invariants: local uses s4db_ro, remote uses srpc with zero local disk opens.
	localClient := pool.Client(localTarget.Raw)
	remoteClient := pool.Client(remoteTarget.Raw)
	if localClient.ReadPlane() != ReadPlaneS4DBRO {
		t.Fatalf("local ReadPlane=%q, want %q", localClient.ReadPlane(), ReadPlaneS4DBRO)
	}
	if remoteClient.ReadPlane() != ReadPlaneSRPC {
		t.Fatalf("remote ReadPlane=%q, want %q", remoteClient.ReadPlane(), ReadPlaneSRPC)
	}
	if len(remoteClient.LocalVolumes()) != 0 {
		t.Fatalf("remote target must never hold local volumes, got %d", len(remoteClient.LocalVolumes()))
	}
	if pool.ActiveTarget() != localTarget.Raw {
		t.Fatalf("ActiveTarget=%q, want %q", pool.ActiveTarget(), localTarget.Raw)
	}

	// Prove remote QUIC SRPC works end-to-end and local reads hit s4db directly.
	remoteSvc := localstorage.NewSRPCLocalStorageServiceClient(remoteClient.RPC())
	resp, err := remoteSvc.GetLocalStorageMap(ctx, &localstorage.GetLocalStorageMapRequest{})
	if err != nil || resp.GetLocalAvailable() {
		t.Fatalf("remote QUIC LocalStorageMap: resp=%v err=%v", resp, err)
	}
	got, ok := localClient.ReadBlockLocal(ctx, ref)
	if !ok || !bytes.Equal(got, payload) {
		t.Fatalf("local ReadBlockLocal failed: ok=%v len=%d", ok, len(got))
	}

	// Drop the remote QUIC daemon and start reconnecting it while local stays live.
	remoteCancel()
	<-remoteDone
	recDone, err := pool.ReconnectTarget(ctx, remoteTarget.Raw)
	if err != nil {
		t.Fatalf("ReconnectTarget: %v", err)
	}
	if localClient.State().Phase != PhaseAttached || localClient.ReadPlane() != ReadPlaneS4DBRO {
		t.Fatalf("dropping remote disturbed local: state=%+v plane=%q", localClient.State(), localClient.ReadPlane())
	}
	if got2, ok2 := localClient.ReadBlockLocal(ctx, ref); !ok2 || !bytes.Equal(got2, payload) {
		t.Fatalf("local read failed during remote outage: ok=%v", ok2)
	}

	// Focus shift invariant: unmount local while remote is reconnecting -> focus moves to remote.
	if err := pool.Focus(remoteTarget.Raw); err != nil {
		t.Fatalf("Focus(remote): %v", err)
	}
	if pool.ActiveTarget() != remoteTarget.Raw {
		t.Fatalf("ActiveTarget after Focus=%q, want %q", pool.ActiveTarget(), remoteTarget.Raw)
	}
	pool.Unmount(remoteTarget.Raw)
	<-recDone
	if pool.ActiveTarget() != localTarget.Raw {
		t.Fatalf("ActiveTarget after unmounting remote=%q, want %q", pool.ActiveTarget(), localTarget.Raw)
	}
}

// seedSingleBlockVolume creates a one-block s4db Volume at volPath and closes it.
func seedSingleBlockVolume(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	volPath string,
	payload []byte,
) *block.BlockRef {
	t.Helper()
	vol, err := volume_s4db.NewVolume(ctx, le, &volume_s4db.Config{Path: volPath})
	if err != nil {
		t.Fatalf("NewVolume: %v", err)
	}
	ref, _, err := vol.PutBlock(ctx, payload, nil)
	if err != nil {
		_ = vol.Close()
		t.Fatalf("PutBlock: %v", err)
	}
	if err := vol.Close(); err != nil {
		t.Fatalf("vol.Close: %v", err)
	}
	return ref
}

// startLocalUnixStorageDaemon serves LocalStorageService with localAllowed=true on sockPath.
func startLocalUnixStorageDaemon(t *testing.T, sockPath, stateDir string) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen(%s): %v", sockPath, err)
	}
	mux := srpc.NewMux()
	srv := localstorage.NewServer(stateDir, func(context.Context) bool { return true })
	if err := localstorage.SRPCRegisterLocalStorageService(mux, srv); err != nil {
		_ = lis.Close()
		t.Fatalf("SRPCRegisterLocalStorageService: %v", err)
	}
	rpcSrv := srpc.NewServer(mux)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		go func() {
			<-ctx.Done()
			_ = lis.Close()
		}()
		for {
			conn, acceptErr := lis.Accept()
			if acceptErr != nil {
				return
			}
			mc, muxErr := srpc.NewMuxedConn(conn, false, nil)
			if muxErr != nil {
				_ = conn.Close()
				continue
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = rpcSrv.AcceptMuxedConn(ctx, mc)
			}()
		}
	}()
	return cancel, done
}

// serveQUICStorageDaemon serves LocalStorageService with localAllowed=false over proxy_quic.Listener.
func serveQUICStorageDaemon(t *testing.T, lis *proxy_quic.Listener, stateDir string) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	mux := srpc.NewMux()
	srv := localstorage.NewServer(stateDir, func(context.Context) bool { return false })
	if err := localstorage.SRPCRegisterLocalStorageService(mux, srv); err != nil {
		_ = lis.Close()
		t.Fatalf("SRPCRegisterLocalStorageService: %v", err)
	}
	rpcSrv := srpc.NewServer(mux)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		go func() {
			<-ctx.Done()
			_ = lis.Close()
		}()
		for {
			conn, acceptErr := lis.Accept(ctx)
			if acceptErr != nil {
				return
			}
			mc, muxErr := srpc.NewMuxedConn(conn, false, nil)
			if muxErr != nil {
				_ = conn.Close()
				continue
			}
			go func() {
				defer func() { _ = conn.Close() }()
				_ = rpcSrv.AcceptMuxedConn(ctx, mc)
			}()
		}
	}()
	return cancel, done
}
