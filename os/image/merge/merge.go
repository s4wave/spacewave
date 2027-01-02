// Package os_image_merge composes ordered package UnixFS trees by reference
// (zero file copies) and computes revision diffs between merged roots.
package os_image_merge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	unixfs_overlay "github.com/s4wave/spacewave/db/unixfs/overlay"
)

// TreeDiff records added, modified, and removed file paths between two OS
// revision roots (used by the Machine OS view and approval gate summaries).
type TreeDiff struct {
	// Added lists paths present in the new root but absent in the old root.
	Added []string
	// Changed lists paths present in both roots whose content digest changed.
	Changed []string
	// Removed lists paths present in the old root but absent in the new root.
	Removed []string
}

// MergePackageTrees merges ordered package trees (bottom to top) by reference
// into one read-only FSCursor without copying file blocks.
func MergePackageTrees(packages []unixfs.FSCursor) (unixfs.FSCursor, error) {
	// Require at least one package tree to form a system root.
	if len(packages) == 0 {
		return nil, errors.New("merge: at least one package tree is required")
	}

	// Fold package trees bottom-to-top using OverlayFSCursor.
	root := packages[0]
	for _, pkg := range packages[1:] {
		root = unixfs_overlay.NewOverlayFSCursor(root, pkg)
	}
	return root, nil
}

// DiffPackageTrees computes the sorted paths of the files and symlinks that
// were added, changed or removed between oldRoot and newRoot.
func DiffPackageTrees(ctx context.Context, oldRoot, newRoot *unixfs.FSHandle) (*TreeDiff, error) {
	// Collect file path -> SHA-256 maps for both roots.
	oldMap, err := indexTreeFiles(ctx, oldRoot)
	if err != nil {
		return nil, err
	}
	newMap, err := indexTreeFiles(ctx, newRoot)
	if err != nil {
		return nil, err
	}

	// Classify every path as added, changed, or removed.
	diff := &TreeDiff{}
	for path, newSum := range newMap {
		oldSum, ok := oldMap[path]
		if !ok {
			diff.Added = append(diff.Added, path)
		} else if oldSum != newSum {
			diff.Changed = append(diff.Changed, path)
		}
	}
	for path := range oldMap {
		if _, ok := newMap[path]; !ok {
			diff.Removed = append(diff.Removed, path)
		}
	}
	sort.Strings(diff.Added)
	sort.Strings(diff.Changed)
	sort.Strings(diff.Removed)
	return diff, nil
}

// indexTreeFiles walks root and returns a map of relative file paths to their
// SHA-256 digests.
func indexTreeFiles(ctx context.Context, root *unixfs.FSHandle) (map[string][32]byte, error) {
	out := make(map[string][32]byte)
	if root == nil {
		return out, nil
	}
	if err := walkFiles(ctx, root, "", out); err != nil {
		return nil, err
	}
	return out, nil
}

// walkFiles recursively hashes the regular files and symlink targets under dir
// into out.
func walkFiles(ctx context.Context, dir *unixfs.FSHandle, prefix string, out map[string][32]byte) error {
	// Read directory entries before recursing.
	var entries []unixfs.FSCursorDirent
	if err := dir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		entries = append(entries, ent)
		return nil
	}); err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.GetName()
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		if ent.GetIsDirectory() {
			child, err := dir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = walkFiles(ctx, child, rel, out)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsSymlink() {
			target, absolute, err := dir.Readlink(ctx, name)
			if err != nil {
				return err
			}
			out[rel] = sha256.Sum256(fmt.Appendf(nil, "symlink %t %q", absolute, target))
			continue
		}
		if ent.GetIsFile() {
			f, err := unixfs_iofs.NewFS(ctx, dir).Open(name)
			if err != nil {
				return err
			}
			h := sha256.New()
			_, err = io.Copy(h, f)
			_ = f.Close()
			if err != nil {
				return err
			}
			var sum [32]byte
			copy(sum[:], h.Sum(nil))
			out[rel] = sum
		}
	}
	return nil
}
