package host

import (
	"context"
	"net"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// serveSpace serves handler on a socket for the Space space-1. The returned
// function ends serving and waits for ServeListener to return.
func serveSpace(t *testing.T, handler guestbridge.SpaceRPCHandler) (socket string, stop func()) {
	// Listen in a directory with a short path.
	t.Helper()
	socket = filepath.Join(t.TempDir(), "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	// Serve until the test or its caller stops it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = NewSpaceServer(guestbridge.NewSpaceScope("space-1", nil, handler)).ServeListener(ctx, ln)
	}()
	stop = func() {
		cancel()
		<-done
	}
	t.Cleanup(stop)
	return socket, stop
}

// dialSpace connects to socket until the test ends.
func dialSpace(t *testing.T, socket string) *Client {
	// Close the connection with the test.
	t.Helper()
	client, err := DialUnix(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// spaceRequest returns a request that the scope of serveSpace permits.
func spaceRequest() *guestbridge.SpaceRPCRequest {
	return &guestbridge.SpaceRPCRequest{SpaceId: "space-1", ServiceId: "git", MethodId: "Get"}
}

// TestSpaceServerWaitsForCalls checks that ServeListener returns only after the
// running call has ended.
func TestSpaceServerWaitsForCalls(t *testing.T) {
	// Run a call that takes a while to notice its cancellation.
	started := make(chan struct{})
	var ended atomic.Bool
	socket, stop := serveSpace(t, func(ctx context.Context, _, _ string, _ []byte) ([]byte, error) {
		// Outlive the stream for a moment.
		close(started)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond)
		ended.Store(true)
		return nil, ctx.Err()
	})
	client := dialSpace(t, socket)
	go func() { _, _ = client.ForwardSpaceRPC(t.Context(), spaceRequest()) }()
	<-started

	// Stop while it runs.
	stop()
	if !ended.Load() {
		t.Fatal("ServeListener returned before the call ended")
	}
}

// TestSpaceServerRefusesMount checks that a sandbox cannot mount a tree on the
// host.
func TestSpaceServerRefusesMount(t *testing.T) {
	socket, _ := serveSpace(t, func(context.Context, string, string, []byte) ([]byte, error) { return nil, nil })
	if err := dialSpace(t, socket).MountTmpfs(t.Context(), "/mnt/tree", false); err == nil {
		t.Fatal("the host accepted a mount from a sandbox")
	}
}

// TestSpaceServerLimitsCalls checks that a sandbox cannot run more than
// maxSpaceCalls calls at once, and that finished calls make room.
func TestSpaceServerLimitsCalls(t *testing.T) {
	// Count the calls that run together.
	var running, most atomic.Int32
	socket, _ := serveSpace(t, func(context.Context, string, string, []byte) ([]byte, error) {
		// Record the largest number of running calls.
		now := running.Add(1)
		defer running.Add(-1)
		for old := most.Load(); now > old && !most.CompareAndSwap(old, now); old = most.Load() {
		}
		time.Sleep(20 * time.Millisecond)
		return nil, nil
	})

	// Call from several connections at once.
	var wg sync.WaitGroup
	for range 4 {
		client := dialSpace(t, socket)
		for range 12 {
			wg.Go(func() {
				if _, err := client.ForwardSpaceRPC(t.Context(), spaceRequest()); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	if got := most.Load(); got > maxSpaceCalls || got < 2 {
		t.Fatalf("%d calls ran at once, want 2 to %d", got, maxSpaceCalls)
	}

	// One connection can make more calls than run at once.
	client := dialSpace(t, socket)
	for i := range 2 * maxConnStreams {
		if _, err := client.ForwardSpaceRPC(t.Context(), spaceRequest()); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
}

// TestSpaceServerLimitsConnections checks that a connection beyond
// maxSpaceConns waits until another closes.
func TestSpaceServerLimitsConnections(t *testing.T) {
	// Fill the server with connections that answer.
	socket, _ := serveSpace(t, func(context.Context, string, string, []byte) ([]byte, error) { return nil, nil })
	clients := make([]*Client, maxSpaceConns)
	for i := range clients {
		clients[i] = dialSpace(t, socket)
		if _, err := clients[i].ForwardSpaceRPC(t.Context(), spaceRequest()); err != nil {
			t.Fatal(err)
		}
	}

	// The next one gets no answer.
	extra := dialSpace(t, socket)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := extra.ForwardSpaceRPC(ctx, spaceRequest()); err == nil {
		t.Fatal("the server accepted too many connections")
	}

	// It is served once another closes.
	_ = clients[0].Close()
	if _, err := extra.ForwardSpaceRPC(t.Context(), spaceRequest()); err != nil {
		t.Fatal(err)
	}
}

// TestSpaceServerLimitsStreamData checks that the server stops a stream that
// sends more than a request can hold.
func TestSpaceServerLimitsStreamData(t *testing.T) {
	// Run a call that ends only when the server gives up its stream.
	canceled := make(chan struct{})
	socket, _ := serveSpace(t, func(ctx context.Context, _, _ string, _ []byte) ([]byte, error) {
		<-ctx.Done()
		close(canceled)
		return nil, ctx.Err()
	})
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client, err := srpc.NewClientWithConn(conn, true, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Keep sending after the request.
	req := spaceRequest()
	strm, err := client.NewStream(t.Context(), guestbridge.SRPCGuestBridgeServiceServiceID, "ForwardSpaceRPC", req)
	if err != nil {
		t.Fatal(err)
	}
	defer strm.Close()
	req.Payload = make([]byte, 1<<20)
	go func() {
		for range 2 * maxSpaceStreamBytes >> 20 {
			if strm.MsgSend(req) != nil {
				return
			}
		}
	}()
	select {
	case <-canceled:
	case <-time.After(20 * time.Second):
		t.Fatal("the server kept reading " + strconv.Itoa(2*maxSpaceStreamBytes>>20) + " MiB")
	}
}
