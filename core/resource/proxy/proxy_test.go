//go:build !js

package proxy

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
)

// TestProbeLiveSocketAndReconnect verifies non-destructive socket probing,
// target attachment, fsnotify-driven reconnect across a daemon restart, and
// switching between two Unix socket RuntimeTargets.
func TestProbeLiveSocketAndReconnect(t *testing.T) {
	// Prepare two short temp Unix socket paths under /tmp so macOS stays within sun_path's 104-byte limit.
	dir, err := os.MkdirTemp("/tmp", "sw-proxy-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sockA := filepath.Join(dir, "a.sock")
	sockB := filepath.Join(dir, "b.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Probe an absent socket before starting daemon A.
	st, err := ProbeLiveSocket(ctx, sockA)
	if err != nil || st != SocketAbsent {
		t.Fatalf("expected SocketAbsent, got (%s, %v)", st, err)
	}

	// Start mock SRPC server on sockA and verify ProbeLiveSocket sees SocketLive.
	lnA := startMockSRPCSocket(t, ctx, sockA)
	st, err = ProbeLiveSocket(ctx, sockA)
	if err != nil || st != SocketLive {
		t.Fatalf("expected SocketLive on sockA, got (%s, %v)", st, err)
	}

	// Attach proxy client to sockA and verify attached state + non-nil Invoker.
	targetA, err := ParseRuntimeTarget("unix://" + sockA)
	if err != nil {
		t.Fatalf("ParseRuntimeTarget A: %v", err)
	}
	client := NewClient(nil)
	defer client.Disconnect()
	if err := client.Attach(ctx, targetA); err != nil {
		t.Fatalf("Attach A: %v", err)
	}
	if client.State().Phase != PhaseAttached || client.Invoker() == nil {
		t.Fatalf("expected attached state with invoker, got %+v", client.State())
	}

	// Simulate daemon A restart: close lnA, start WaitReconnectUnix, re-bind sockA.
	_ = lnA.Close()
	reconnected := make(chan error, 1)
	go func() {
		reconnected <- client.WaitReconnectUnix(ctx, targetA)
	}()
	time.Sleep(50 * time.Millisecond)
	lnA2 := startMockSRPCSocket(t, ctx, sockA)
	defer func() { _ = lnA2.Close() }()
	if err := <-reconnected; err != nil {
		t.Fatalf("WaitReconnectUnix: %v", err)
	}
	if client.State().Phase != PhaseAttached || client.State().ActiveTarget != targetA.Raw {
		t.Fatalf("expected re-attached to A, got %+v", client.State())
	}

	// Switch cleanly from targetA to targetB.
	lnB := startMockSRPCSocket(t, ctx, sockB)
	defer func() { _ = lnB.Close() }()
	targetB, err := ParseRuntimeTarget(sockB)
	if err != nil {
		t.Fatalf("ParseRuntimeTarget B: %v", err)
	}
	if err := client.Attach(ctx, targetB); err != nil {
		t.Fatalf("Attach B: %v", err)
	}
	if client.State().ActiveTarget != targetB.Raw {
		t.Fatalf("expected active target B, got %+v", client.State())
	}
}

// TestBlockCacheEviction verifies immutable block caching and bounded FIFO eviction.
func TestBlockCacheEviction(t *testing.T) {
	cache := NewBlockCache(10)
	cache.Put("h1", []byte("12345"))
	cache.Put("h2", []byte("67890"))
	if cache.Len() != 2 {
		t.Fatalf("expected 2 entries, got %d", cache.Len())
	}
	cache.Put("h3", []byte("abcde"))
	if _, ok := cache.Get("h1"); ok {
		t.Fatal("expected h1 to be evicted")
	}
	if got, ok := cache.Get("h3"); !ok || string(got) != "abcde" {
		t.Fatalf("expected h3=abcde, got (%q, %v)", string(got), ok)
	}
}

// TestLivePluginAssetsProbe exercises openPluginUnixFS against the local daemon when
// SPACEWAVE_LIVE_PROBE_MANIFEST is set (skipped in normal test runs).
func TestLivePluginAssetsProbe(t *testing.T) {
	unixfsID := os.Getenv("SPACEWAVE_LIVE_PROBE_MANIFEST")
	if unixfsID == "" {
		t.Skip("SPACEWAVE_LIVE_PROBE_MANIFEST not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ctrl, err := NewPluginAssetsController(nil, DefaultDaemonSocketPath(), nil)
	if err != nil {
		t.Fatalf("NewPluginAssetsController: %v", err)
	}
	handle, cleanup, err := ctrl.openPluginUnixFS(ctx, unixfsID, "plugin-assets/", "4XTTMF8oUPMLJJ56DvMZSPi1VFxM3XmmvJMVDHDqth1xT6Vjv", nil)
	if err != nil {
		t.Fatalf("openPluginUnixFS: %v", err)
	}
	defer cleanup()
	t.Logf("opened FSHandle: %v", handle != nil)
	bfs := unixfs_billy.NewBillyFS(ctx, handle, "", time.Time{})
	f, err := bfs.Open("/v/b/fe/web/rewrite/RewriteWorkbenchViewer.mjs")
	if err != nil {
		entries, rerr := bfs.ReadDir("/")
		t.Logf("root entries (%v): %d", rerr, len(entries))
		for _, e := range entries {
			t.Logf("  root: %s", e.Name())
		}
		t.Fatalf("open RewriteWorkbenchViewer.mjs: %v", err)
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 200)
	n, _ := f.Read(buf)
	t.Logf("READ %d bytes: %q", n, string(buf[:n]))
}

// startMockSRPCSocket binds a Unix socket and accepts SRPC muxed connections until ctx ends.
func startMockSRPCSocket(t *testing.T, ctx context.Context, sockPath string) net.Listener {
	t.Helper()
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen %s: %v", sockPath, err)
	}
	srv := srpc.NewServer(srpc.NewMux())
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				mc, mcErr := srpc.NewMuxedConn(c, false, nil)
				if mcErr != nil {
					_ = c.Close()
					return
				}
				_ = srv.AcceptMuxedConn(ctx, mc)
			}(conn)
		}
	}()
	return ln
}
