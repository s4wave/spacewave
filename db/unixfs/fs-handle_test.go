package unixfs

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// fakeOps is a stub ops object whose released state is controlled by the
// test. Only the members Rename touches are implemented. Everything else
// stays nil and is never reached before the cross-location error.
type fakeOps struct {
	FSCursorOps
	released atomic.Bool
}

// CheckReleased reports the injected released state.
func (f *fakeOps) CheckReleased() bool { return f.released.Load() }

// MoveTo reports that no optimized move was performed.
func (f *fakeOps) MoveTo(ctx context.Context, dest FSCursorOps, destName string, ts time.Time) (bool, error) {
	return false, nil
}

// MoveFrom reports that no optimized move was performed.
func (f *fakeOps) MoveFrom(ctx context.Context, destName string, src FSCursorOps, ts time.Time) (bool, error) {
	return false, nil
}

// fakeFileOps is an in-memory file that records each committed write.
type fakeFileOps struct {
	fakeOps
	mtx    sync.Mutex
	data   []byte
	writes int
	err    error
}

// GetIsFile reports a file.
func (f *fakeFileOps) GetIsFile() bool { return true }

// GetOptimalWriteSize returns a small extent so tests can fill it.
func (f *fakeFileOps) GetOptimalWriteSize(ctx context.Context) (int64, error) {
	return 16, nil
}

// GetSize returns the committed size.
func (f *fakeFileOps) GetSize(ctx context.Context) (uint64, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return uint64(len(f.data)), nil
}

// ReadAt reads committed bytes.
func (f *fakeFileOps) ReadAt(ctx context.Context, offset int64, data []byte) (int64, error) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return int64(copy(data, f.data[offset:])), nil
}

// WriteAt commits a write, or returns the injected error.
func (f *fakeFileOps) WriteAt(ctx context.Context, offset int64, data []byte, ts time.Time) error {
	// Fail with the injected error.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.err != nil {
		return f.err
	}

	// Grow the file to cover the write and copy it in.
	if end := int(offset) + len(data); end > len(f.data) {
		f.data = append(f.data, make([]byte, end-len(f.data))...)
	}
	copy(f.data[offset:], data)
	f.writes++
	return nil
}

// committed returns the committed bytes and write count.
func (f *fakeFileOps) committed() (string, int) {
	f.mtx.Lock()
	defer f.mtx.Unlock()
	return string(f.data), f.writes
}

// fakeCursor serves one shared ops object.
type fakeCursor struct {
	mtx      sync.Mutex
	ops      FSCursorOps
	released atomic.Bool
}

// CheckReleased reports the cursor as live.
func (c *fakeCursor) CheckReleased() bool { return false }

// GetProxyCursor reports no redirection.
func (c *fakeCursor) GetProxyCursor(ctx context.Context) (FSCursor, error) {
	return nil, nil
}

// AddChangeCb ignores change callbacks.
func (c *fakeCursor) AddChangeCb(cb FSCursorChangeCb) {}

// GetCursorOps returns the cursor's ops object.
func (c *fakeCursor) GetCursorOps(ctx context.Context) (FSCursorOps, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.ops, nil
}

// setOps swaps the served ops object.
func (c *fakeCursor) setOps(ops FSCursorOps) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.ops = ops
}

// Release records that the cursor was released.
func (c *fakeCursor) Release() { c.released.Store(true) }

// interruptedCursor cancels the first resolution that reaches it, as the
// kernel does when it interrupts a FUSE request.
type interruptedCursor struct {
	fakeCursor
	interrupt context.CancelFunc
}

// CheckReleased reports whether the cursor was released.
func (c *interruptedCursor) CheckReleased() bool { return c.released.Load() }

// GetProxyCursor cancels the first caller, then reports no redirection.
func (c *interruptedCursor) GetProxyCursor(ctx context.Context) (FSCursor, error) {
	if c.interrupt != nil {
		c.interrupt()
		c.interrupt = nil
		return nil, context.Canceled
	}
	return nil, nil
}

// TestAccessInodeSurvivesCanceledResolution tests that a caller canceled while
// the root inode resolves leaves the inode resolvable for the next caller. The
// root has no parent to rebuild its cursor, and a client such as the Go
// runtime retries an interrupted call forever.
func TestAccessInodeSurvivesCanceledResolution(t *testing.T) {
	// Open a root handle whose first resolution cancels its caller.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cursor := &interruptedCursor{fakeCursor: fakeCursor{ops: &fakeOps{}}, interrupt: cancel}
	h, err := NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()

	// The canceled caller sees the cancellation.
	if err := h.i().accessInode(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the canceled caller to fail with context.Canceled, got %v", err)
	}

	// The next caller resolves the inode.
	if err := h.i().accessInode(context.Background(), nil); err != nil {
		t.Fatalf("inode stayed unresolvable after a canceled resolution: %v", err)
	}
}

// releasedCursor is a cursor that was released before its caller used it.
type releasedCursor struct{ fakeCursor }

// CheckReleased reports the cursor as released.
func (c *releasedCursor) CheckReleased() bool { return true }

// GetProxyCursor reports the release.
func (c *releasedCursor) GetProxyCursor(ctx context.Context) (FSCursor, error) {
	return nil, unixfs_errors.ErrReleased
}

// releasedLookupOps is a directory whose Lookup returns released cursors
// until heal lookups have run, then live, or the live cursor if set.
type releasedLookupOps struct {
	fakeOps
	heal     int32
	live     FSCursor
	lookups  atomic.Int32
	onLookup func(n int32)
}

// Lookup counts the lookup and returns a released or a live cursor.
func (o *releasedLookupOps) Lookup(ctx context.Context, name string) (FSCursor, error) {
	n := o.lookups.Add(1)
	if o.onLookup != nil {
		o.onLookup(n)
	}
	if n > o.heal {
		if o.live != nil {
			return o.live, nil
		}
		return &fakeCursor{ops: &fakeOps{}}, nil
	}
	return &releasedCursor{}, nil
}

// TestLookupBoundsReleasedCursorRetries tests that resolving a child whose
// parent keeps returning released cursors stops at the retry bound, and stops
// at once when its caller is canceled, instead of looking it up again forever.
// The bound fails the call, not the inode.
// The trap heals after ten times the bound, so an unbounded walk ends with a
// success instead of hanging the test.
func TestLookupBoundsReleasedCursorRetries(t *testing.T) {
	const heal = 10 * fsInodeTries
	openRoot := func(ops *releasedLookupOps) *FSHandle {
		h, err := NewFSHandle(&fakeCursor{ops: ops})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(h.Release)
		return h
	}

	// A trap that outlasts the bound fails the call after fsInodeTries lookups.
	ops := &releasedLookupOps{heal: heal}
	if _, err := openRoot(ops).Lookup(context.Background(), "d"); !errors.Is(err, unixfs_errors.ErrInodeUnresolvable) {
		t.Fatalf("lookup through a released-cursor trap = %v; want ErrInodeUnresolvable", err)
	}
	if n := ops.lookups.Load(); n > fsInodeTries {
		t.Fatalf("released-cursor trap ran %d lookups; want at most %d", n, fsInodeTries)
	}

	// A caller canceled inside the trap stops looking up.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ops = &releasedLookupOps{heal: heal, onLookup: func(n int32) {
		if n == 3 {
			cancel()
		}
	}}
	if _, err := openRoot(ops).Lookup(ctx, "d"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup through a released-cursor trap = %v; want context.Canceled", err)
	}
	if n := ops.lookups.Load(); n != 3 {
		t.Fatalf("canceled caller ran %d lookups; want 3", n)
	}
}

// TestLookupSurvivesTransientReleasedCursors tests that a parent which hands
// out released cursors for longer than one walk's tries, as a directory does
// while a rename settles, fails that call without failing the inode: the next
// call resolves once the parent settles.
func TestLookupSurvivesTransientReleasedCursors(t *testing.T) {
	// Open a root whose lookups return released cursors past the walk bound.
	const heal = 2*fsInodeTries + 10
	ops := &releasedLookupOps{heal: heal}
	h, err := NewFSHandle(&fakeCursor{ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()

	// Each call that ends inside the trap fails without releasing the inode.
	for range 2 {
		if _, err := h.Lookup(context.Background(), "d"); !errors.Is(err, unixfs_errors.ErrInodeUnresolvable) {
			t.Fatalf("lookup inside the trap = %v; want ErrInodeUnresolvable", err)
		}
	}

	// Once the parent settles the same name resolves.
	child, err := h.Lookup(context.Background(), "d")
	if err != nil {
		t.Fatalf("lookup after the parent settled = %v; want success", err)
	}
	defer child.Release()
	if err := child.i().accessInode(context.Background(), nil); err != nil {
		t.Fatalf("child inode after the parent settled = %v; want resolved", err)
	}
	if n := ops.lookups.Load(); n <= heal {
		t.Fatalf("ran %d lookups; want more than the %d the trap handed out", n, heal)
	}
}

// TestReleasedMidResolveReleasesCreatedCursors tests that an inode released
// while it resolves releases the cursors that resolution created, since the
// released inode never takes them.
func TestReleasedMidResolveReleasesCreatedCursors(t *testing.T) {
	// Open a root whose Lookup returns a live cursor for a fresh child.
	live := &fakeCursor{ops: &fakeOps{}}
	ops := &releasedLookupOps{live: live}
	h, err := NewFSHandle(&fakeCursor{ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	root := h.i()
	child := newFsInode(root, "d", nil)
	root.children = []*fsInode{child}

	// Release the child while its parent looks it up.
	ops.onLookup = func(int32) {
		rel, err := child.rmtx.Lock(context.Background(), true)
		if err != nil {
			return
		}
		child.releaseLocked(nil)
		rel()
	}
	if err := child.accessInode(context.Background(), nil); !errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("access of an inode released mid-resolve = %v; want ErrReleased", err)
	}
	if !live.released.Load() {
		t.Fatal("cursor created by the abandoned resolution was not released")
	}
}

// gatedOpsCursor holds GetCursorOps until its gate opens.
type gatedOpsCursor struct {
	fakeCursor
	entered chan struct{}
	gate    chan struct{}
}

// GetCursorOps signals entry and waits for the gate.
func (c *gatedOpsCursor) GetCursorOps(ctx context.Context) (FSCursorOps, error) {
	close(c.entered)
	<-c.gate
	return c.fakeCursor.GetCursorOps(ctx)
}

// TestReleaseDuringGetCursorOpsReleasesCreatedCursors tests that an inode
// released while its resolution waits in GetCursorOps, after the walk's last
// release check, releases the cursors that resolution created instead of
// publishing them into the released inode.
func TestReleaseDuringGetCursorOpsReleasesCreatedCursors(t *testing.T) {
	// Open a root whose Lookup returns a cursor that holds GetCursorOps.
	live := &gatedOpsCursor{
		fakeCursor: fakeCursor{ops: &fakeOps{}},
		entered:    make(chan struct{}),
		gate:       make(chan struct{}),
	}
	h, err := NewFSHandle(&fakeCursor{ops: &releasedLookupOps{live: live}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	root := h.i()
	child := newFsInode(root, "d", nil)
	root.children = []*fsInode{child}

	// Resolve the child, and release it while GetCursorOps waits.
	done := make(chan error, 1)
	go func() { done <- child.accessInode(context.Background(), nil) }()
	<-live.entered
	rel, err := child.rmtx.Lock(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	child.releaseLocked(nil)
	rel()
	close(live.gate)

	if err := <-done; !errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("access of an inode released during GetCursorOps = %v; want ErrReleased", err)
	}
	if !live.released.Load() {
		t.Fatal("cursor created by the resolution was published into the released inode")
	}
}

// TestReleasedInodeReportsItsError tests that a reader that sees an inode
// released also sees the error it was released with, while the release runs
// concurrently. Run it with -race.
func TestReleasedInodeReportsItsError(t *testing.T) {
	h, err := NewFSHandle(&fakeCursor{ops: &fakeOps{}})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	inode := h.i()

	// Release the inode with an error while the reader polls it.
	want := errors.New("inode gone")
	go func() {
		rel, err := inode.rmtx.Lock(context.Background(), true)
		if err != nil {
			return
		}
		inode.releaseLocked(want)
		rel()
	}()
	for {
		released, err := inode.checkReleasedWithErr()
		if !released {
			runtime.Gosched()
			continue
		}
		if err != want {
			t.Fatalf("released inode reported %v; want %v", err, want)
		}
		return
	}
}

// TestRenameResolvesReleasedDestOps tests that Rename re-resolves the
// destination operations when they report released, instead of proceeding
// with the released object.
func TestRenameResolvesReleasedDestOps(t *testing.T) {
	// Bound the rename test and release its context afterward.
	ctx, ctxCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer ctxCancel()

	// Provide independent source and destination cursor operations.
	srcCursor := &fakeCursor{ops: &fakeOps{}}
	destCursor := &fakeCursor{ops: &fakeOps{}}

	// Open the source and destination handles for the rename.
	srcHandle, err := NewFSHandle(srcCursor)
	if err != nil {
		t.Fatal(err)
	}
	defer srcHandle.Release()
	destHandle, err := NewFSHandle(destCursor)
	if err != nil {
		t.Fatal(err)
	}
	defer destHandle.Release()

	// Replace the destination inode's ops with a released stub.
	destInode := destHandle.i()
	rel, err := destInode.rmtx.Lock(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	destInode.fsOps = &fakeOps{released: atomic.Bool{}}
	destInode.fsOps.(*fakeOps).released.Store(true)
	rel()

	// Mark the stub healthy again only after Rename has re-resolved, by
	// serving healthy ops from the cursor: the resolver replaces the
	// stub through GetCursorOps, so flipping the cursor's ops to healthy
	// lets the retry succeed.
	go func() {
		time.Sleep(50 * time.Millisecond)
		destCursor.setOps(&fakeOps{})
	}()

	// Verify the rename reports the unsupported cross-location move.
	err = srcHandle.Rename(ctx, destHandle, "moved.txt", time.Now())
	if err == nil {
		t.Fatal("expected cross-location rename to be unsupported")
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("rename did not re-resolve the released destination ops: %v", err)
	}
	if !errors.Is(err, unixfs_errors.ErrCrossFsRename) {
		t.Fatalf("unexpected rename error: %v", err)
	}
}

// staleMoveOps is a source whose MoveTo fails with ErrReleased and marks it
// released, as the RPC client does when the server released the cursor before
// the client heard of it.
type staleMoveOps struct {
	fakeOps
	moves *atomic.Int32
}

// MoveTo counts the move, marks the ops released and reports the release.
func (o *staleMoveOps) MoveTo(ctx context.Context, dest FSCursorOps, destName string, ts time.Time) (bool, error) {
	o.moves.Add(1)
	o.released.Store(true)
	return false, unixfs_errors.ErrReleased
}

// staleMoveCursor serves stale source ops until heal of them were served,
// then live ones.
type staleMoveCursor struct {
	fakeCursor
	heal   int32
	served atomic.Int32
	moves  atomic.Int32
}

// GetCursorOps serves stale ops until heal, then live ones.
func (c *staleMoveCursor) GetCursorOps(ctx context.Context) (FSCursorOps, error) {
	if c.served.Add(1) > c.heal {
		return &fakeOps{}, nil
	}
	return &staleMoveOps{moves: &c.moves}, nil
}

// TestRenameRetriesMoveOnStaleOps tests that a move failing with ErrReleased
// on ops released under it resolves the ops again and retries, and that a
// source which stays stale fails the call with ErrReleased after
// fsInodeTries retries instead of looping.
func TestRenameRetriesMoveOnStaleOps(t *testing.T) {
	// rename moves a source served by src into a live destination.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rename := func(src *staleMoveCursor) error {
		srcHandle, err := NewFSHandle(src)
		if err != nil {
			t.Fatal(err)
		}
		defer srcHandle.Release()
		destHandle, err := NewFSHandle(&fakeCursor{ops: &fakeOps{}})
		if err != nil {
			t.Fatal(err)
		}
		defer destHandle.Release()
		return srcHandle.Rename(ctx, destHandle, "moved.txt", time.Now())
	}

	// A stale move retries with fresh ops, which reach the unsupported
	// cross-location move.
	src := &staleMoveCursor{heal: 1}
	if err := rename(src); !errors.Is(err, unixfs_errors.ErrCrossFsRename) {
		t.Fatalf("rename after a stale move = %v; want ErrCrossFsRename", err)
	}
	if n := src.moves.Load(); n != 1 {
		t.Fatalf("stale source moved %d times; want 1", n)
	}

	// A source that stays stale fails after the bound.
	src = &staleMoveCursor{heal: 1 << 30}
	if err := rename(src); !errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("rename with an always stale source = %v; want ErrReleased", err)
	}
	if n := src.moves.Load(); n != fsInodeTries+1 {
		t.Fatalf("always stale source moved %d times; want %d", n, fsInodeTries+1)
	}
}

// TestReleaseAfterChildRelease tests that released descendant inodes do not
// keep their ancestors alive: releasing a deep child releases the
// intermediate inodes, and releasing the root handle then releases the root
// cursor.
func TestReleaseAfterChildRelease(t *testing.T) {
	// Open the root handle whose descendants will be released.
	cursor := &fakeCursor{ops: &fakeOps{}}
	rootHandle, err := NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}

	// Build a child inode chain beneath the live root handle.
	root := rootHandle.i()
	mid := newFsInode(root, "a", nil)
	root.children = []*fsInode{mid}
	leaf := newFsInode(mid, "b", nil)
	mid.children = []*fsInode{leaf}
	leafHandle, _ := leaf.addReferenceLocked(false)

	// Release the leaf and verify the intermediate inode follows it.
	leafHandle.Release()
	if !mid.checkReleased() {
		t.Fatal("intermediate inode survived its last child")
	}
	if root.checkReleased() {
		t.Fatal("root inode released while its handle is live")
	}

	// Release the root handle and verify its inode and cursor close.
	rootHandle.Release()
	if !root.checkReleased() {
		t.Fatal("root inode survived its last handle")
	}
	if !cursor.released.Load() {
		t.Fatal("root cursor was not released")
	}
}

// TestWriteBehindSharedByHandles tests that small contiguous writes stay
// buffered at the inode until an extent fills or Sync, and that every handle
// at the inode sees the buffered bytes.
func TestWriteBehindSharedByHandles(t *testing.T) {
	// Open two handles at one file.
	ctx := context.Background()
	ops := &fakeFileOps{}
	h, err := NewFSHandle(&fakeCursor{ops: ops})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()
	other, err := h.Clone(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()

	// Buffer two small writes without committing them.
	if err := h.WriteAt(ctx, 0, []byte("abc"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteAt(ctx, 3, []byte("def"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, writes := ops.committed(); writes != 0 {
		t.Fatalf("committed %d writes before sync", writes)
	}

	// The second handle sees the buffered size without a commit.
	size, err := other.GetSize(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if size != 6 {
		t.Fatalf("size %d, want 6", size)
	}

	// Filling the extent commits it as one write.
	if err := h.WriteAt(ctx, 6, []byte("0123456789"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if data, writes := ops.committed(); writes != 1 || data != "abcdef0123456789" {
		t.Fatalf("committed %q in %d writes", data, writes)
	}

	// A read through the second handle commits and returns the next extent.
	if err := h.WriteAt(ctx, 16, []byte("xyz"), time.Now()); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 3)
	if _, err := other.ReadAt(ctx, 16, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "xyz" {
		t.Fatalf("read %q, want xyz", buf)
	}
	if _, writes := ops.committed(); writes != 2 {
		t.Fatalf("committed %d writes, want 2", writes)
	}

	// Sync through the shared handle commits the next extent and clears it.
	if err := h.WriteAt(ctx, 19, []byte("!"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := other.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if data, writes := ops.committed(); writes != 3 || data != "abcdef0123456789xyz!" {
		t.Fatalf("committed %q in %d writes after shared Sync", data, writes)
	}
	if len(h.i().tree().snapshot()) != 0 {
		t.Fatal("shared Sync retained a clean inode")
	}

	// A full-extent failure is reported by WriteAt, not retained for Sync.
	errCommit := errors.New("full commit failed")
	ops.mtx.Lock()
	ops.err = errCommit
	ops.mtx.Unlock()
	if err := h.WriteAt(ctx, 20, []byte("01234567"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := h.WriteAt(ctx, 28, []byte("89abcdef"), time.Now()); !errors.Is(err, errCommit) {
		t.Fatalf("full WriteAt error %v, want %v", err, errCommit)
	}
	if err := other.Sync(ctx); err != nil {
		t.Fatalf("Sync repeated the caller's error: %v", err)
	}
	if len(h.i().tree().snapshot()) != 0 {
		t.Fatal("full-extent failure retained a clean inode")
	}
	if data, writes := ops.committed(); writes != 3 || data != "abcdef0123456789xyz!" {
		t.Fatalf("full-extent failure changed committed data: %q in %d writes", data, writes)
	}
}

// TestWriteBehindIdleFlushError tests that file and root Sync report an idle
// failure once, including after cancellation or another handle's Release.
func TestWriteBehindIdleFlushError(t *testing.T) {
	for _, scope := range []string{"file", "root"} {
		t.Run(scope, func(t *testing.T) {
			// Open a file and optionally attach it beneath a directory root.
			ctx := t.Context()
			errCommit := errors.New("commit failed")
			ops := &fakeFileOps{err: errCommit}
			h, err := NewFSHandle(&fakeCursor{ops: ops})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release()
			syncHandle := h
			if scope == "root" {
				root, err := NewFSHandle(&fakeCursor{ops: &fakeOps{}})
				if err != nil {
					t.Fatal(err)
				}
				defer root.Release()
				h.i().parent = root.i()
				root.i().children = []*fsInode{h.i()}
				syncHandle = root
			}

			// Keep shared file and sync handles attached through cleanup.
			other, err := h.Clone(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Release()
			otherSync, err := syncHandle.Clone(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer otherSync.Release()

			// Invoke the timer callback directly, without waiting on its deadline.
			if err := h.WriteAt(ctx, 0, []byte("abc"), time.Now()); err != nil {
				t.Fatal(err)
			}
			h.i().flushUnreported()

			// A cancelled Sync waiting for the inode cannot consume its failure.
			unlock, err := h.i().w.mtx.Lock(ctx)
			if err != nil {
				t.Fatal(err)
			}
			cancelCtx, cancel := context.WithCancel(ctx)
			cancel()
			err = syncHandle.Sync(cancelCtx)
			unlock()
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancelled Sync error %v, want cancellation", err)
			}

			// Cleanup and a later callback preserve the first unreported failure.
			ops.mtx.Lock()
			ops.err = errors.New("later commit failed")
			ops.mtx.Unlock()
			other.Release()
			otherSync.Release()
			h.i().flushUnreported()
			if err := syncHandle.Sync(ctx); !errors.Is(err, errCommit) {
				t.Fatalf("Sync error %v, want %v", err, errCommit)
			}
			if err := syncHandle.Sync(ctx); err != nil {
				t.Fatalf("Sync reported the error again: %v", err)
			}
			if data, writes := ops.committed(); data != "" || writes != 0 {
				t.Fatalf("retried discarded write: %q in %d writes", data, writes)
			}
			if len(h.i().tree().snapshot()) != 0 {
				t.Fatal("reported failure retained a clean inode")
			}

			// A new write can progress after the caller observes the error.
			ops.mtx.Lock()
			ops.err = nil
			ops.mtx.Unlock()
			if err := h.WriteAt(ctx, 0, []byte("xyz"), time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := syncHandle.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if data, writes := ops.committed(); data != "xyz" || writes != 1 {
				t.Fatalf("committed %q in %d writes, want xyz in one", data, writes)
			}

			// Release's own failed flush is also pending until Sync reports it.
			other, err = syncHandle.Clone(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Release()
			ops.mtx.Lock()
			ops.err = errCommit
			ops.mtx.Unlock()
			if err := h.WriteAt(ctx, 3, []byte("!"), time.Now()); err != nil {
				t.Fatal(err)
			}
			other.Release()
			if err := syncHandle.Sync(ctx); !errors.Is(err, errCommit) {
				t.Fatalf("Sync after Release error %v, want %v", err, errCommit)
			}
			if err := syncHandle.Sync(ctx); err != nil {
				t.Fatalf("Sync after Release repeated the error: %v", err)
			}

			// Attribute reads still report and consume errors, removing the entry.
			if err := h.WriteAt(ctx, 3, []byte("!"), time.Now()); err != nil {
				t.Fatal(err)
			}
			h.i().flushUnreported()
			if _, err := h.GetSize(ctx); !errors.Is(err, errCommit) {
				t.Fatalf("GetSize error %v, want %v", err, errCommit)
			}
			if err := syncHandle.Sync(ctx); err != nil {
				t.Fatalf("Sync repeated the attribute error: %v", err)
			}
			if len(h.i().tree().snapshot()) != 0 {
				t.Fatal("attribute read retained a reported failure")
			}
		})
	}

	t.Run("sync during idle flush", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			// Buffer a write whose idle commit will fail.
			ctx := t.Context()
			errCommit := errors.New("commit failed")
			ops := &fakeFileOps{err: errCommit}
			h, err := NewFSHandle(&fakeCursor{ops: ops})
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release()
			if err := h.WriteAt(ctx, 0, []byte("abc"), time.Now()); err != nil {
				t.Fatal(err)
			}

			// Hold cursor access so the idle callback owns w.mtx during I/O.
			unlock, err := h.i().rmtx.Lock(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			idleDone := make(chan struct{})
			go func() {
				h.i().flushUnreported()
				close(idleDone)
			}()
			synctest.Wait()

			// Sync snapshots the pending inode while the idle flush is blocked.
			syncDone := make(chan error, 1)
			go func() { syncDone <- h.Sync(ctx) }()
			synctest.Wait()
			unlock()
			<-idleDone
			if err := <-syncDone; !errors.Is(err, errCommit) {
				t.Fatalf("concurrent Sync error %v, want %v", err, errCommit)
			}

			// Reporting the failure removes the entry without retrying its bytes.
			if err := h.Sync(ctx); err != nil {
				t.Fatalf("concurrent Sync repeated the error: %v", err)
			}
			if len(h.i().tree().snapshot()) != 0 {
				t.Fatal("concurrent Sync retained a clean inode")
			}
			if data, writes := ops.committed(); data != "" || writes != 0 {
				t.Fatalf("retried discarded write: %q in %d writes", data, writes)
			}
		})
	})
}

// fakeDirent is a directory entry with only a name.
type fakeDirent struct {
	FSCursorDirent
	name string
}

// GetName returns the entry name.
func (d fakeDirent) GetName() string { return d.name }

// listingOps lists names, then calls done if set and returns its error.
type listingOps struct {
	fakeOps
	names []string
	done  func() error
}

// ReaddirAll delivers the names and ends the listing.
func (o *listingOps) ReaddirAll(ctx context.Context, skip uint64, cb func(ent FSCursorDirent) error) error {
	for _, name := range o.names {
		if err := cb(fakeDirent{name: name}); err != nil {
			return err
		}
	}
	if o.done != nil {
		return o.done()
	}
	return nil
}

// TestReaddirAllDeliversEachEntryOnce tests that a cursor released partway
// through a listing neither repeats nor drops an entry.
func TestReaddirAllDeliversEachEntryOnce(t *testing.T) {
	// Release the first ops after two entries and serve a complete listing next.
	cursor := &fakeCursor{}
	first := &listingOps{names: []string{"b", "d"}}
	first.done = func() error {
		first.released.Store(true)
		cursor.setOps(&listingOps{names: []string{"a", "b", "c", "d"}})
		return unixfs_errors.ErrReleased
	}
	cursor.setOps(first)
	h, err := NewFSHandle(cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()

	// The restarted listing delivers only the entries the first one did not.
	var got []string
	if err := h.ReaddirAll(t.Context(), 0, func(ent FSCursorDirent) error {
		got = append(got, ent.GetName())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"b", "d", "a", "c"}; !slices.Equal(got, want) {
		t.Fatalf("listing = %v, want %v", got, want)
	}
}
