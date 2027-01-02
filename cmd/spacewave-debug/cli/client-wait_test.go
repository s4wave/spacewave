//go:build !js

package cli

import (
	"context"
	"flag"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/starpc/srpc"
)

// TestRunWaitClosesFailedConnections checks that a probe that fails closes its
// connection before the next one dials.
func TestRunWaitClosesFailedConnections(t *testing.T) {
	// Listen on a socket short enough for a Unix address.
	dir, err := os.MkdirTemp("", "sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lis.Close() })
	t.Setenv("SPACEWAVE_DEBUG_SOCK", sock)

	// Serve connections whose bridge refuses every call, as one that is not ready
	// does, and report when the client closes one.
	closed := make(chan struct{}, 16)
	server := srpc.NewServer(srpc.NewMux())
	go func() {
		for {
			conn, err := lis.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				muxed, err := srpc.NewMuxedConn(conn, false, nil)
				if err == nil {
					_ = server.AcceptMuxedConn(t.Context(), muxed)
				}
				closed <- struct{}{}
			}()
		}
	}()

	// Wait for a bridge that never becomes ready.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := cli.NewContext(nil, flag.NewFlagSet("test", flag.ContinueOnError), nil)
	c.Context = ctx
	done := make(chan error, 1)
	go func() { done <- (&ClientArgs{}).RunWait(c) }()

	// The first probe's connection closes while the command still waits.
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("the failed probe left its connection open")
	}
	cancel()
	<-done
}
