package unixfs_rpc_client

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	billy_util "github.com/go-git/go-billy/v6/util"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_server "github.com/s4wave/spacewave/db/unixfs/rpc/server"
	"github.com/sirupsen/logrus"
)

// testFileSize is the size of each file served by newTestFSCursorService.
const testFileSize = 40000

// newTestFSCursorService serves a block filesystem holding the named files
// over an in-process RPC pipe and returns a client for it.
func newTestFSCursorService(t *testing.T, names ...string) unixfs_rpc.SRPCFSCursorServiceClient {
	// Build an empty directory root in a testbed block store.
	ctx := t.Context()
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	oc.SetRootRef(rootRef)
	fs := unixfs_block_fs.NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc)

	// Write the files through a local handle.
	local, err := unixfs.NewFSHandle(fs)
	if err != nil {
		t.Fatal(err)
	}
	bfs := unixfs_billy.NewBillyFilesystem(ctx, local, "", time.Now())
	for _, name := range names {
		if err := billy_util.WriteFile(bfs, name, make([]byte, testFileSize), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Serve the filesystem over an in-process RPC pipe.
	mux := srpc.NewMux()
	if err := unixfs_rpc.SRPCRegisterFSCursorService(mux, unixfs_rpc_server.NewFSCursorService(fs)); err != nil {
		t.Fatal(err)
	}
	client := srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))
	return unixfs_rpc.NewSRPCFSCursorServiceClient(client)
}

// TestLookupSurvivesSiblingRelease checks that releasing one lookup of a path
// leaves a second lookup of the same path readable.
func TestLookupSurvivesSiblingRelease(t *testing.T) {
	// Connect a cursor client to a filesystem holding one file.
	ctx := t.Context()
	client, err := BuildFSCursorClient(ctx, newTestFSCursorService(t, "f.mjs"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Release()
	var root unixfs.FSCursor = client
	for {
		proxy, err := root.GetProxyCursor(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if proxy == nil {
			break
		}
		root = proxy
	}
	rootOps, err := root.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Look up the same name twice; the server returns the same handle.
	a, err := rootOps.Lookup(ctx, "f.mjs")
	if err != nil {
		t.Fatal(err)
	}
	b, err := rootOps.Lookup(ctx, "f.mjs")
	if err != nil {
		t.Fatal(err)
	}
	if aID, bID := a.(*remoteFSCursor).cursorHandleID, b.(*remoteFSCursor).cursorHandleID; aID != bID {
		t.Fatalf("expected one shared handle, got %d and %d", aID, bID)
	}

	// Release the first lookup, then read through the second.
	a.Release()
	bOps, err := b.GetCursorOps(ctx)
	if err != nil {
		t.Fatalf("second lookup after first release: get ops: %v", err)
	}
	n, err := bOps.ReadAt(ctx, 0, make([]byte, 8192))
	if err != nil {
		t.Fatalf("second lookup after first release: read: %v", err)
	}
	if n != 8192 {
		t.Fatalf("expected 8192 bytes, read %d", n)
	}
}

// TestConcurrentLookupRelease reads the same files from many goroutines, each
// with its own lookup and release, as an HTTP file server does per request.
func TestConcurrentLookupRelease(t *testing.T) {
	// Serve a few files under shared directories to one cursor client.
	ctx := t.Context()
	names := []string{"ui/list/a.mjs", "ui/list/b.mjs", "ui/list/c.mjs", "ui/d.mjs"}
	root, err := unixfs.NewFSHandle(NewFSCursor(ctx, newTestFSCursorService(t, names...)))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()

	// Read each file repeatedly from concurrent requests.
	var failures atomic.Int64
	var first atomic.Value
	var wg sync.WaitGroup
	deadline := time.Now().Add(2 * time.Second)
	for g := range 16 {
		wg.Go(func() {
			for i := 0; time.Now().Before(deadline); i++ {
				name := names[(g+i)%len(names)]
				if err := readTestFile(ctx, root, name); err != nil && failures.Add(1) == 1 {
					first.Store(name + ": " + err.Error())
				}
			}
		})
	}
	wg.Wait()
	if f := failures.Load(); f != 0 {
		t.Fatalf("%d failed reads, first: %v", f, first.Load())
	}
}

// readTestFile looks up name from a clone of root and reads it to the end.
func readTestFile(ctx context.Context, root *unixfs.FSHandle, name string) error {
	// Look up the file from a clone, releasing both handles on return.
	h, err := root.Clone(ctx)
	if err != nil {
		return err
	}
	defer h.Release()
	fh, _, err := h.LookupPath(ctx, name)
	if err != nil {
		return err
	}
	defer fh.Release()

	// Read the whole file in 8 KiB chunks.
	buf := make([]byte, 8192)
	var off int64
	for off < testFileSize {
		n, err := fh.ReadAt(ctx, off, buf)
		off += n
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if off != testFileSize {
		return io.ErrUnexpectedEOF
	}
	return nil
}
