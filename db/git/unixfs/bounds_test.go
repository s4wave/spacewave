package unixfs_git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/filemode"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// lookupOps opens the cursor operations at path beneath c.
func lookupOps(tb testing.TB, c unixfs.FSCursor, path ...string) unixfs.FSCursorOps {
	// Open the root operations.
	tb.Helper()
	ops, err := c.GetCursorOps(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}

	// Walk to the path one name at a time.
	for _, name := range path {
		child, err := ops.Lookup(tb.Context(), name)
		if err != nil {
			tb.Fatal(err)
		}
		if ops, err = child.GetCursorOps(tb.Context()); err != nil {
			tb.Fatal(err)
		}
	}
	return ops
}

// stageTempObject stages an empty temporary object file, as Git does before it
// streams an object, and returns its operations.
func stageTempObject(tb testing.TB) unixfs.FSCursorOps {
	// Create the object's prefix directory and the temporary file in it.
	tb.Helper()
	cursor := NewDotGitFSCursorWithOptions(&dotGitTestTx{Storer: memory.NewStorage()}, "", WithDotGitWritable(true))
	tb.Cleanup(cursor.Release)
	objects := lookupOps(tb, cursor, "objects")
	if err := objects.Mknod(tb.Context(), true, []string{"ab"}, unixfs.NewFSCursorNodeType_Dir(), 0o755, time.Time{}); err != nil {
		tb.Fatal(err)
	}
	prefix := lookupOps(tb, cursor, "objects", "ab")
	err := prefix.MknodWithContent(tb.Context(), "tmp_obj_x", unixfs.NewFSCursorNodeType_File(), 0, bytes.NewReader(nil), 0o644, time.Time{})
	if err != nil {
		tb.Fatal(err)
	}
	return lookupOps(tb, cursor, "objects", "ab", "tmp_obj_x")
}

// TestReaddirAllSkipPastEnd checks that a skip no signed integer holds lists
// nothing in a tree and in each kind of .git directory.
func TestReaddirAllSkipPastEnd(t *testing.T) {
	// Open a tree, and .git directories with fixed, reference and staged entries.
	s := memory.NewStorage()
	tree := buildTestTree(t, s)
	dirs := map[string]unixfs.FSCursorOps{
		"tree":    lookupOps(t, NewGitFSCursor(s, tree, "")),
		"git":     lookupOps(t, newTestDotGitCursor(t, s)),
		"objects": lookupOps(t, newTestDotGitCursor(t, s), "objects"),
		"refs":    lookupOps(t, newTestDotGitCursor(t, s), "refs"),
	}

	// List each past its end.
	for name, ops := range dirs {
		for _, skip := range []uint64{1 << 20, 1 << 63, math.MaxUint64} {
			err := ops.ReaddirAll(t.Context(), skip, func(ent unixfs.FSCursorDirent) error {
				t.Errorf("%s: skip %d listed %q", name, skip, ent.GetName())
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestReadAtNegativeOffset checks that a tree file refuses a negative offset.
func TestReadAtNegativeOffset(t *testing.T) {
	s := memory.NewStorage()
	ops := lookupOps(t, NewGitFSCursor(s, buildTestTree(t, s), ""), "README.md")
	n, err := ops.ReadAt(t.Context(), -1, make([]byte, 4))
	if n != 0 || !errors.Is(err, unixfs_errors.ErrNegativeOffset) {
		t.Fatalf("read %d bytes with error %v", n, err)
	}
}

// TestStagedFileRefusesHugeSize checks that a write or truncation far past the
// staged bytes fails instead of allocating up to it, and leaves the content.
func TestStagedFileRefusesHugeSize(t *testing.T) {
	// Stage a few bytes.
	ops, ctx := stageTempObject(t), t.Context()
	if err := ops.WriteAt(ctx, 0, []byte("kept"), time.Time{}); err != nil {
		t.Fatal(err)
	}

	// Refuse each size the caller names but never sent.
	for _, size := range []uint64{1 << 40, 1 << 62, math.MaxUint64} {
		if err := ops.Truncate(ctx, size, time.Time{}); err == nil {
			t.Errorf("truncated to %d", size)
		}
	}
	for _, offset := range []int64{1 << 40, 1 << 62, math.MaxInt64} {
		if err := ops.WriteAt(ctx, offset, []byte("x"), time.Time{}); err == nil {
			t.Errorf("wrote at %d", offset)
		}
	}

	// Read the staged bytes back.
	buf := make([]byte, 8)
	n, err := ops.ReadAt(ctx, 0, buf)
	if err != io.EOF || string(buf[:n]) != "kept" {
		t.Fatalf("staged content %q with error %v", buf[:n], err)
	}
}

// TestStagedFileTruncateClearsTail checks that a file truncated and then grown
// reads zeros where its old bytes were.
func TestStagedFileTruncateClearsTail(t *testing.T) {
	// Write, cut and regrow the staged file by truncation and by a later write.
	ops, ctx := stageTempObject(t), t.Context()
	steps := []error{
		ops.WriteAt(ctx, 0, []byte("abcdefgh"), time.Time{}),
		ops.Truncate(ctx, 2, time.Time{}),
		ops.Truncate(ctx, 4, time.Time{}),
		ops.WriteAt(ctx, 6, []byte("z"), time.Time{}),
	}
	if err := errors.Join(steps...); err != nil {
		t.Fatal(err)
	}

	// Check the bytes, the size and a read past the end.
	buf := make([]byte, 7)
	if n, err := ops.ReadAt(ctx, 0, buf); err != nil || string(buf[:n]) != "ab\x00\x00\x00\x00z" {
		t.Fatalf("staged content %q with error %v", buf[:n], err)
	}
	if size, err := ops.GetSize(ctx); err != nil || size != 7 {
		t.Fatalf("size %d with error %v", size, err)
	}
	if n, err := ops.ReadAt(ctx, 7, buf); err != io.EOF || n != 0 {
		t.Fatalf("read %d bytes past the end with error %v", n, err)
	}
}

// TestGitTreeConcurrentReads checks that concurrent requests on one tree never
// use its object store at the same time.
func TestGitTreeConcurrentReads(t *testing.T) {
	// Open a tree in a store that detects concurrent use.
	s := &exclusiveStorer{Storage: memory.NewStorage()}
	handle, err := unixfs.NewFSHandle(NewGitFSCursor(s, buildTestTree(t, s.Storage), ""))
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Release()

	// Look up and read a file from many goroutines.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			child, err := handle.Lookup(t.Context(), "README.md")
			if err != nil {
				t.Error(err)
				return
			}
			defer child.Release()
			if _, err := child.ReadAt(t.Context(), 0, make([]byte, 4)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if s.overlapped {
		t.Fatal("concurrent use of the object store")
	}
}

// BenchmarkStagedSequentialWrites measures Git streaming one object into a
// staged file in 4 KiB writes.
func BenchmarkStagedSequentialWrites(b *testing.B) {
	for _, writes := range []int{100, 1000} {
		b.Run(strconv.Itoa(writes), func(b *testing.B) {
			ops, data, ctx := stageTempObject(b), make([]byte, 4096), context.Background()
			b.SetBytes(int64(writes * len(data)))
			for b.Loop() {
				// Empty the file, then append each write to it.
				if err := ops.Truncate(ctx, 0, time.Time{}); err != nil {
					b.Fatal(err)
				}
				for i := range writes {
					if err := ops.WriteAt(ctx, int64(i*len(data)), data, time.Time{}); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}

// BenchmarkTreeFileSequentialReads measures reading a file of a Git tree in
// order with 4 KiB reads.
func BenchmarkTreeFileSequentialReads(b *testing.B) {
	for _, reads := range []int{100, 1000} {
		b.Run(strconv.Itoa(reads), func(b *testing.B) {
			// Store one file of the given number of reads in a tree.
			s, buf := memory.NewStorage(), make([]byte, 4096)
			obj := s.NewEncodedObject()
			obj.SetType(plumbing.BlobObject)
			w, err := obj.Writer()
			if err != nil {
				b.Fatal(err)
			}
			if _, err := w.Write(make([]byte, reads*len(buf))); err != nil {
				b.Fatal(err)
			}
			hash, err := s.SetEncodedObject(obj)
			if err != nil {
				b.Fatal(err)
			}
			tree := &object.Tree{Entries: []object.TreeEntry{{Name: "f", Mode: filemode.Regular, Hash: hash}}}
			ops := lookupOps(b, NewGitFSCursor(s, tree, ""), "f")

			// Read the file in order.
			b.SetBytes(int64(reads * len(buf)))
			for b.Loop() {
				for i := range reads {
					if _, err := ops.ReadAt(b.Context(), int64(i*len(buf)), buf); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
