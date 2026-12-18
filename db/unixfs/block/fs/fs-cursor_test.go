package unixfs_block_fs

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_e2e "github.com/s4wave/spacewave/db/unixfs/e2e"
	"github.com/sirupsen/logrus"
)

// TestBuildPath tests building the path to a cursor.
func TestBuildPath(t *testing.T) {
	// create cursor hierarchy
	fs := &FS{}
	root := &FSCursor{}
	tail := root
	for i := range 10 {
		tail = &FSCursor{
			fs:     fs,
			parent: tail,
			depth:  tail.depth + 1,
			name:   strconv.Itoa(i),
		}
	}

	// Resolve the full path from the deepest cursor.
	ctx := context.Background()
	tpath, err := tail.getOrBuildPath(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check the resolved path length and every ancestor name.
	t.Logf("%#v\n", tpath)
	if len(tpath) != 10 {
		t.Fail()
	}
	for i := range 10 {
		if tpath[i] != strconv.Itoa(i) {
			t.Fail()
		}
	}

	// Walk the remaining cursor chain back to the root.
	for tail.parent != nil {
		tail = tail.parent
	}
}

// TestFSCursor performs basic sanity checks on the fs cursor.
func TestFSCursor(t *testing.T) {
	// Prepare the filesystem test context and logger.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Start a testbed for the block filesystem.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open an empty bucket cursor for the filesystem root.
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// build the test filesystem
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)

	// make some dirs
	root, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err.Error())
	}
	err = unixfs_block.Mknod(
		root,
		[][]string{{"dir1"}, {"dir2"}, {"dir2", "dir3"}},
		unixfs_block.NodeType_NodeType_DIRECTORY,
		0,
		nil,
	)
	if err != nil {
		t.Fatal(err.Error())
	}

	// make some files
	err = unixfs_block.Mknod(
		root,
		[][]string{{"dir2", "dir3", "file1"}},
		unixfs_block.NodeType_NodeType_FILE,
		0,
		nil,
	)
	if err != nil {
		t.Fatal(err.Error())
	}

	// write some data
	testData := []byte("testing 123")
	err = unixfs_block.WriteAt(
		ctx,
		root,
		nil,
		[]string{"dir2", "dir3", "file1"},
		0, int64(len(testData)),
		bytes.NewReader(testData),
		nil,
	)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Persist the initial tree and install its root reference.
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("wrote initial fs: %s", res.MarshalString())
	oc.SetRootRef(res)

	// Open the filesystem root through its proxy cursor.
	fs := NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc, nil)
	pc, err := fs.GetProxyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Find dir2 through the root cursor operations.
	ops, err := pc.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	dirCs, err := ops.Lookup(ctx, "dir2")
	if err != nil {
		t.Fatal(err.Error())
	}

	// Resolve dir2 operations before looking up its child directory.
	ops, err = dirCs.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Find dir3 beneath dir2.
	dirCs, err = ops.Lookup(ctx, "dir3")
	if err != nil {
		t.Fatal(err.Error())
	}

	// Find file1 through dir3 cursor operations.
	ops, err = dirCs.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	fileCs, err := ops.Lookup(ctx, "file1")
	if err != nil {
		t.Fatal(err.Error())
	}

	// Read the file content through its cursor operations.
	outData := make([]byte, 20)
	ops, err = fileCs.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	readn, err := ops.ReadAt(ctx, 0, outData)
	if err == io.EOF && readn != 0 {
		err = nil
	}
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check that the cursor returned the original file bytes.
	outData = outData[:readn]
	if !bytes.Equal(outData, testData) {
		t.Fail()
	} else {
		t.Logf("read data correctly: %s", string(outData))
	}
}

// TestFSCursorSymlinkSize verifies that GetSize returns the symlink target
// path length, not 0. The size is critical for go-git hash compatibility: the
// blob header uses the size, so a mismatch causes all symlinks to show as
// modified in worktree.Status().
func TestFSCursorSymlinkSize(t *testing.T) {
	// Prepare the symlink size test context and logger.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)
	_ = le

	// Start a testbed for the symlink filesystem.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open an empty bucket cursor for the symlink tree.
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Build a directory with a symlink.
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)

	// Open the directory tree for symbolic link creation.
	root, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Create a symbolic link to a relative target path.
	symlinkTarget := "../../some/relative/target.md"
	targetParts, targetAbsolute := unixfs.SplitPath(symlinkTarget)
	_, err = root.Symlink(true, "mylink", &unixfs_block.FSSymlink{
		TargetPath: &unixfs_block.FSPath{
			Nodes:    targetParts,
			Absolute: targetAbsolute,
		},
	}, nil)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Persist the symbolic link and install its root reference.
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	oc.SetRootRef(res)

	// Open via FS cursor and check GetSize.
	fs := NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc, nil)
	pc, err := fs.GetProxyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Resolve root cursor operations for the symbolic link lookup.
	ops, err := pc.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Find the symbolic link beneath the filesystem root.
	linkCs, err := ops.Lookup(ctx, "mylink")
	if err != nil {
		t.Fatal(err.Error())
	}

	// Resolve the symbolic link cursor operations.
	linkOps, err := linkCs.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check that the cursor represents a symbolic link.
	if !linkOps.GetIsSymlink() {
		t.Fatal("expected symlink node")
	}

	// Read the symbolic link size through the cursor interface.
	size, err := linkOps.GetSize(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check the symbolic link size against its reconstructed target path.
	reconstructed := unixfs.JoinPath(targetParts, targetAbsolute)
	expectedSize := uint64(len(reconstructed))
	if size != expectedSize {
		t.Errorf("GetSize = %d, want %d (len of %q)", size, expectedSize, reconstructed)
	}
	t.Logf("symlink size=%d target=%q", size, reconstructed)
}

// TestFSHandle performs the test suite on the cursor.
func TestFSHandle(t *testing.T) {
	// Prepare the filesystem handle test context and logger.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Start a testbed for the filesystem handle suite.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open an empty bucket cursor for the handle filesystem.
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// build the test filesystem
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)

	// Persist the empty directory and install its root reference.
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("wrote initial fs: %s", res.MarshalString())
	oc.SetRootRef(res)

	// Connect a filesystem writer to the block filesystem.
	fs := NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc)

	// Open a filesystem handle and release it after the suite.
	handle, err := unixfs.NewFSHandle(fs)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer handle.Release()

	// Exercise the filesystem handle with the shared UnixFS suite.
	if err := unixfs_e2e.TestUnixFS(ctx, handle); err != nil {
		t.Fatal(err.Error())
	}
}

// TestFS_MknodWithContent tests MknodWithContent through the block-level FSWriter.
// The test exercises the unixfs_block.FSWriter.MknodWithContent path, which
// builds the blob in a detached transaction and must flush the blob before
// extracting the ref.
func TestFS_MknodWithContent(t *testing.T) {
	// Prepare the atomic file creation test context and logger.
	ctx := context.Background()
	log := logrus.New()
	log.SetLevel(logrus.DebugLevel)
	le := logrus.NewEntry(log)

	// Start a testbed for atomic file creation.
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open an empty bucket cursor for the writable filesystem.
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Initialize the filesystem root as an empty directory.
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)

	// Persist the directory and install its root reference.
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	oc.SetRootRef(res)

	// Connect a filesystem writer to the block filesystem.
	fs := NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc)

	// Open a writable filesystem handle for file creation.
	handle, err := unixfs.NewFSHandle(fs)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer handle.Release()

	// Create a file with content through the filesystem writer.
	content := []byte("block-level MknodWithContent test: verifies blob ref is computed after detached tx write")
	err = handle.MknodWithContent(
		ctx,
		"test-block.txt",
		unixfs.NewFSCursorNodeType_File(),
		int64(len(content)),
		bytes.NewReader(content),
		0o644,
		time.Now(),
	)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open the new file and release its handle after verification.
	fileHandle, err := handle.Lookup(ctx, "test-block.txt")
	if err != nil {
		t.Fatal(err.Error())
	}
	defer fileHandle.Release()

	// Read the new file size through its handle.
	size, err := fileHandle.GetSize(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check that the new file reports the full content size.
	if size != uint64(len(content)) {
		t.Fatalf("expected size %d but got %d", len(content), size)
	}

	// Read the new file through its handle.
	buf := make([]byte, len(content))
	n, err := fileHandle.ReadAt(ctx, 0, buf)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Check the new file byte count and content.
	if int(n) != len(content) {
		t.Fatalf("expected to read %d bytes but got %d", len(content), n)
	}
	if !bytes.Equal(buf[:n], content) {
		t.Fatalf("content mismatch: %q != %q", buf[:n], content)
	}
}

// TestReleasedChildLeavesParent checks that a child cursor released while its
// parent stays live leaves nothing registered on the parent, so a long-lived
// (pinned) directory does not grow with every lookup through it.
func TestReleasedChildLeavesParent(t *testing.T) {
	// Build a tree holding dir2/dir3.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	root, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := unixfs_block.Mknod(root, [][]string{{"dir2"}, {"dir2", "dir3"}}, unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil); err != nil {
		t.Fatal(err.Error())
	}
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	oc.SetRootRef(res)

	// Open dir2 and keep it live.
	fs := NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc, nil)
	pc, err := fs.GetProxyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	ops, err := pc.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	dirCs, err := ops.Lookup(ctx, "dir2")
	if err != nil {
		t.Fatal(err.Error())
	}
	dirOps, err := dirCs.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Look up and release dir3 many times through the live dir2.
	for range 50 {
		child, err := dirOps.Lookup(ctx, "dir3")
		if err != nil {
			t.Fatal(err.Error())
		}
		child.Release()
	}

	// Nothing from the released children stays on dir2.
	parent := dirCs.(*FSCursor)
	rel, err := fs.rmtx.Lock(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	ncbs, nchildren := len(parent.cbs), len(parent.children)
	rel()
	if ncbs != 0 || nchildren != 0 {
		t.Fatalf("dir2 holds %d callbacks and %d children after 50 released lookups; want 0", ncbs, nchildren)
	}

	// Releasing dir2 still releases a child that is live.
	child, err := dirOps.Lookup(ctx, "dir3")
	if err != nil {
		t.Fatal(err.Error())
	}
	dirCs.Release()
	if !child.CheckReleased() {
		t.Fatal("dir3 stayed live after its parent dir2 was released")
	}
}

// gateStore parks the first block read made after it is armed until released.
type gateStore struct {
	block.StoreOps
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

// BeginReadOperation keeps reads on the gate.
func (g *gateStore) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	return g, func() {}, nil
}

// GetBlock parks the first armed read.
func (g *gateStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if g.armed.CompareAndSwap(true, false) {
		close(g.entered)
		<-g.release
	}
	return g.StoreOps.GetBlock(ctx, ref)
}

// TestChildFetchLeavesFSUnlocked checks that a lookup fetching a child's node
// does not hold the filesystem lock, so a slow block read (a cold CDN fetch)
// does not stall every other operation on the filesystem.
func TestChildFetchLeavesFSUnlocked(t *testing.T) {
	// Build a tree holding dir2/dir3.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err.Error())
	}
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	root, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err.Error())
	}
	if err := unixfs_block.Mknod(root, [][]string{{"dir2"}, {"dir2", "dir3"}}, unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil); err != nil {
		t.Fatal(err.Error())
	}
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	oc.SetRootRef(res)

	// Read through a store whose next read can be parked.
	gate := &gateStore{entered: make(chan struct{}), release: make(chan struct{})}
	err = oc.WrapTransactionStore(ctx, func(ctx context.Context, store block.StoreOps) (block.StoreOps, error) {
		gate.StoreOps = store
		return gate, nil
	})
	if err != nil {
		t.Fatal(err.Error())
	}

	// Open dir2.
	fs := NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc, nil)
	pc, err := fs.GetProxyCursor(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	ops, err := pc.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}
	dirCs, err := ops.Lookup(ctx, "dir2")
	if err != nil {
		t.Fatal(err.Error())
	}
	dirOps, err := dirCs.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Park the lookup of dir3 in its node fetch.
	gate.armed.Store(true)
	done := make(chan error, 1)
	go func() {
		child, err := dirOps.Lookup(ctx, "dir3")
		if err == nil {
			_, err = child.GetCursorOps(ctx)
			child.Release()
		}
		done <- err
	}()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		close(gate.release)
		t.Fatal("the dir3 lookup never read its node from the store")
	}

	// The filesystem lock is free while the fetch is parked.
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	rel, lerr := fs.rmtx.Lock(lockCtx, true)
	cancel()
	if lerr == nil {
		rel()
	}
	close(gate.release)
	if lerr != nil {
		t.Fatalf("fs.rmtx stayed held during a child node fetch: %v", lerr)
	}
	if err := <-done; err != nil {
		t.Fatal(err.Error())
	}
}
