package unixfs_overlay

import (
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// openTestOverlay opens a handle on an overlay of the lower fixture.
func openTestOverlay(t *testing.T) *unixfs.FSHandle {
	root := NewOverlayFSCursor(mustLower(t), mustUpper(t))
	h, err := unixfs.NewFSHandle(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Release)
	return h
}

// mkdirs creates a directory path below h.
func mkdirs(t *testing.T, h *unixfs.FSHandle, path ...string) {
	t.Helper()
	if err := h.MkdirAll(t.Context(), path, 0o755, overlayTestTime); err != nil {
		t.Fatal(err)
	}
}

// pathNames lists the names in a directory below h.
func pathNames(t *testing.T, h *unixfs.FSHandle, path string) []string {
	// Open the directory.
	t.Helper()
	dir, _, err := h.LookupPath(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Release()

	// Collect its names.
	var names []string
	if err := dir.ReaddirAll(t.Context(), 0, func(ent unixfs.FSCursorDirent) error {
		names = append(names, ent.GetName())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return names
}

// TestOverlayOpaqueHidesNestedLower recreates a removed directory with the same
// subdirectory and checks that the removed files stay gone.
func TestOverlayOpaqueHidesNestedLower(t *testing.T) {
	// Put the lower fixture's dir one level down through a second overlay.
	lower := NewOverlayFSCursor(mustUpper(t), mustUpper(t))
	lowerHandle, err := unixfs.NewFSHandle(lower)
	if err != nil {
		t.Fatal(err)
	}
	mkdirs(t, lowerHandle, "top", "sub", "stale")
	h, err := unixfs.NewFSHandle(NewOverlayFSCursor(lower, mustUpper(t)))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Release()

	// Remove the tree and create its directories again.
	if err := h.Remove(t.Context(), []string{"top"}, overlayTestTime); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, h, "top")
	mkdirs(t, h, "top", "sub")
	if names := pathNames(t, h, "top/sub"); len(names) != 0 {
		t.Fatalf("recreated directory shows removed entries %v", names)
	}
}

// TestOverlayRenameKeepsLowerEntries checks that renaming a directory never
// drops the entries its lower layer holds.
func TestOverlayRenameKeepsLowerEntries(t *testing.T) {
	// The directory cannot move while the lower layer shows entries in it.
	h := openTestOverlay(t)
	if err := h.RenameEntry(t.Context(), "dir", h, "moved", overlayTestTime); !errors.Is(err, unixfs_errors.ErrCrossFsRename) {
		t.Fatalf("rename of a lower directory = %v, want ErrCrossFsRename", err)
	}
	if names := pathNames(t, h, "dir"); len(names) != 1 || names[0] != "lower-dir.txt" {
		t.Fatalf("directory after the refused rename: %v", names)
	}

	// Once emptied it moves.
	dir, err := h.Lookup(t.Context(), "dir")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Release()
	if err := dir.Remove(t.Context(), []string{"lower-dir.txt"}, overlayTestTime); err != nil {
		t.Fatal(err)
	}
	if err := h.RenameEntry(t.Context(), "dir", h, "moved", overlayTestTime); err != nil {
		t.Fatal(err)
	}
	if names := pathNames(t, h, "moved"); len(names) != 0 {
		t.Fatalf("moved directory shows %v", names)
	}
}

// TestOverlayRenameOverRemovedDirectory checks that a directory moved to the
// name of a removed lower directory does not show that directory's entries.
func TestOverlayRenameOverRemovedDirectory(t *testing.T) {
	h := openTestOverlay(t)
	if err := h.Remove(t.Context(), []string{"dir"}, overlayTestTime); err != nil {
		t.Fatal(err)
	}
	mkdirs(t, h, "fresh")
	if err := h.RenameEntry(t.Context(), "fresh", h, "dir", overlayTestTime); err != nil {
		t.Fatal(err)
	}
	if names := pathNames(t, h, "dir"); len(names) != 0 {
		t.Fatalf("moved directory shows removed entries %v", names)
	}
}
