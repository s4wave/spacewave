package unixfs_overlay

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
)

// TestOverlayFSCursorRootOutlivesChanges verifies that the root stays usable
// after more changes beneath it than the overlay remembers. The root has no
// parent to look it up again, so a root that reported released would fail every
// later operation on the tree.
func TestOverlayFSCursorRootOutlivesChanges(t *testing.T) {
	// Open the overlay and a directory in it.
	ctx, dirType := t.Context(), unixfs.NewFSCursorNodeType_Dir()
	root, err := unixfs.NewFSHandle(NewOverlayFSCursor(mustLower(t), mustUpper(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Release()
	if err := root.Mknod(ctx, true, []string{"new"}, dirType, 0o755, overlayTestTime); err != nil {
		t.Fatal(err)
	}
	dir, err := root.Lookup(ctx, "new")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Release()

	// Create and remove many entries without using the root.
	for i := range 200 {
		name := []string{strconv.Itoa(i)}
		if err := dir.Mknod(ctx, true, name, dirType, 0o755, overlayTestTime); err != nil {
			t.Fatal(err)
		}
		if err := dir.Remove(ctx, name, overlayTestTime); err != nil {
			t.Fatal(err)
		}
	}

	// Read and change the root.
	if _, err := root.GetFileInfo(ctx); err != nil {
		t.Fatal(err)
	}
	if err := root.RemoveEntry(ctx, "new", overlayTestTime); err != nil {
		t.Fatal(err)
	}
	base, err := root.Lookup(ctx, "base.txt")
	if err != nil {
		t.Fatal(err)
	}
	base.Release()
}
