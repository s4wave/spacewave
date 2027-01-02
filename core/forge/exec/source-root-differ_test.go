//go:build !js && !tinygo

package space_exec

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_lib_util_inputfs "github.com/s4wave/spacewave/forge/lib/util/inputfs"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

// timedExecHandle is a pluginExecHandleStub with a time to store files at.
type timedExecHandle struct {
	*pluginExecHandleStub
}

// GetTimestamp returns a fixed time.
func (h *timedExecHandle) GetTimestamp() *timestamp.Timestamp {
	return &timestamp.Timestamp{Seconds: 1}
}

// editedSourceRoots stores a source tree of dirs directories with ten files each
// and the same tree after an edit, and passes both to cb.
func editedSourceRoots(tb testing.TB, dirs int, cb func(ctx context.Context, h forge_target.ExecControllerHandle, before, after *bucket.ObjectRef)) {
	// Write the tree.
	tb.Helper()
	root := tb.TempDir()
	for i := range dirs {
		dir := filepath.Join(root, fmt.Sprintf("d%05d", i))
		if err := os.Mkdir(dir, 0o755); err != nil {
			tb.Fatal(err)
		}
		for j := range 10 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.ts", j)), []byte(strconv.Itoa(i*10+j)), 0o644); err != nil {
				tb.Fatal(err)
			}
		}
	}

	// Store it, remove one directory and one file, change a file, and store it
	// again.
	world := world_testbed.MustDefault(tb, tb.Context())
	stage, err := world.Engine.StageWorldState(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}
	defer stage.Release()
	err = stage.AccessWorldState(tb.Context(), nil, func(cs *bucket_lookup.Cursor) error {
		ctx, h := tb.Context(), &timedExecHandle{&pluginExecHandleStub{cursor: cs}}
		before, err := forge_lib_util_inputfs.StoreOutputTree(ctx, h, root)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(filepath.Join(root, "d00001")); err != nil {
			return err
		}
		if err := os.Remove(filepath.Join(root, "d00002", "f3.ts")); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, "d00000", "f0.ts"), []byte("edited"), 0o644); err != nil {
			return err
		}
		after, err := forge_lib_util_inputfs.StoreOutputTree(ctx, h, root)
		if err != nil {
			return err
		}
		cb(ctx, h, &bucket.ObjectRef{RootRef: before}, &bucket.ObjectRef{RootRef: after})
		return nil
	})
	if err != nil {
		tb.Fatal(err)
	}
}

// TestSourceRootDifferUnlinksRemovedTree checks the paths of a diff that removes
// a directory and leaves others alone.
func TestSourceRootDifferUnlinksRemovedTree(t *testing.T) {
	editedSourceRoots(t, 5, func(ctx context.Context, h forge_target.ExecControllerHandle, before, after *bucket.ObjectRef) {
		// Diff the two roots.
		differ := newSourceRootDiffer()
		if err := differ.Seed(ctx, h, before); err != nil {
			t.Fatal(err)
		}
		changes, _, err := differ.Diff(ctx, h, after)
		if err != nil {
			t.Fatal(err)
		}

		// Expect each removed file, then the changed one.
		want := make([]string, 0, 12)
		for j := range 10 {
			want = append(want, fmt.Sprintf("d00001/f%d.ts", j))
		}
		want = append(want, "d00002/f3.ts", "d00000/f0.ts")
		if len(changes) != len(want) {
			t.Fatalf("%d changes, want %d: %v", len(changes), len(want), changes)
		}
		for i, change := range changes {
			kind := bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK
			if i == len(want)-1 {
				kind = bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE
			}
			if change.GetPath() != want[i] || change.GetKind() != kind {
				t.Fatalf("change %d = %v, want %s %s", i, change, kind, want[i])
			}
		}
	})
}

// BenchmarkSourceRootDiff diffs one edit in ever larger trees.
func BenchmarkSourceRootDiff(b *testing.B) {
	for _, dirs := range []int{50, 500} {
		b.Run(strconv.Itoa(dirs), func(b *testing.B) {
			editedSourceRoots(b, dirs, func(ctx context.Context, h forge_target.ExecControllerHandle, before, after *bucket.ObjectRef) {
				differ := newSourceRootDiffer()
				if err := differ.Seed(ctx, h, before); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				for b.Loop() {
					if _, _, err := differ.Diff(ctx, h, after); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}
