package unixfs_s4fs

import (
	"archive/tar"
	"bytes"
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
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
	if writeResp.Err != ErrOK || writeResp.Size != 13 {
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
