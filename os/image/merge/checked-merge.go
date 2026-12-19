package os_image_merge

import (
	"cmp"
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
)

// CheckedMergeResult holds a reference-merged package root together with every
// path collision observed across the ordered inputs.
type CheckedMergeResult struct {
	// Root is the merged read-only UnixFS cursor in declared bottom-to-top order.
	Root unixfs.FSCursor
	// Collisions lists every path collision sorted deterministically by path.
	Collisions []MergeCollision
	// FileCount is the number of unique non-directory entries across the merged root.
	FileCount int
}

// Release releases the underlying merged UnixFS cursor.
func (r *CheckedMergeResult) Release() {
	if r != nil && r.Root != nil {
		r.Root.Release()
	}
}

// MergePackageTreesChecked merges named package trees bottom-to-top by
// reference and records every path overridden by a later tree.
func MergePackageTreesChecked(ctx context.Context, trees []NamedTree) (*CheckedMergeResult, error) {
	// Validate each named tree before inspecting entries or composing overlays.
	if len(trees) == 0 {
		return nil, errors.New("merge: at least one package tree is required")
	}
	cursors := make([]unixfs.FSCursor, 0, len(trees))
	for i, tree := range trees {
		if tree.Name == "" {
			return nil, errors.Errorf("merge: tree[%d] has empty name", i)
		}
		if tree.Cursor == nil {
			return nil, errors.Errorf("merge: tree %q has nil cursor", tree.Name)
		}
		cursors = append(cursors, tree.Cursor)
	}

	// Track which tree owns each relative non-directory path to surface collisions.
	owners := make(map[string]string)
	var collisions []MergeCollision
	for _, tree := range trees {
		paths, err := collectCursorPaths(ctx, tree.Cursor)
		if err != nil {
			return nil, errors.Wrapf(err, "merge: inspect tree %q", tree.Name)
		}
		for _, p := range paths {
			if prev, exists := owners[p]; exists {
				collisions = append(collisions, MergeCollision{
					Path:           p,
					OverriddenTree: prev,
					WinningTree:    tree.Name,
				})
			}
			owners[p] = tree.Name
		}
	}

	// Sort collisions deterministically before folding the overlay cursors.
	slices.SortFunc(collisions, func(a, b MergeCollision) int {
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		if c := cmp.Compare(a.OverriddenTree, b.OverriddenTree); c != 0 {
			return c
		}
		return cmp.Compare(a.WinningTree, b.WinningTree)
	})
	root, err := MergePackageTrees(cursors)
	if err != nil {
		return nil, err
	}
	return &CheckedMergeResult{
		Root:       root,
		Collisions: collisions,
		FileCount:  len(owners),
	}, nil
}

// collectCursorPaths lists all non-directory relative paths under cur.
func collectCursorPaths(ctx context.Context, cur unixfs.FSCursor) ([]string, error) {
	// Open a non-owning handle so the caller retains cursor ownership for merging.
	h, err := unixfs.NewFSHandle(cur)
	if err != nil {
		return nil, err
	}
	var paths []string
	if err := walkCursorPaths(ctx, h, "", &paths); err != nil {
		return nil, err
	}
	slices.Sort(paths)
	return paths, nil
}

// walkCursorPaths recursively appends non-directory paths beneath dir to out.
func walkCursorPaths(ctx context.Context, dir *unixfs.FSHandle, prefix string, out *[]string) error {
	// Read all entries in dir before descending into subdirectories.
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
			err = walkCursorPaths(ctx, child, rel, out)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		*out = append(*out, rel)
	}
	return nil
}
