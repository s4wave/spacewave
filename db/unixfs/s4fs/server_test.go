package unixfs_s4fs

import (
	"archive/tar"
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
)

// buildTestRoot constructs a read-only tar-backed FSCursor for s4fs tests.
func buildTestRoot(t *testing.T, files map[string][]byte) *unixfs_tar.TarFSCursor {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for name, body := range files {
		hdr := &tar.Header{
			Name:     name,
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
			ModTime:  time.Unix(1700000000, 0),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	cur, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return cur
}

// TestS4FSServerConcurrentAndDrain verifies concurrent lookup/readdir/readpage,
// generation rejection on reconnect, and disconnect draining with ErrIO.
func TestS4FSServerConcurrentAndDrain(t *testing.T) {
	// Mount a tar tree and start a 4-worker s4fs server.
	root := buildTestRoot(t, map[string][]byte{
		"hello.txt": []byte("spacewave-s4fs"),
		"other.txt": []byte("second-file"),
	})
	srv, err := NewServer(root, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	// Run concurrent lookups and page reads over the multi-queue channels.
	ctx, cancel := context.WithCancel(context.Background())
	reqs := make(chan Request, 16)
	resps := make(chan Response, 16)
	var wg sync.WaitGroup
	wg.Go(func() {
		srv.Serve(ctx, reqs, resps)
	})

	// Look up hello.txt and read its page concurrently with readdir.
	gen := srv.Generation()
	reqs <- Request{ID: 1, Gen: gen, Op: OpLookup, Inode: RootInode, Name: "hello.txt"}
	reqs <- Request{ID: 2, Gen: gen, Op: OpReadDir, Inode: RootInode}
	var helloInode uint64
	for range 2 {
		resp := <-resps
		if resp.Err != ErrOK || !resp.Cacheable {
			t.Fatalf("unexpected resp %+v", resp)
		}
		if resp.ID == 1 {
			helloInode = resp.Inode
		}
		if resp.ID == 2 && len(resp.Entries) != 2 {
			t.Fatalf("expected 2 dirents, got %d", len(resp.Entries))
		}
	}
	reqs <- Request{ID: 3, Gen: gen, Op: OpReadPage, Inode: helloInode, Offset: 0, Size: 64}
	pageResp := <-resps
	if pageResp.Err != ErrOK || !pageResp.Cacheable || string(pageResp.Data) != "spacewave-s4fs" {
		t.Fatalf("unexpected page response %+v", pageResp)
	}

	// Reject a request carrying a stale generation with ErrSTALE and Cacheable=false.
	newGen := srv.BumpGeneration()
	if newGen != gen+1 {
		t.Fatalf("expected gen %d, got %d", gen+1, newGen)
	}
	staleResp := srv.Handle(ctx, Request{ID: 4, Gen: gen, Op: OpGetAttr, Inode: helloInode})
	if staleResp.Err != ErrSTALE || staleResp.Cacheable {
		t.Fatalf("expected ErrSTALE non-cacheable, got %+v", staleResp)
	}

	// Cancel the session and verify queued requests drain with ErrIO and Cacheable=false.
	cancel()
	reqs <- Request{ID: 5, Gen: newGen, Op: OpGetAttr, Inode: helloInode}
	close(reqs)
	wg.Wait()
	drainResp := <-resps
	if drainResp.ID != 5 || drainResp.Err != ErrIO || drainResp.Cacheable {
		t.Fatalf("expected drained ErrIO non-cacheable for ID 5, got %+v", drainResp)
	}
}

// TestS4FSServerReadWriteAndFsync verifies read/write operations (mkdir,
// create, writepage, fsync, truncate, unlink) and read-only enforcement.
func TestS4FSServerReadWriteAndFsync(t *testing.T) {
	ctx := t.Context()
	rwCursor := unixfs_billy.NewBillyFSCursor(osfs.New(t.TempDir()), "")
	srv, err := NewServer(rwCursor, 4)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	gen := srv.Generation()

	// Create a subdirectory and a regular file inside it.
	mkdirResp := srv.Handle(ctx, Request{ID: 1, Gen: gen, Op: OpMkdir, Inode: RootInode, Name: "data", Mode: 0o755})
	if mkdirResp.Err != ErrOK || mkdirResp.Inode <= RootInode {
		t.Fatalf("mkdir failed: %+v", mkdirResp)
	}
	createResp := srv.Handle(ctx, Request{ID: 2, Gen: gen, Op: OpCreate, Inode: mkdirResp.Inode, Name: "log.txt", Mode: 0o644})
	if createResp.Err != ErrOK || createResp.Inode <= mkdirResp.Inode {
		t.Fatalf("create failed: %+v", createResp)
	}

	// Write a page, fsync it, and read it back.
	writeResp := srv.Handle(ctx, Request{ID: 3, Gen: gen, Op: OpWritePage, Inode: createResp.Inode, Offset: 0, Data: []byte("hello-rw-s4fs")})
	if writeResp.Err != ErrOK || writeResp.Lost != 0 {
		t.Fatalf("writepage failed: %+v", writeResp)
	}
	syncResp := srv.Handle(ctx, Request{ID: 4, Gen: gen, Op: OpFsync, Inode: createResp.Inode})
	if syncResp.Err != ErrOK {
		t.Fatalf("fsync failed: %+v", syncResp)
	}
	readResp := srv.Handle(ctx, Request{ID: 5, Gen: gen, Op: OpReadPage, Inode: createResp.Inode, Offset: 0, Size: 32})
	if readResp.Err != ErrOK || string(readResp.Data) != "hello-rw-s4fs" {
		t.Fatalf("readback mismatch: %+v", readResp)
	}

	// Truncate and verify updated length.
	truncResp := srv.Handle(ctx, Request{ID: 6, Gen: gen, Op: OpTruncate, Inode: createResp.Inode, Offset: 5})
	if truncResp.Err != ErrOK || truncResp.Size != 5 {
		t.Fatalf("truncate failed: %+v", truncResp)
	}
	readResp2 := srv.Handle(ctx, Request{ID: 7, Gen: gen, Op: OpReadPage, Inode: createResp.Inode, Offset: 0, Size: 32})
	if readResp2.Err != ErrOK || string(readResp2.Data) != "hello" {
		t.Fatalf("post-truncate read mismatch: %+v", readResp2)
	}

	// Switch to read-only mode and verify mutations return ErrROFS.
	srv.SetReadOnly(true)
	roResp := srv.Handle(ctx, Request{ID: 8, Gen: gen, Op: OpWritePage, Inode: createResp.Inode, Offset: 0, Data: []byte("x")})
	if roResp.Err != ErrROFS {
		t.Fatalf("expected ErrROFS, got %+v", roResp)
	}
	srv.SetReadOnly(false)

	// Unlink the file and confirm lookup returns ErrNOENT.
	unlinkResp := srv.Handle(ctx, Request{ID: 9, Gen: gen, Op: OpUnlink, Inode: mkdirResp.Inode, Name: "log.txt"})
	if unlinkResp.Err != ErrOK {
		t.Fatalf("unlink failed: %+v", unlinkResp)
	}
	lookupResp := srv.Handle(ctx, Request{ID: 10, Gen: gen, Op: OpLookup, Inode: mkdirResp.Inode, Name: "log.txt"})
	if lookupResp.Err != ErrNOENT {
		t.Fatalf("expected ErrNOENT after unlink, got %+v", lookupResp)
	}
}

// TestServerRenameDirToSelfKeepsInodeAndChildren verifies that renaming a
// non-empty directory to itself through OpRename keeps its inode number and
// descendant entries intact.
func TestServerRenameDirToSelfKeepsInodeAndChildren(t *testing.T) {
	ctx := t.Context()
	srv, err := NewServer(unixfs_billy.NewBillyFSCursor(osfs.New(t.TempDir()), ""), 2)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.Close()
	gen := srv.Generation()

	// Create a non-empty directory and verify its child file.
	dirResp := srv.Handle(ctx, Request{ID: 1, Gen: gen, Op: OpMkdir, Inode: RootInode, Name: "full", Mode: 0o755})
	if dirResp.Err != ErrOK || dirResp.Inode <= RootInode {
		t.Fatalf("mkdir failed: %+v", dirResp)
	}
	fileResp := srv.Handle(ctx, Request{ID: 2, Gen: gen, Op: OpCreate, Inode: dirResp.Inode, Name: "keep.txt", Mode: 0o644})
	if fileResp.Err != ErrOK || fileResp.Inode <= dirResp.Inode {
		t.Fatalf("create failed: %+v", fileResp)
	}
	writeResp := srv.Handle(ctx, Request{ID: 3, Gen: gen, Op: OpWritePage, Inode: fileResp.Inode, Offset: 0, Data: []byte("kept")})
	if writeResp.Err != ErrOK {
		t.Fatalf("write failed: %+v", writeResp)
	}

	// Rename the non-empty directory to itself and verify its inode and child survive.
	renameResp := srv.Handle(ctx, Request{ID: 4, Gen: gen, Op: OpRename, Inode: RootInode, Name: "full", Offset: int64(RootInode), Data: []byte("full")})
	if renameResp.Err != ErrOK {
		t.Fatalf("rename dir to itself failed: %+v", renameResp)
	}
	statResp := srv.Handle(ctx, Request{ID: 5, Gen: gen, Op: OpGetAttr, Inode: dirResp.Inode})
	if statResp.Err != ErrOK {
		t.Fatalf("getattr after self-rename failed: %+v", statResp)
	}
	lookupResp := srv.Handle(ctx, Request{ID: 6, Gen: gen, Op: OpLookup, Inode: dirResp.Inode, Name: "keep.txt"})
	if lookupResp.Err != ErrOK || lookupResp.Inode != fileResp.Inode {
		t.Fatalf("child lookup after self-rename = %+v, want inode %d", lookupResp, fileResp.Inode)
	}
	readResp := srv.Handle(ctx, Request{ID: 7, Gen: gen, Op: OpReadPage, Inode: fileResp.Inode, Offset: 0, Size: 16})
	if readResp.Err != ErrOK || string(readResp.Data) != "kept" {
		t.Fatalf("child read after self-rename = %+v", readResp)
	}
}

// TestServerCloseDisarmsRootChangeCallback verifies that closing a Server
// disarms the change callback registered on a borrowed root FSHandle so later
// tree mutations do not advance the closed server epoch.
// recordingChangeCursor wraps an FSCursor and records callbacks registered via AddChangeCb.
type recordingChangeCursor struct {
	unixfs.FSCursor
	mtx sync.Mutex
	cbs []unixfs.FSCursorChangeCb
}

// AddChangeCb stores cb so tests can invoke root change notifications directly.
func (c *recordingChangeCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {
	c.mtx.Lock()
	c.cbs = append(c.cbs, cb)
	c.mtx.Unlock()
}

// lastChangeCb returns the most recently registered callback, or nil when none was stored.
func (c *recordingChangeCursor) lastChangeCb() unixfs.FSCursorChangeCb {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if len(c.cbs) == 0 {
		return nil
	}
	return c.cbs[len(c.cbs)-1]
}

func TestServerCloseDisarmsRootChangeCallback(t *testing.T) {
	// Build a root handle backed by recordingChangeCursor so AddChangeCb retains callbacks.
	ctx := t.Context()
	cursor := &recordingChangeCursor{
		FSCursor: unixfs_billy.NewBillyFSCursor(osfs.New(t.TempDir()), ""),
	}
	root, err := unixfs.NewFSHandle(cursor)
	if err != nil {
		t.Fatalf("NewFSHandle: %v", err)
	}
	defer root.Release()

	// Arm the server via a lookup and confirm the stored change callback raises
	// the epoch and stays subscribed while the server is open.
	srv, err := NewServerFromHandle(root, 2)
	if err != nil {
		t.Fatalf("NewServerFromHandle: %v", err)
	}
	_ = srv.Handle(ctx, Request{ID: 1, Gen: srv.Generation(), Op: OpLookup, Inode: RootInode, Name: "missing"})
	cb := cursor.lastChangeCb()
	if cb == nil {
		t.Fatal("expected server to register a root change callback")
	}
	before := srv.changes.current()
	if keep := cb(&unixfs.FSCursorChange{}); !keep {
		t.Fatal("armed change callback returned false before Close")
	}
	afterLive := srv.changes.current()
	if afterLive <= before {
		t.Fatalf("armed change callback did not raise epoch: before=%d after=%d", before, afterLive)
	}

	// Close the server and fire another change; the callback must unregister and
	// leave the epoch unchanged.
	srv.Close()
	if keep := cb(&unixfs.FSCursorChange{}); keep {
		t.Fatal("closed server change callback returned true; expected false")
	}
	if afterClose := srv.changes.current(); afterClose != afterLive {
		t.Fatalf("closed server epoch changed from %d to %d", afterLive, afterClose)
	}
}
