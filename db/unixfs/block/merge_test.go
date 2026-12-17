//go:build !js

package unixfs_block

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/testbed"
)

// TestMergeDirectoryByRefMatchesBillyCopy verifies that composing two stored
// UnixFS trees by reference (moving a nested bldr-web-pkgs subtree to the root
// and merging overlapping scoped packages) produces the exact same root
// BlockRef as committing the equivalent directory layout from disk.
func TestMergeDirectoryByRefMatchesBillyCopy(t *testing.T) {
	ctx := t.Context()
	ts := timestamp.New(time.Unix(1700000000, 0))

	success := testbed.RunSubtest(t, "MergeMatchesDisk", func(t *testing.T, tb *testbed.Testbed) {
		// Commit two source trees matching esbuild and vite sub-manifest outputs.
		esbDir := t.TempDir()
		writeMergeTestFile(t, esbDir, "be/index.mjs", "export const be = 1;\n")
		writeMergeTestFile(t, esbDir, "bldr-web-pkgs/@scope/a/index.mjs", "export const a = 1;\n")
		writeMergeTestFile(t, esbDir, "bldr-web-pkgs/esb-only/index.mjs", "export const e = 1;\n")

		viteDir := t.TempDir()
		writeMergeTestFile(t, viteDir, "b/fe/app.mjs", "export const fe = 1;\n")
		writeMergeTestFile(t, viteDir, "bldr-web-pkgs/@scope/b/index.mjs", "export const b = 2;\n")
		writeMergeTestFile(t, viteDir, "bldr-web-pkgs/vite-only/index.mjs", "export const v = 2;\n")

		esbRef := commitDiskTreeForMergeTest(ctx, t, tb, esbDir, ts)
		viteRef := commitDiskTreeForMergeTest(ctx, t, tb, viteDir, ts)

		// Commit the equivalent flattened layout from disk as the reference root.
		expectedDir := t.TempDir()
		writeMergeTestFile(t, expectedDir, "esb/be/index.mjs", "export const be = 1;\n")
		writeMergeTestFile(t, expectedDir, "v/b/fe/app.mjs", "export const fe = 1;\n")
		writeMergeTestFile(t, expectedDir, "bldr-web-pkgs/@scope/a/index.mjs", "export const a = 1;\n")
		writeMergeTestFile(t, expectedDir, "bldr-web-pkgs/@scope/b/index.mjs", "export const b = 2;\n")
		writeMergeTestFile(t, expectedDir, "bldr-web-pkgs/esb-only/index.mjs", "export const e = 1;\n")
		writeMergeTestFile(t, expectedDir, "bldr-web-pkgs/vite-only/index.mjs", "export const v = 2;\n")
		expectedRef := commitDiskTreeForMergeTest(ctx, t, tb, expectedDir, ts)

		// Compose the combined tree by reference from the two stored roots.
		bls, err := tb.BuildEmptyCursor(ctx)
		if err != nil {
			t.Fatal(err)
		}
		btx, bcs := bls.BuildTransaction(nil)
		bcs.SetBlock(NewFSNode(NodeType_NodeType_DIRECTORY, 0, ts.CloneVT()), true)
		dst, err := NewFSTree(ctx, bcs, NodeType_NodeType_DIRECTORY)
		if err != nil {
			t.Fatal(err)
		}
		exclude := map[string]bool{"bldr-web-pkgs": true}
		for _, sub := range []struct {
			subdir string
			ref    *block.BlockRef
		}{
			{subdir: "esb", ref: esbRef},
			{subdir: "v", ref: viteRef},
		} {
			subDir, err := dst.Mknod(sub.subdir, NodeType_NodeType_DIRECTORY, nil, 0o755, ts.CloneVT())
			if err != nil {
				t.Fatal(err)
			}
			if err := MergeDirectoryByRef(ctx, subDir, sub.ref, exclude, ts.CloneVT()); err != nil {
				t.Fatal(err)
			}
			subTree, err := dst.OpenVersion(ctx, sub.ref)
			if err != nil {
				t.Fatal(err)
			}
			wpDirent, err := subTree.Lookup("bldr-web-pkgs")
			if err != nil {
				t.Fatal(err)
			}
			if wpDirent != nil {
				if err := AttachOrMergeDirectoryByRef(ctx, dst, "bldr-web-pkgs", wpDirent.GetNodeRef(), ts.CloneVT()); err != nil {
					t.Fatal(err)
				}
			}
		}
		composedRef, _, err := btx.Write(ctx, true)
		if err != nil {
			t.Fatal(err)
		}

		// Assert the composed tree matches the disk-committed reference exactly.
		if !composedRef.EqualVT(expectedRef) {
			t.Fatalf("composed root ref = %s, want %s", composedRef.MarshalString(), expectedRef.MarshalString())
		}
	})
	if !success {
		t.Fail()
	}
}

func commitDiskTreeForMergeTest(
	ctx context.Context,
	t *testing.T,
	tb *testbed.Testbed,
	dir string,
	ts *timestamp.Timestamp,
) *block.BlockRef {
	t.Helper()

	// Create a new block transaction and copy the on-disk directory into it.
	bls, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	btx, bcs := bls.BuildTransaction(nil)
	if err := CreateFromBillyFS(ctx, bcs, osfs.New(dir, osfs.WithBoundOS()), ts.CloneVT()); err != nil {
		t.Fatal(err)
	}
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func writeMergeTestFile(t *testing.T, root, rel, contents string) {
	t.Helper()

	// Create parent directories with 0755 and write the file with 0644.
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
