//go:build unix

package proxy

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestWaitReconnectUnixAfterBindBeforeListen verifies that a reconnect wait
// attaches to a socket that was bound, raising its only Create event, before
// it began listening. A probe in that window is refused, and no later
// directory event announces the listen.
func TestWaitReconnectUnixAfterBindBeforeListen(t *testing.T) {
	// Bind the socket file without listening on it.
	sockDir, err := os.MkdirTemp("/tmp", "swbl-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "spacewave.sock")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("Socket: %v", err)
	}
	sockFile := os.NewFile(uintptr(fd), sockPath)
	defer func() { _ = sockFile.Close() }()
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sockPath}); err != nil {
		t.Fatalf("Bind: %v", err)
	}

	// Start waiting while the bound socket still refuses connections.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	client := NewClient(nil)
	defer client.Disconnect()
	target, err := ParseRuntimeTarget("unix://" + sockPath)
	if err != nil {
		t.Fatalf("ParseRuntimeTarget: %v", err)
	}
	waitDone := make(chan error, 1)
	go func() { waitDone <- client.WaitReconnectUnix(ctx, target) }()

	// Give the first probe time to see the refused socket, then listen. The
	// test passes vacuously if the probe runs late, so it never flakes.
	time.Sleep(50 * time.Millisecond)
	if err := syscall.Listen(fd, 16); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	lis, err := net.FileListener(sockFile)
	if err != nil {
		t.Fatalf("FileListener: %v", err)
	}
	srvCancel, srvDone := serveMinimalTestDaemon(t, lis, sockDir)
	defer func() {
		srvCancel()
		<-srvDone
	}()

	// The wait attaches without any further socket directory event.
	if err := <-waitDone; err != nil {
		t.Fatalf("WaitReconnectUnix: %v", err)
	}
}
