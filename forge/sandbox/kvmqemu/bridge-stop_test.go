package sandbox_kvmqemu

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
)

// TestStopDuringDialLeaksNoClient races Stop with a dial and checks that no
// client outlives the run.
func TestStopDuringDialLeaksNoClient(t *testing.T) {
	// Listen where the guest's bridge would.
	dir, err := os.MkdirTemp("/tmp", "sw-kvm-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	addr := &guestbridge.Address{Kind: guestbridge.TransportUnix, SocketPath: filepath.Join(dir, "gb.sock")}
	ln, err := net.Listen("unix", addr.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	// Race them many times, since either may win. The run's process has exited.
	exited := make(chan struct{})
	close(exited)
	for range 500 {
		// Stop as soon as the dial connected, which is before it stores the client.
		rt := NewRuntime(dir, nil, nil)
		inst := &instance{runtimeID: "vm", runtimeDir: dir, bridgeAddr: addr, done: exited, stopSem: make(chan struct{}, 1)}
		rt.instances["vm"] = inst
		dialed := make(chan *guestbridge_host.Client, 1)
		go func() {
			client, _ := inst.getOrDialBridge(context.Background())
			dialed <- client
		}()
		conn, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_, err = rt.Stop(t.Context(), "vm")
		client := <-dialed
		if err != nil {
			t.Fatal(err)
		}

		// A client that was handed out must be closed, and a later dial refused.
		if client != nil && !client.Closed() {
			t.Fatal("a client outlived Stop")
		}
		if _, err := inst.getOrDialBridge(t.Context()); !errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
			t.Fatalf("dial after Stop = %v", err)
		}
		_ = conn.Close()
	}
}
