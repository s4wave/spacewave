package unixfs_rpc_server

import (
	"context"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_client "github.com/s4wave/spacewave/db/unixfs/rpc/client"
)

// TestLookupReplyAfterCallerCancel checks that a lookup reply arriving after
// its caller gave up does not pin the handle it carries.
func TestLookupReplyAfterCallerCancel(t *testing.T) {
	// Serve a gated root so the lookup is in flight when the caller cancels.
	ctx := t.Context()
	root := newGatedFSCursor(t)
	svc, c := serveTestFSCursorClient(t, root)
	defer c.Release()
	rootOps := testRootOps(t, c)
	base := len(liveFSCursorHandles(svc))

	// Cancel the caller while the server resolves the lookup.
	lctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		cursor, err := rootOps.Lookup(lctx, "d")
		if err == nil {
			cursor.Release()
		}
		done <- err
	}()
	<-root.entered
	cancel()
	if err := <-done; err == nil {
		t.Fatal("expected the canceled lookup to fail")
	}

	// Let the server finish the lookup and reply to the departed caller.
	close(root.gate)
	waitFSCursorHandles(t, svc, base)
}

// TestDisconnectDuringFirstLookup checks that a reference added for a client
// that disconnected while the first lookup of a path resolved does not pin the
// handle.
func TestDisconnectDuringFirstLookup(t *testing.T) {
	// Serve a gated root so the first lookup of d is resolving.
	ctx := t.Context()
	root := newGatedFSCursor(t)
	svc, c := serveTestFSCursorClient(t, root)
	rootOps := testRootOps(t, c)
	base := len(liveFSCursorHandles(svc))
	done := make(chan error, 1)
	go func() {
		cursor, err := rootOps.Lookup(ctx, "d")
		if err == nil {
			cursor.Release()
		}
		done <- err
	}()
	<-root.entered

	// Disconnect and wait for the server to drop the client.
	c.Release()
	waitFSCursorClientsGone(t, svc)

	// Finish the lookup after the client's cleanup ran.
	close(root.gate)
	<-done
	waitFSCursorHandles(t, svc, base)
}

// TestProxyReplyAfterCallerCancel checks that a proxy reply arriving after its
// caller gave up does not pin the handle it carries, and that the client keeps
// its root.
func TestProxyReplyAfterCallerCancel(t *testing.T) {
	// Serve a root whose proxy is in flight when the caller cancels.
	root := newGatedProxyFSCursor(t)
	svc, c := serveTestFSCursorClient(t, root)
	defer c.Release()
	base := len(liveFSCursorHandles(svc))

	// Cancel the caller while the server resolves the proxy.
	lctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		proxy, err := c.GetProxyCursor(lctx)
		if proxy != nil {
			proxy.Release()
		}
		done <- err
	}()
	<-root.entered
	cancel()
	if err := <-done; err == nil {
		t.Fatal("expected the canceled proxy call to fail")
	}

	// Let the server finish the proxy and reply to the departed caller.
	close(root.gate)
	waitFSCursorProxiesResolved(t, svc)
	waitFSCursorHandles(t, svc, base)
	if c.CheckReleased() {
		t.Fatal("client root released after a canceled proxy call")
	}
}

// TestDisconnectDuringProxyResolve checks that a reference added for a client
// that disconnected while its proxy resolved does not pin the proxy handle.
func TestDisconnectDuringProxyResolve(t *testing.T) {
	// Serve a root whose proxy is resolving when the client disconnects.
	root := newGatedProxyFSCursor(t)
	svc, c := serveTestFSCursorClient(t, root)
	base := len(liveFSCursorHandles(svc))
	done := make(chan error, 1)
	go func() {
		proxy, err := c.GetProxyCursor(t.Context())
		if proxy != nil {
			proxy.Release()
		}
		done <- err
	}()
	<-root.entered

	// Disconnect and wait for the server to drop the client.
	c.Release()
	waitFSCursorClientsGone(t, svc)

	// Finish the proxy after the client's cleanup ran.
	close(root.gate)
	<-done
	waitFSCursorProxiesResolved(t, svc)
	waitFSCursorHandles(t, svc, base)
}

// TestLookupCancelStorm cancels lookups at random points for two seconds and
// checks that every reference returns once each received cursor is released.
func TestLookupCancelStorm(t *testing.T) {
	// Serve an ungated filesystem so cancellation races the reply.
	ctx := t.Context()
	root, err := unixfs_iofs.NewFSCursor(testMapFS())
	if err != nil {
		t.Fatal(err)
	}
	svc, c := serveTestFSCursorClient(t, root)
	defer c.Release()
	rootOps := testRootOps(t, c)
	base := len(liveFSCursorHandles(svc))

	// Cancel each lookup after a delay spread around the reply time.
	var canceled, total int
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); total++ {
		lctx, cancel := context.WithCancel(ctx)
		timer := time.AfterFunc(time.Duration(total%50)*time.Microsecond, cancel)
		cursor, err := rootOps.Lookup(lctx, "d")
		timer.Stop()
		cancel()
		if err != nil {
			canceled++
			continue
		}
		cursor.Release()
	}
	t.Logf("canceled %d of %d lookups", canceled, total)
	waitFSCursorHandles(t, svc, base)
}

// gatedFSCursor wraps a cursor so the first Lookup on its ops blocks until
// gate closes, then completes even if the caller's context ended.
type gatedFSCursor struct {
	unixfs.FSCursor
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

// gatedFSCursorOps holds Lookup on the gate of its cursor.
type gatedFSCursorOps struct {
	unixfs.FSCursorOps
	g *gatedFSCursor
}

// newGatedFSCursor wraps a small read-only filesystem.
func newGatedFSCursor(t *testing.T) *gatedFSCursor {
	root, err := unixfs_iofs.NewFSCursor(testMapFS())
	if err != nil {
		t.Fatal(err)
	}
	return &gatedFSCursor{FSCursor: root, entered: make(chan struct{}), gate: make(chan struct{})}
}

// GetProxyCursor makes the gated cursor the root the client resolves.
func (g *gatedFSCursor) GetProxyCursor(context.Context) (unixfs.FSCursor, error) {
	return nil, nil
}

// GetCursorOps wraps the ops so Lookup waits on the gate.
func (g *gatedFSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	ops, err := g.FSCursor.GetCursorOps(ctx)
	if err != nil || ops == nil {
		return ops, err
	}
	return &gatedFSCursorOps{FSCursorOps: ops, g: g}, nil
}

// Lookup signals entry, waits for the gate, and resolves the child.
func (o *gatedFSCursorOps) Lookup(ctx context.Context, name string) (unixfs.FSCursor, error) {
	o.g.once.Do(func() { close(o.g.entered) })
	<-o.g.gate
	return o.FSCursorOps.Lookup(context.WithoutCancel(ctx), name)
}

// gatedProxyFSCursor holds GetProxyCursor on the gate, then redirects to a
// fresh cursor over the same filesystem.
type gatedProxyFSCursor struct {
	*gatedFSCursor
}

// newGatedProxyFSCursor wraps a small read-only filesystem.
func newGatedProxyFSCursor(t *testing.T) gatedProxyFSCursor {
	return gatedProxyFSCursor{gatedFSCursor: newGatedFSCursor(t)}
}

// GetProxyCursor signals entry, waits for the gate, and returns the redirect.
func (g gatedProxyFSCursor) GetProxyCursor(context.Context) (unixfs.FSCursor, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.gate
	return unixfs_iofs.NewFSCursor(testMapFS())
}

// testMapFS is a small filesystem with one directory.
func testMapFS() fstest.MapFS {
	return fstest.MapFS{
		"d/f": {Data: []byte("hello")},
		"e":   {Data: []byte("e")},
	}
}

// serveTestFSCursorClient serves root over an in-memory pipe and connects a
// cursor client.
func serveTestFSCursorClient(t *testing.T, root unixfs.FSCursor) (*FSCursorService, *unixfs_rpc_client.FSCursorClient) {
	svc := NewFSCursorService(root)
	mux := srpc.NewMux()
	if err := unixfs_rpc.SRPCRegisterFSCursorService(mux, svc); err != nil {
		t.Fatal(err)
	}
	rpc := unixfs_rpc.NewSRPCFSCursorServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	c, err := unixfs_rpc_client.BuildFSCursorClient(t.Context(), rpc)
	if err != nil {
		t.Fatal(err)
	}
	return svc, c
}

// testRootOps follows the client's proxies and returns the root ops.
func testRootOps(t *testing.T, c *unixfs_rpc_client.FSCursorClient) unixfs.FSCursorOps {
	var root unixfs.FSCursor = c
	for {
		proxy, err := root.GetProxyCursor(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if proxy == nil {
			break
		}
		root = proxy
	}
	ops, err := root.GetCursorOps(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return ops
}

// liveFSCursorHandles returns the server's live handles and their reference
// counts.
func liveFSCursorHandles(svc *FSCursorService) map[uint64]int {
	svc.mtx.Lock()
	defer svc.mtx.Unlock()
	out := make(map[uint64]int, len(svc.handleIDToCursor))
	for id, cursor := range svc.handleIDToCursor {
		out[id] = len(cursor.clients)
	}
	return out
}

// waitFSCursorHandles waits up to two seconds for the live handle count to
// return to want.
func waitFSCursorHandles(t *testing.T, svc *FSCursorService, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		live := liveFSCursorHandles(svc)
		if len(live) == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %d live handles, have handle to reference count %v", want, live)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitFSCursorClientsGone waits up to two seconds for the server to run every
// client's disconnect cleanup.
func waitFSCursorClientsGone(t *testing.T, svc *FSCursorService) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		svc.mtx.Lock()
		n := len(svc.clients)
		svc.mtx.Unlock()
		if n == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected no clients, have %d", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitFSCursorProxiesResolved waits up to two seconds until the server has no
// proxy resolve in flight, so a reference its reply recorded is visible.
func waitFSCursorProxiesResolved(t *testing.T, svc *FSCursorService) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		var resolving bool
		svc.mtx.Lock()
		for _, cursor := range svc.handleIDToCursor {
			if cursor.proxyHandleID != nil && *cursor.proxyHandleID == 0 {
				resolving = true
			}
		}
		svc.mtx.Unlock()
		if !resolving {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("expected no proxy resolve in flight")
		}
		time.Sleep(5 * time.Millisecond)
	}
}
