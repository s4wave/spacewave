package os_sources

import (
	"bytes"
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/os/sources/sourcestest"
)

// supersededEngine supersedes its first write commit, as another writer that
// moves the World head does, and counts the write transactions held open.
type supersededEngine struct {
	world.Engine
	writes     atomic.Int32
	superseded atomic.Bool
}

// NewTransaction opens a transaction whose commit may be superseded.
func (e *supersededEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	e.writes.Add(1)
	return &supersededTx{Tx: tx, engine: e}, nil
}

// supersededTx is a write transaction of a supersededEngine.
type supersededTx struct {
	world.Tx
	engine *supersededEngine
	ended  atomic.Bool
}

// Commit supersedes the engine's first commit and applies every later one.
func (t *supersededTx) Commit(ctx context.Context) error {
	if !t.engine.superseded.Swap(true) {
		t.Discard()
		return world.ErrSuperseded
	}
	t.end()
	return t.Tx.Commit(ctx)
}

// Discard discards the transaction.
func (t *supersededTx) Discard() {
	t.end()
	t.Tx.Discard()
}

// end removes the transaction from the open count once.
func (t *supersededTx) end() {
	if !t.ended.Swap(true) {
		t.engine.writes.Add(-1)
	}
}

// readerFunc is an io.Reader backed by a function.
type readerFunc func([]byte) (int, error)

// Read calls the function.
func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// TestTarImportsSurviveASupersededCommit requires each import to store the
// whole archive when its World commit has to run twice, and to read the archive
// while it holds no write transaction.
func TestTarImportsSurviveASupersededCommit(t *testing.T) {
	// Store an archive with one kernel and one module file.
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	files := map[string][]byte{
		"usr/lib/modules/6.12.9/vmlinuz":    []byte("vmlinuz-img"),
		"usr/lib/modules/6.12.9/fs/s4fs.ko": []byte("ko-bytes"),
	}
	archive := sourcestest.Tar(t, files, nil)
	stageRef, err := StoreBytesMapToUnixFS(ctx, tb.Engine, "os-sources/replay/stage", map[string][]byte{"rootfs.tar": archive}, time.Unix(1700000000, 0))
	if err != nil {
		t.Fatal(err)
	}

	// requireFiles checks that a tree and its counts describe each file once.
	requireFiles := func(t *testing.T, tree *ImportedTree, names ...string) {
		t.Helper()
		size := uint64(0)
		for _, name := range names {
			got, err := ReadUnixFSFile(ctx, tb.WorldState, tree.RootRef, name)
			if err != nil || !bytes.Equal(got, files[name]) {
				t.Errorf("read %s = %q, %v", name, got, err)
			}
			size += uint64(len(files[name]))
		}
		if tree.FileCount != len(names) || uint64(tree.TotalBytes) != size {
			t.Errorf("tree counts %d files and %d bytes, want %d and %d", tree.FileCount, tree.TotalBytes, len(names), size)
		}
	}
	const vmlinuz, module = "usr/lib/modules/6.12.9/vmlinuz", "usr/lib/modules/6.12.9/fs/s4fs.ko"

	t.Run("archive reader", func(t *testing.T) {
		// Import from a reader that watches the engine's write transactions.
		engine := &supersededEngine{Engine: tb.Engine}
		src := bytes.NewReader(archive)
		held := false
		tree, err := ImportTarToUnixFS(ctx, engine, "os-sources/replay/reader", readerFunc(func(p []byte) (int, error) {
			held = held || engine.writes.Load() != 0
			return io.LimitReader(src, 512).Read(p)
		}), TarImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if held {
			t.Error("the archive was read while a write transaction was open")
		}
		requireFiles(t, tree, vmlinuz, module)
	})

	t.Run("archive in UnixFS", func(t *testing.T) {
		tree, err := ImportTarFromUnixFS(ctx, &supersededEngine{Engine: tb.Engine}, "os-sources/replay/unixfs", stageRef, "rootfs.tar", TarImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		requireFiles(t, tree, vmlinuz, module)
	})

	t.Run("role trees", func(t *testing.T) {
		// Split the archive into the kernel and its modules.
		trees, err := ImportRoleTreesFromUnixFS(ctx, &supersededEngine{Engine: tb.Engine}, stageRef, "rootfs.tar", map[OutputRole]string{
			OutputRoleKernel:  "os-sources/replay/kernel",
			OutputRoleModules: "os-sources/replay/modules",
		}, func(clean string) OutputRole {
			if clean == vmlinuz {
				return OutputRoleKernel
			}
			return OutputRoleModules
		}, TarImportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		requireFiles(t, trees[OutputRoleKernel], vmlinuz)
		requireFiles(t, trees[OutputRoleModules], module)
	})
}
