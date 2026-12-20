package plugin_host_test

import (
	"context"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	starpc_mock "github.com/aperturerobotics/starpc/mock"
	"github.com/aperturerobotics/starpc/srpc"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
)

// TestServeHostCalls closes the transport under n blocked host calls whose
// handlers take 50ms to unwind. ServeHostCalls must return only after every
// handler returned.
func TestServeHostCalls(t *testing.T) {
	for _, n := range []int{1, 64} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			// Register a mock whose calls wait for their context, then unwind.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var entered sync.WaitGroup
			entered.Add(n)
			var running atomic.Int32
			mux := srpc.NewMux()
			mock := &starpc_mock.MockServer{MockRequestCb: func(ctx context.Context, _ *starpc_mock.MockMsg) (*starpc_mock.MockMsg, error) {
				// Count the handler as running until it returns.
				running.Add(1)
				defer running.Add(-1)
				entered.Done()
				<-ctx.Done()
				time.Sleep(50 * time.Millisecond)
				return nil, ctx.Err()
			}}
			if err := mock.Register(mux); err != nil {
				t.Fatal(err)
			}

			// Connect a host and a plugin side over an in-memory pipe.
			hostConn, pluginConn := net.Pipe()
			hostMc, err := srpc.NewMuxedConn(hostConn, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			pluginMc, err := srpc.NewMuxedConn(pluginConn, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer pluginMc.Close()
			done := make(chan error, 1)
			go func() { done <- plugin_host.ServeHostCalls(ctx, hostMc, mux) }()

			// Block n calls, then close the host side.
			client := starpc_mock.NewSRPCMockClient(srpc.NewClientWithMuxedConn(pluginMc))
			for range n {
				go func() { _, _ = client.MockRequest(ctx, &starpc_mock.MockMsg{}) }()
			}
			entered.Wait()
			_ = hostMc.Close()
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("ServeHostCalls did not return after the transport closed")
			}
			if r := running.Load(); r != 0 {
				t.Fatalf("%d of %d handlers outlived ServeHostCalls", r, n)
			}
		})
	}
}
