//go:build !js

package sdk_world_engine_test

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// workEngine counts the read transactions opened on a World engine.
type workEngine struct {
	world.Engine
	// reads is the number of read transactions opened.
	reads atomic.Int64
}

// NewTransaction counts a read transaction.
func (e *workEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	if !write {
		e.reads.Add(1)
	}
	return e.Engine.NewTransaction(ctx, write)
}

// TestSDKWorkPerChangedObject waits on every object of a World through single
// calls, changes one object, and expects one answer and the same number of
// read transactions whether 10 or 100 objects are waited on.
func TestSDKWorkPerChangedObject(t *testing.T) {
	for _, n := range []int{10, 100} {
		t.Run(strconv.Itoa(n), func(t *testing.T) { checkWorkPerChange(t, n) })
	}
}

// checkWorkPerChange counts the work of one change among n waited objects.
func checkWorkPerChange(t *testing.T, n int) {
	// Serve a World of n objects, all at the same revision.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb := world_testbed.MustDefault(t, t.Context())
	defer tb.Release()
	engine := &workEngine{Engine: tb.Engine}
	root := resource_world.NewMount(tb.Logger, tb.Bus, nil).NewEngineResource(engine, nil)
	defer root.Close()
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(root.GetMux(), "").Register(mux); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, n)
	for i := range keys {
		keys[i] = "object/" + strconv.Itoa(i)
		putWatched(ctx, t, tb.Engine, keys[i], "x")
	}

	// Read every root in one call.
	client := dialApp(ctx, t, mux)
	refs, err := world.GetObjectRootRefsBatch(ctx, world.NewEngineWorldState(client, false), keys)
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.reads.Load(); got != 1 || len(refs) != n {
		t.Fatalf("reading %d roots returned %d with %d read transactions, want 1", n, len(refs), got)
	}

	// Wait for the next revision of each, then let the calls reach the World.
	type answer struct {
		index int
		rev   uint64
		err   error
	}
	answers := make(chan answer, n)
	for i, ref := range refs {
		go func() {
			rev, err := client.WaitObjectRev(ctx, ref.ObjectKey, ref.Rev+1, false)
			answers <- answer{i, rev, err}
		}()
	}
	time.Sleep(100 * time.Millisecond)

	// Change one object.
	before := engine.reads.Load()
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := world.MustGetObject(ctx, ws, keys[3])
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		_, err = obj.IncrementRev(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Only its call answers, and the World opens no read transaction for any.
	if got, want := receive(t, answers), (answer{3, refs[3].Rev + 1, nil}); got != want {
		t.Fatalf("answered %+v, want %+v", got, want)
	}
	if got := engine.reads.Load() - before; got != 0 {
		t.Errorf("one change among %d waits opened %d read transactions, want 0", n, got)
	}
	cancel()
	for range n - 1 {
		if got := receive(t, answers); got.err == nil {
			t.Errorf("answered %+v for an unchanged object", got)
		}
	}
}
