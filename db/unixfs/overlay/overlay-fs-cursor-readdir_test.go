package unixfs_overlay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// errReaddirStop is returned by a test callback to stop a listing.
var errReaddirStop = errors.New("stop listing")

// testDirent is a directory entry served by fakeLower.
type testDirent string

// GetName returns the entry name.
func (d testDirent) GetName() string { return string(d) }

// GetIsDirectory returns false.
func (d testDirent) GetIsDirectory() bool { return false }

// GetIsFile returns true.
func (d testDirent) GetIsFile() bool { return true }

// GetIsSymlink returns false.
func (d testDirent) GetIsSymlink() bool { return false }

// fakeLower is a lower directory cursor that generates n entries on demand.
// It counts the entries it hands to the listing callback, so a test can tell
// how far a listing read into the layer.
type fakeLower struct {
	n        int
	nameAt   func(i int) string
	visited  atomic.Int64
	released atomic.Bool
}

// newFakeLower builds a lower directory holding the given names.
func newFakeLower(names ...string) *fakeLower {
	return &fakeLower{n: len(names), nameAt: func(i int) string { return names[i] }}
}

// newGeneratedLower builds a lower directory of n generated names.
func newGeneratedLower(n int) *fakeLower {
	return &fakeLower{n: n, nameAt: func(i int) string { return fmt.Sprintf("lower-%08d", i) }}
}

// CheckReleased checks if the cursor was released.
func (l *fakeLower) CheckReleased() bool { return l.released.Load() }

// GetProxyCursor returns nil, nil.
func (l *fakeLower) GetProxyCursor(context.Context) (unixfs.FSCursor, error) { return nil, nil }

// AddChangeCb does nothing: the fake never changes.
func (l *fakeLower) AddChangeCb(unixfs.FSCursorChangeCb) {}

// GetCursorOps returns the directory operations.
func (l *fakeLower) GetCursorOps(context.Context) (unixfs.FSCursorOps, error) {
	return &fakeLowerOps{l: l}, nil
}

// Release releases the cursor.
func (l *fakeLower) Release() { l.released.Store(true) }

// fakeLowerOps are the operations of fakeLower.
type fakeLowerOps struct {
	unixfs.FSCursorOps
	l *fakeLower
}

// CheckReleased checks if the cursor was released.
func (o *fakeLowerOps) CheckReleased() bool { return o.l.CheckReleased() }

// GetName returns the empty root name.
func (o *fakeLowerOps) GetName() string { return "" }

// GetIsDirectory returns true.
func (o *fakeLowerOps) GetIsDirectory() bool { return true }

// GetIsFile returns false.
func (o *fakeLowerOps) GetIsFile() bool { return false }

// GetIsSymlink returns false.
func (o *fakeLowerOps) GetIsSymlink() bool { return false }

// Lookup finds no child.
func (o *fakeLowerOps) Lookup(context.Context, string) (unixfs.FSCursor, error) {
	return nil, unixfs_errors.ErrNotExist
}

// ReaddirAll streams the generated entries, counting each one it delivers.
func (o *fakeLowerOps) ReaddirAll(ctx context.Context, skip uint64, cb func(unixfs.FSCursorDirent) error) error {
	// Refuse a released layer as a real layer does.
	if o.CheckReleased() {
		return unixfs_errors.ErrReleased
	}

	// Deliver each entry after the skipped ones until the callback stops.
	for i := int(skip); i < o.l.n; i++ { //nolint:gosec
		o.l.visited.Add(1)
		if err := cb(testDirent(o.l.nameAt(i))); err != nil {
			return err
		}
	}
	return nil
}

// newUpperWith builds an upper cursor holding an empty file per name.
func newUpperWith(t testing.TB, names ...string) unixfs.FSCursor {
	// Create the upper directory.
	t.Helper()
	bfs := memfs.New()
	if err := bfs.MkdirAll("./", 0o755); err != nil {
		t.Fatal(err)
	}

	// Create each file, including whiteout and opacity markers.
	for _, name := range names {
		f, err := bfs.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return unixfs_billy.NewBillyFSCursor(bfs, "")
}

// readdirAll lists the overlay directory from skip, stopping after limit entries if limit is set.
func readdirAll(t testing.TB, ops unixfs.FSCursorOps, skip uint64, limit int) []string {
	// Collect names until the limit stops the listing.
	t.Helper()
	var names []string
	err := ops.ReaddirAll(context.Background(), skip, func(ent unixfs.FSCursorDirent) error {
		names = append(names, ent.GetName())
		if limit > 0 && len(names) >= limit {
			return errReaddirStop
		}
		return nil
	})

	// Only the limit's own stop is an expected error.
	if err != nil && !errors.Is(err, errReaddirStop) {
		t.Fatal(err)
	}
	return names
}

// TestOverlayReaddirAllLayers checks which entries a listing shows for each layer shape.
func TestOverlayReaddirAllLayers(t *testing.T) {
	// Each case lists a directory whose layers hold the given names.
	tests := []struct {
		name  string
		lower []string
		upper []string
		want  []string
	}{
		{name: "lower-only", lower: []string{"b", "a"}, want: []string{"b", "a"}},
		{name: "upper-only", upper: []string{"b", "a"}, want: []string{"a", "b"}},
		{name: "upper-shadows-lower", lower: []string{"a", "b", "c"}, upper: []string{"b", "z"}, want: []string{"b", "z", "a", "c"}},
		{name: "whiteout", lower: []string{"a", "b", "c"}, upper: []string{".wh.b"}, want: []string{"a", "c"}},
		{name: "whiteout-and-upper", lower: []string{"a", "b"}, upper: []string{".wh.a", "c"}, want: []string{"c", "b"}},
		{name: "opaque", lower: []string{"a", "b"}, upper: []string{opaqueMarker, "c"}, want: []string{"c"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Compose the overlay from the case's layers.
			var lower unixfs.FSCursor
			if tt.lower != nil {
				lower = newFakeLower(tt.lower...)
			}
			root := NewOverlayFSCursor(lower, newUpperWith(t, tt.upper...))
			defer root.Release()
			ops := mustOps(t, root)

			// The whole listing shows the visible entries once.
			if got := readdirAll(t, ops, 0, 0); !slices.Equal(got, tt.want) {
				t.Fatalf("listing: got %v want %v", got, tt.want)
			}

			// Every skip returns the matching suffix.
			for skip := 0; skip <= len(tt.want)+1; skip++ {
				want := []string{}
				if skip < len(tt.want) {
					want = tt.want[skip:]
				}
				if got := readdirAll(t, ops, uint64(skip), 0); !slices.Equal(got, append([]string{}, want...)) && len(got)+len(want) != 0 {
					t.Fatalf("skip %d: got %v want %v", skip, got, want)
				}
			}

			// Fixed-size pages reassemble the listing.
			var paged []string
			for skip := 0; ; skip += 2 {
				page := readdirAll(t, ops, uint64(skip), 2)
				paged = append(paged, page...)
				if len(page) < 2 {
					break
				}
			}
			if !slices.Equal(paged, tt.want) {
				t.Fatalf("pages: got %v want %v", paged, tt.want)
			}
		})
	}
}

// TestOverlayReaddirAllCallbackError checks that an error from the callback stops
// the listing in either layer and is returned unchanged.
func TestOverlayReaddirAllCallbackError(t *testing.T) {
	// Compose an overlay with two upper entries and four lower entries.
	lower := newFakeLower("l1", "l2", "l3", "l4")
	root := NewOverlayFSCursor(lower, newUpperWith(t, "u1", "u2"))
	defer root.Release()
	ops := mustOps(t, root)

	// Stop inside the upper layer: the lower layer is never read.
	calls := 0
	err := ops.ReaddirAll(context.Background(), 0, func(unixfs.FSCursorDirent) error {
		calls++
		return errReaddirStop
	})
	if !errors.Is(err, errReaddirStop) || calls != 1 || lower.visited.Load() != 0 {
		t.Fatalf("upper stop: err=%v calls=%d lower visited=%d", err, calls, lower.visited.Load())
	}

	// Stop inside the lower layer: the rest of it is never read.
	calls = 0
	err = ops.ReaddirAll(context.Background(), 0, func(unixfs.FSCursorDirent) error {
		calls++
		if calls == 4 {
			return errReaddirStop
		}
		return nil
	})
	if !errors.Is(err, errReaddirStop) || calls != 4 || lower.visited.Load() != 2 {
		t.Fatalf("lower stop: err=%v calls=%d lower visited=%d", err, calls, lower.visited.Load())
	}
}

// TestOverlayReaddirAllLockFreeWhileStreaming checks that the overlay lock is not
// held while the lower layer streams or the callback runs: another overlay call
// completes while the callback waits for it.
func TestOverlayReaddirAllLockFreeWhileStreaming(t *testing.T) {
	// Compose an overlay with an upper entry and several lower entries.
	ctx := context.Background()
	root := NewOverlayFSCursor(newFakeLower("l1", "l2", "l3"), newUpperWith(t, "u1"))
	defer root.Release()
	ops := mustOps(t, root)

	// Block the callback on its first lower entry until Lookup returns elsewhere.
	lookedUp := make(chan error, 1)
	var listed []string
	err := ops.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		listed = append(listed, ent.GetName())
		if ent.GetName() != "l1" {
			return nil
		}

		// Look up an upper child from another goroutine, which needs the lock.
		go func() {
			child, err := ops.Lookup(ctx, "u1")
			if err == nil {
				child.Release()
			}
			lookedUp <- err
		}()

		// Wait for that Lookup to finish while this callback is still running.
		select {
		case err := <-lookedUp:
			return err
		case <-time.After(10 * time.Second):
			return errors.New("Lookup blocked while the listing streamed the lower layer")
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	// The listing continued past the blocked entry.
	if want := []string{"u1", "l1", "l2", "l3"}; !slices.Equal(listed, want) {
		t.Fatalf("listing: got %v want %v", listed, want)
	}
}

// TestOverlayReaddirAllReleasedWhileStreaming checks that releasing the overlay
// during a listing ends it with the layer's released error instead of a crash.
func TestOverlayReaddirAllReleasedWhileStreaming(t *testing.T) {
	// Compose an overlay over a lower layer that refuses reads once released.
	lower := newFakeLower("l1", "l2")
	root := NewOverlayFSCursor(lower, newUpperWith(t))
	ops := mustOps(t, root)

	// Release the overlay from the callback of the first entry.
	err := ops.ReaddirAll(context.Background(), 0, func(unixfs.FSCursorDirent) error {
		root.Release()
		return nil
	})

	// The listing in flight ends cleanly or with the released error.
	if err != nil && !errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("release error: %v", err)
	}

	// A new listing of the released overlay is refused.
	if err := ops.ReaddirAll(context.Background(), 0, func(unixfs.FSCursorDirent) error { return nil }); !errors.Is(err, unixfs_errors.ErrReleased) {
		t.Fatalf("listing after release: %v", err)
	}
}

// TestOverlayReaddirAllPageCostIndependentOfLowerSize checks that the lower
// entries read and the memory allocated by a page follow the upper layer and the
// page, not the size of the lower directory.
func TestOverlayReaddirAllPageCostIndependentOfLowerSize(t *testing.T) {
	// List a 10 entry page of a directory with three upper entries and one shadowed lower entry.
	const page = 10
	measure := func(lowerSize int) (visited int64, allocs float64) {
		// Compose the overlay over a generated lower directory.
		lower := newGeneratedLower(lowerSize)
		root := NewOverlayFSCursor(lower, newUpperWith(t, "u1", "u2", "lower-00000000"))
		defer root.Release()
		ops := mustOps(t, root)

		// Read one page and note how many lower entries it visited.
		lower.visited.Store(0)
		got := readdirAll(t, ops, 0, page)
		if len(got) != page {
			t.Fatalf("page size %d at lower size %d", len(got), lowerSize)
		}
		visitedOne := lower.visited.Load()

		// Count allocations per page.
		allocs = testing.AllocsPerRun(5, func() { readdirAll(t, ops, 0, page) })
		return visitedOne, allocs
	}

	// Compare a small and a large lower directory.
	smallVisited, smallAllocs := measure(50)
	largeVisited, largeAllocs := measure(20000)
	t.Logf("lower 50: visited=%d allocs/page=%.0f; lower 20000: visited=%d allocs/page=%.0f", smallVisited, smallAllocs, largeVisited, largeAllocs)

	// The page reads the same lower entries at both sizes: page minus the upper entries, plus the shadowed one.
	if smallVisited != largeVisited || largeVisited > page {
		t.Fatalf("lower entries visited: 50 -> %d, 20000 -> %d", smallVisited, largeVisited)
	}
	if largeAllocs > smallAllocs*1.25+10 {
		t.Fatalf("allocations grew with the lower directory: %.0f -> %.0f", smallAllocs, largeAllocs)
	}
}

// TestOverlayReaddirAllDeepPageReadsOnlyToTheOffset checks that a page deep in a
// large listing reads the lower entries up to its end, never the remainder.
func TestOverlayReaddirAllDeepPageReadsOnlyToTheOffset(t *testing.T) {
	// Compose an overlay whose upper layer shadows one lower entry, so skip cannot be delegated.
	const page, skip, size = 10, 1000, 20000
	lower := newGeneratedLower(size)
	root := NewOverlayFSCursor(lower, newUpperWith(t, "lower-00000005"))
	defer root.Release()
	ops := mustOps(t, root)

	// Read a page after the offset.
	got := readdirAll(t, ops, skip, page)
	if len(got) != page {
		t.Fatalf("page size %d", len(got))
	}

	// The lower layer was read to the end of the page and no further.
	if visited := lower.visited.Load(); visited > skip+page+1 {
		t.Fatalf("lower entries visited: %d for skip %d page %d of %d", visited, skip, page, size)
	}
}
