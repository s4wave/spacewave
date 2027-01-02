package os_build_test

import (
	"context"
	"io/fs"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
)

// writeCountingEngine counts the write transactions held open on an engine.
type writeCountingEngine struct {
	world.Engine
	open atomic.Int32
}

// NewTransaction opens a transaction and counts it while it can write.
func (e *writeCountingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	e.open.Add(1)
	return &countedTx{Tx: tx, engine: e}, nil
}

// countedTx is a write transaction of a writeCountingEngine.
type countedTx struct {
	world.Tx
	engine *writeCountingEngine
	ended  atomic.Bool
}

// Commit ends and commits the transaction.
func (t *countedTx) Commit(ctx context.Context) error {
	defer t.end()
	return t.Tx.Commit(ctx)
}

// Discard ends and discards the transaction.
func (t *countedTx) Discard() {
	defer t.end()
	t.Tx.Discard()
}

// end removes the transaction from the open count once.
func (t *countedTx) end() {
	if !t.ended.Swap(true) {
		t.engine.open.Add(-1)
	}
}

// openFuncFS calls onOpen before it opens each file.
type openFuncFS struct {
	fs.FS
	onOpen func()
}

// Open opens name.
func (f openFuncFS) Open(name string) (fs.File, error) {
	f.onOpen()
	return f.FS.Open(name)
}

// TestStoreFSAsWorldObjectReadsSourceOutsideWriter requires a tree copy to
// leave the World writer free while it reads the source, both when it creates
// the object and when it replaces the object's tree.
func TestStoreFSAsWorldObjectReadsSourceOutsideWriter(t *testing.T) {
	// Open a World that counts its write transactions.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	engine := &writeCountingEngine{Engine: tb.Engine}

	for _, content := range []string{"first", "second"} {
		// Store a tree whose reads look for an open write transaction.
		held := false
		src := openFuncFS{
			FS:     fstest.MapFS{"dir/" + content: {Data: []byte(content), Mode: 0o644}},
			onOpen: func() { held = held || engine.open.Load() != 0 },
		}
		ref, err := os_build.StoreFSAsWorldObject(ctx, engine, "os-build/test/tree", src, time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if held {
			t.Errorf("%s: the source was read while a write transaction was open", content)
		}

		// Require the object to hold only the new tree.
		obj, err := world.MustGetObject(ctx, tb.WorldState, "os-build/test/tree")
		if err != nil {
			t.Fatal(err)
		}
		objRef, _, err := obj.GetRootRef(ctx)
		world.ReleaseObjectState(obj)
		if err != nil || !objRef.GetRootRef().EqualsRef(ref) {
			t.Fatalf("object root = %v, %v, want %v", objRef, err, ref)
		}
		tree, err := os_build.InspectUnixFSTree(ctx, tb.WorldState, "tree", ref)
		if err != nil {
			t.Fatal(err)
		}
		if len(tree.Entries) != 1 || tree.Entries[0].Path != "dir/"+content {
			t.Errorf("%s: entries = %+v", content, tree.Entries)
		}
	}
}
