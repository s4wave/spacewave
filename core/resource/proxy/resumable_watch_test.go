//go:build !js && !wasip1

package proxy

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/core/daemon/localstorage"
)

// TestResumableWatchAcrossDaemonRestart verifies that RunResumableWatch keeps
// a client synchronized across a live daemon socket restart via fsnotify,
// resuming strictly after its last-seen revision with zero dropped or duplicate
// events and zero sleep polling.
func TestResumableWatchAcrossDaemonRestart(t *testing.T) {
	// Create a short Unix socket path under /tmp to stay within POSIX sun_path limits.
	sockDir, err := os.MkdirTemp("/tmp", "swrw-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "spacewave.sock")

	// Start daemon generation #1 on sockPath.
	gen1Cancel, gen1Done := startMinimalTestDaemon(t, sockPath)

	// Attach proxy.Client and start RunResumableWatch collecting revisions 1..6.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := NewClient(nil)
	defer client.Disconnect()
	target, err := ParseRuntimeTarget("unix://" + sockPath)
	if err != nil {
		t.Fatalf("ParseRuntimeTarget: %v", err)
	}
	cursor := NewWatchCursor(0)

	// Coordinate generation #1 drop after seqno 3 and generation #2 startup.
	var mu sync.Mutex
	var seen []uint64
	var resumeFrom []uint64
	gen1Reached3 := make(chan struct{})
	gen2Ready := make(chan struct{})
	watchDone := make(chan error, 1)

	go func() {
		err := RunResumableWatch(ctx, client, target, cursor, func(
			wctx context.Context,
			rpc srpc.Client,
			afterSeqno uint64,
			emit func(uint64) error,
		) error {
			// Record each subscription's starting revision cursor.
			mu.Lock()
			resumeFrom = append(resumeFrom, afterSeqno)
			mu.Unlock()

			// Verify the live SRPC connection is serving before emitting deltas.
			svc := localstorage.NewSRPCLocalStorageServiceClient(rpc)
			if _, callErr := svc.GetLocalStorageMap(wctx, &localstorage.GetLocalStorageMapRequest{}); callErr != nil {
				return callErr
			}
			if afterSeqno == 0 {
				for seq := uint64(1); seq <= 3; seq++ {
					mu.Lock()
					seen = append(seen, seq)
					mu.Unlock()
					_ = emit(seq)
				}
				close(gen1Reached3)
				<-gen1Done
				return context.Canceled
			}
			<-gen2Ready
			for seq := afterSeqno + 1; seq <= 6; seq++ {
				mu.Lock()
				seen = append(seen, seq)
				mu.Unlock()
				_ = emit(seq)
			}
			return nil
		})
		watchDone <- err
	}()

	// Tear down generation #1 once seqno 3 is delivered, then bind generation #2.
	<-gen1Reached3
	gen1Cancel()
	<-gen1Done
	_ = os.Remove(sockPath)
	gen2Cancel, gen2Done := startMinimalTestDaemon(t, sockPath)
	defer func() {
		gen2Cancel()
		<-gen2Done
	}()
	close(gen2Ready)

	// Confirm RunResumableWatch completed cleanly with exact monotonic continuity.
	if err := <-watchDone; err != nil {
		t.Fatalf("RunResumableWatch: %v", err)
	}
	wantSeqs := []uint64{1, 2, 3, 4, 5, 6}
	if !slices.Equal(seen, wantSeqs) {
		t.Fatalf("delivered seqnos=%v, want %v", seen, wantSeqs)
	}
	wantResumes := []uint64{0, 3}
	if !slices.Equal(resumeFrom, wantResumes) {
		t.Fatalf("watch resume cursors=%v, want %v", resumeFrom, wantResumes)
	}
	if cursor.LastSeqno() != 6 || cursor.Reconnects() != 1 {
		t.Fatalf("cursor state: lastSeqno=%d reconnects=%d, want 6 and 1", cursor.LastSeqno(), cursor.Reconnects())
	}
}

// startMinimalTestDaemon serves LocalStorageService on sockPath until cancelled.
func startMinimalTestDaemon(t *testing.T, sockPath string) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	lis, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("Listen(%s): %v", sockPath, err)
	}
	return serveMinimalTestDaemon(t, lis, filepath.Dir(sockPath))
}

// serveMinimalTestDaemon serves LocalStorageService on lis until cancelled.
func serveMinimalTestDaemon(t *testing.T, lis net.Listener, dir string) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	mux := srpc.NewMux()
	srv := localstorage.NewServer(dir, func(context.Context) bool { return true })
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
