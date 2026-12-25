package space_unixfs

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
)

// stalledOpenWorld stalls the first read that opens an object cursor.
type stalledOpenWorld struct {
	world.WorldState
	// lookups counts the type lookups. The first resolves the projected path,
	// the second opens the object.
	lookups atomic.Int32
	// opening closes when the open stalls.
	opening chan struct{}
	// resume lets the stalled open continue.
	resume chan struct{}
}

// LookupGraphQuads stalls the second lookup until resume closes.
func (w *stalledOpenWorld) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	if w.lookups.Add(1) == 2 {
		close(w.opening)
		<-w.resume
	}
	return w.WorldState.LookupGraphQuads(ctx, filter, limit)
}

// proxyResult is the result of one GetProxyCursor.
type proxyResult struct {
	cursor unixfs.FSCursor
	err    error
}

// startStalledOpen returns a projected object mount whose first open is stalled.
// opened receives the result of the stalled open.
func startStalledOpen(t *testing.T) (*FSCursor, *stalledOpenWorld, <-chan proxyResult) {
	// Create a UnixFS object to project.
	t.Helper()
	ctx, le, wtb := setupFSCursorTestbed(t)
	addUnixFSLookupController(t, ctx, wtb, "test-stalled-open")
	if _, _, err := unixfs_world.FsInit(
		ctx, world.NewEngineWorldState(wtb.Engine, true), wtb.Volume.GetPeerID(), "docs/demo",
		unixfs_world.FSType_FSType_FS_NODE, nil, true, time.Now(),
	); err != nil {
		t.Fatal(err)
	}

	// Open the mount of the object and wait until the open stalls.
	ws := &stalledOpenWorld{
		WorldState: world.NewEngineWorldState(wtb.Engine, false),
		opening:    make(chan struct{}),
		resume:     make(chan struct{}),
	}
	cursor := NewFSCursor(le, ws, 1, "space")
	for _, name := range []string{"u", "1", "so", "space", "-", "docs", "demo", projectedMountName} {
		cursor = cursor.buildChild(name)
	}
	t.Cleanup(cursor.Release)
	opened := make(chan proxyResult, 1)
	go func() {
		proxy, err := cursor.GetProxyCursor(ctx)
		opened <- proxyResult{proxy, err}
	}()
	<-ws.opening
	return cursor, ws, opened
}

// TestFSCursorReleaseDuringOpen checks that Release does not wait for an object
// cursor that is still opening, and that the late cursor is not handed out.
func TestFSCursorReleaseDuringOpen(t *testing.T) {
	// Release the projection while its object cursor is opening.
	cursor, ws, opened := startStalledOpen(t)
	released := make(chan struct{})
	go func() {
		cursor.Release()
		close(released)
	}()
	select {
	case <-released:
	case <-time.After(10 * time.Second):
		close(ws.resume)
		t.Fatal("Release waited for the object cursor to open")
	}

	// The open that ends later reports the release.
	close(ws.resume)
	if res := <-opened; !errors.Is(res.err, unixfs_errors.ErrReleased) || res.cursor != nil {
		t.Fatalf("open after Release returned cursor %v and error %v", res.cursor, res.err)
	}
}

// TestFSCursorConcurrentOpenSharesCursor checks that one stalled open does not
// block another caller, and that both use the same live cursor.
func TestFSCursorConcurrentOpenSharesCursor(t *testing.T) {
	// Open the mount a second time while the first open is stalled.
	cursor, ws, opened := startStalledOpen(t)
	second := make(chan proxyResult, 1)
	go func() {
		proxy, err := cursor.GetProxyCursor(context.Background())
		second <- proxyResult{proxy, err}
	}()
	var kept proxyResult
	select {
	case kept = <-second:
	case <-time.After(10 * time.Second):
		close(ws.resume)
		t.Fatal("a stalled open blocked another caller")
	}
	if kept.err != nil || kept.cursor == nil {
		t.Fatalf("second open returned cursor %v and error %v", kept.cursor, kept.err)
	}

	// The first open adopts the cursor the second one kept.
	close(ws.resume)
	res := <-opened
	if res.err != nil || res.cursor != kept.cursor || res.cursor.CheckReleased() {
		t.Fatalf("first open returned cursor %v and error %v, want the kept cursor", res.cursor, res.err)
	}
}
