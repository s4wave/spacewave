package unixfs_iofs

import (
	"runtime"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
)

// releaseTrackingCursor wraps FSCursor to count Release calls.
type releaseTrackingCursor struct {
	// FSCursor handles filesystem operations.
	*FSCursor
	// releases counts Release calls on this cursor.
	releases atomic.Int32
	// done is closed on the first Release call.
	done chan struct{}
}

// Release marks the cursor released and notifies waiters.
func (c *releaseTrackingCursor) Release() {
	if c.releases.Add(1) == 1 {
		close(c.done)
	}
	c.FSCursor.Release()
}

// TestFSFileAddCleanupReleasesHandle verifies that an unclosed FSFile releases
// its underlying FSHandle via runtime.AddCleanup when collected.
func TestFSFileAddCleanupReleasesHandle(t *testing.T) {
	// Open a file cursor wrapped to observe Release calls.
	base, err := NewFSCursor(fstest.MapFS{"file.txt": &fstest.MapFile{Data: []byte("hello"), Mode: 0o644}})
	if err != nil {
		t.Fatal(err)
	}
	cur := &releaseTrackingCursor{FSCursor: base, done: make(chan struct{})}
	handle, err := unixfs.NewFSHandle(cur)
	if err != nil {
		t.Fatal(err)
	}

	// Create and drop an FSFile without calling Close.
	func() {
		f := NewFSFile(t.Context(), handle)
		if f == nil {
			t.Fatal("NewFSFile returned nil")
		}
		runtime.KeepAlive(f)
	}()

	// Trigger garbage collection until the cleanup releases the handle.
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	for {
		runtime.GC()
		select {
		case <-cur.done:
			return
		case <-deadline.C:
			t.Fatalf("FSFile cleanup did not release handle before deadline (releases=%d)", cur.releases.Load())
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
}

// TestFSFileCloseStopsCleanup verifies that Close releases the handle once and
// stops the registered cleanup from releasing it again during GC.
func TestFSFileCloseStopsCleanup(t *testing.T) {
	// Open a file cursor wrapped to count Release calls.
	base, err := NewFSCursor(fstest.MapFS{"file.txt": &fstest.MapFile{Data: []byte("hello"), Mode: 0o644}})
	if err != nil {
		t.Fatal(err)
	}
	cur := &releaseTrackingCursor{FSCursor: base, done: make(chan struct{})}
	handle, err := unixfs.NewFSHandle(cur)
	if err != nil {
		t.Fatal(err)
	}

	// Close the FSFile explicitly and drop its reference before collecting.
	f := NewFSFile(t.Context(), handle)
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	f = nil
	runtime.GC()
	runtime.GC()
	if got := cur.releases.Load(); got != 1 {
		t.Fatalf("Release called %d times after Close and GC, want 1", got)
	}
}
