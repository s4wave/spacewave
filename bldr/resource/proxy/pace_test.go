package resource_proxy_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/echo"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_proxy "github.com/s4wave/spacewave/bldr/resource/proxy"
)

// slowRoutes counts the routes being opened and holds each until pass closes.
type slowRoutes struct {
	resource.SRPCResourceServiceClient
	opening *atomic.Int64
	pass    chan struct{}
}

// ResourceRpc opens a route once pass closes.
func (s *slowRoutes) ResourceRpc(ctx context.Context) (resource.SRPCResourceService_ResourceRpcClient, error) {
	s.opening.Add(1)
	select {
	case <-s.pass:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return s.SRPCResourceServiceClient.ResourceRpc(ctx)
}

// serveRoot connects a client to service and returns the client of its root.
func serveRoot(t *testing.T, ctx context.Context, service resource.SRPCResourceServiceServer) srpc.Client {
	t.Helper()
	mux := srpc.NewMux()
	if err := resource.SRPCRegisterResourceService(mux, service); err != nil {
		t.Fatal(err)
	}
	client, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Release)
	root := client.AccessRootResource()
	t.Cleanup(root.Release)
	rootClient, err := root.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	return rootClient
}

// openWatch opens a watch on client and receives its first view.
func openWatch(t *testing.T, ctx context.Context, client srpc.Client) srpc.Stream {
	t.Helper()
	watch, err := client.NewStream(ctx, viewService, "Watch", srpc.NewRawMessage(nil, false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = watch.Close() })
	if err := watch.MsgRecv(srpc.NewRawMessage(nil, false)); err != nil {
		t.Fatal(err)
	}
	return watch
}

// watchThrough opens a watch through a proxy of its own on pace, to the
// upstream that dial returns.
func watchThrough(t *testing.T, ctx context.Context, pace *resource_proxy.Pace, dial resource_proxy.Dialer) srpc.Stream {
	t.Helper()
	return openWatch(t, ctx, serveRoot(t, ctx, resource_proxy.NewProxy(ctx, rules, dial).SetPace(pace)))
}

// TestProxyPacesReopenedWatches replaces the upstream under three open watches
// with a pace of one. Only one of them opens again while the new upstream is
// slow to answer, a call made meanwhile does not wait for them, and all three
// resume in the end.
func TestProxyPacesReopenedWatches(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	// Serve a client through the proxy. The second upstream opens its routes
	// only when the test lets it.
	first, second := newBackend(1), newBackend(2)
	var opening atomic.Int64
	pass := make(chan struct{})
	proxy := resource_proxy.NewProxy(ctx, rules, func(context.Context) (resource.SRPCResourceServiceClient, error) {
		if !first.dead.Load() {
			return resource.NewSRPCResourceServiceClient(srpc.NewClient(first.open)), nil
		}
		service := resource.NewSRPCResourceServiceClient(srpc.NewClient(second.open))
		return &slowRoutes{SRPCResourceServiceClient: service, opening: &opening, pass: pass}, nil
	}).SetPace(resource_proxy.NewPace(1))
	rootClient := serveRoot(t, ctx, proxy)

	// Open three watches and receive their first view.
	var watches [3]srpc.Stream
	for i := range watches {
		watches[i] = openWatch(t, ctx, rootClient)
	}

	// waitOpening waits until n routes are being opened, and fails when more
	// are a moment later.
	waitOpening := func(n int64, what string) {
		t.Helper()
		for opening.Load() < n {
			if ctx.Err() != nil {
				t.Fatalf("%s: %d routes being opened, want %d", what, opening.Load(), n)
			}
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		if got := opening.Load(); got != n {
			t.Fatalf("%s: %d routes being opened, want %d", what, got, n)
		}
	}

	// Replace the upstream. One watch opens again, and a call goes ahead of
	// the other two.
	first.kill()
	waitOpening(1, "after the restart")
	echoed := make(chan error, 1)
	go func() {
		_, err := echo.NewSRPCEchoerClient(rootClient).Echo(ctx, &echo.EchoMsg{Body: "now"})
		echoed <- err
	}()
	waitOpening(2, "with a call")

	// Let the routes open. The call answers and every watch resumes.
	close(pass)
	if err := <-echoed; err != nil {
		t.Fatal(err)
	}
	for i, watch := range watches {
		msg := srpc.NewRawMessage(nil, false)
		if err := watch.MsgRecv(msg); err != nil {
			t.Fatal(err)
		}
		if string(msg.GetData()) != string(viewFrame("changed", "v2")) {
			t.Fatalf("watch %d received %x after the restart, want v2", i, msg.GetData())
		}
	}
}

// TestProxyLostUpstreamKeepsNoTurn lets one client's new upstream stall while
// it opens a watch again on a pace of one, and then loses that upstream. The
// watch of a second client, whose upstream answers, resumes.
func TestProxyLostUpstreamKeepsNoTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pace := resource_proxy.NewPace(1)

	// The first client's second upstream never opens a route.
	stalledFirst, stalledSecond := newBackend(1), newBackend(2)
	var opening atomic.Int64
	watchThrough(t, ctx, pace, func(context.Context) (resource.SRPCResourceServiceClient, error) {
		if !stalledFirst.dead.Load() {
			return resource.NewSRPCResourceServiceClient(srpc.NewClient(stalledFirst.open)), nil
		}
		if stalledSecond.dead.Load() {
			return nil, context.Canceled
		}
		service := resource.NewSRPCResourceServiceClient(srpc.NewClient(stalledSecond.open))
		return &slowRoutes{SRPCResourceServiceClient: service, opening: &opening, pass: make(chan struct{})}, nil
	})
	first, second := newBackend(1), newBackend(2)
	watch := watchThrough(t, ctx, pace, func(context.Context) (resource.SRPCResourceServiceClient, error) {
		if !first.dead.Load() {
			return resource.NewSRPCResourceServiceClient(srpc.NewClient(first.open)), nil
		}
		return resource.NewSRPCResourceServiceClient(srpc.NewClient(second.open)), nil
	})

	// Let the first client take the only turn, and then lose its upstream.
	stalledFirst.kill()
	for opening.Load() == 0 {
		if ctx.Err() != nil {
			t.Fatal("the first client's watch did not open again")
		}
		time.Sleep(time.Millisecond)
	}
	first.kill()
	stalledSecond.kill()

	// The second client's watch gets the turn.
	msg := srpc.NewRawMessage(nil, false)
	if err := watch.MsgRecv(msg); err != nil {
		t.Fatal(err)
	}
	if string(msg.GetData()) != string(viewFrame("changed", "v2")) {
		t.Fatalf("received %x after the restart, want v2", msg.GetData())
	}
}

// countedRoutes counts the client routes a proxy carries.
type countedRoutes struct {
	resource.SRPCResourceServiceServer
	carried atomic.Int64
}

// ResourceRpc carries one route.
func (c *countedRoutes) ResourceRpc(strm resource.SRPCResourceService_ResourceRpcStream) error {
	c.carried.Add(1)
	defer c.carried.Add(-1)
	return c.SRPCResourceServiceServer.ResourceRpc(strm)
}

// TestProxyClosedWatchLeavesTheLine closes watches that wait for a turn which
// another client keeps. The proxy ends each of them without a turn.
func TestProxyClosedWatchLeavesTheLine(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	pace := resource_proxy.NewPace(1)

	// One client takes the only turn, on an upstream that never answers.
	stalledFirst, stalledSecond := newBackend(1), newBackend(2)
	var stalled atomic.Int64
	watchThrough(t, ctx, pace, func(context.Context) (resource.SRPCResourceServiceClient, error) {
		if !stalledFirst.dead.Load() {
			return resource.NewSRPCResourceServiceClient(srpc.NewClient(stalledFirst.open)), nil
		}
		service := resource.NewSRPCResourceServiceClient(srpc.NewClient(stalledSecond.open))
		return &slowRoutes{SRPCResourceServiceClient: service, opening: &stalled, pass: make(chan struct{})}, nil
	})
	stalledFirst.kill()
	await := func(what string, done func() bool) {
		t.Helper()
		for !done() && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}

		// The end of ctx also ends every watch, so it proves nothing.
		if ctx.Err() != nil {
			t.Fatal(what)
		}
	}
	await("the first client's watch did not open again", func() bool { return stalled.Load() == 1 })

	// Replace the upstream under another client's watches. A call answered by
	// the new one shows that they wait.
	first, second := newBackend(1), newBackend(2)
	routes := &countedRoutes{SRPCResourceServiceServer: resource_proxy.NewProxy(ctx, rules, func(context.Context) (resource.SRPCResourceServiceClient, error) {
		if !first.dead.Load() {
			return resource.NewSRPCResourceServiceClient(srpc.NewClient(first.open)), nil
		}
		return resource.NewSRPCResourceServiceClient(srpc.NewClient(second.open)), nil
	}).SetPace(pace)}
	client := serveRoot(t, ctx, routes)
	var watches [5]srpc.Stream
	for i := range watches {
		watches[i] = openWatch(t, ctx, client)
	}
	first.kill()
	if _, err := echo.NewSRPCEchoerClient(client).Echo(ctx, &echo.EchoMsg{Body: "now"}); err != nil {
		t.Fatal(err)
	}
	await("the watches do not wait", func() bool { return routes.carried.Load() == int64(len(watches)) })

	// Close them. The turn is still taken.
	for _, watch := range watches {
		_ = watch.Close()
	}
	await("closed watches still wait for a turn", func() bool { return routes.carried.Load() == 0 })
}
