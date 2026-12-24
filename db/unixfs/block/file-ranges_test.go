package unixfs_block

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/file"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/sirupsen/logrus"
)

// newFilesTree returns a stored directory tree holding an empty file for each
// name, and the transaction that writes it.
func newFilesTree(ctx context.Context, t *testing.T, names ...string) (*bucket_lookup.Cursor, *block.Transaction, *FSTree) {
	// Start a testbed.
	t.Helper()
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Create the files.
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(NewFSNode(NodeType_NodeType_DIRECTORY, 0, nil), true)
	root, err := NewFSTree(ctx, bcs, NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := Mknod(root, [][]string{{name}}, NodeType_NodeType_FILE, 0, nil); err != nil {
			t.Fatal(err)
		}
	}
	return oc, btx, root
}

// readStoredFiles writes btx, then returns the contents and the range count of
// each named file.
func readStoredFiles(ctx context.Context, t *testing.T, btx *block.Transaction, names ...string) ([][]byte, []int) {
	// Reload the stored tree.
	t.Helper()
	_, bcs, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	root, err := NewFSTree(ctx, bcs, NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}

	// Read each file.
	var contents [][]byte
	var ranges []int
	for _, name := range names {
		child, _, err := root.LookupFollowDirent(name)
		if err != nil {
			t.Fatal(err)
		}
		fh, err := child.BuildFileHandle(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer fh.Close()
		data, err := io.ReadAll(fh)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := block.UnmarshalBlock[file.File](ctx, fh.GetCursor())
		if err != nil {
			t.Fatal(err)
		}
		contents = append(contents, data)
		ranges = append(ranges, len(stored.GetRanges()))
	}
	return contents, ranges
}

// TestAppendBytesAndBlob checks that appending bytes and appending a stored blob
// leave the same contents in the same number of ranges.
func TestAppendBytesAndBlob(t *testing.T) {
	// Write the same start to two files.
	ctx := t.Context()
	oc, btx, root := newFilesTree(ctx, t, "bytes", "blob")
	first := bytes.Repeat([]byte("unixfs-writeat-"), 96)
	second := bytes.Repeat([]byte("blob-append-"), 48)
	for _, name := range []string{"bytes", "blob"} {
		if err := WriteAt(ctx, root, nil, []string{name}, 0, int64(len(first)), bytes.NewReader(first), nil); err != nil {
			t.Fatal(err)
		}
	}

	// Append bytes to one, and a stored blob to the other.
	if err := WriteAt(ctx, root, nil, []string{"bytes"}, int64(len(first)), int64(len(second)), bytes.NewReader(second), nil); err != nil {
		t.Fatal(err)
	}
	blobBtx, blobBcs := oc.BuildTransaction(nil)
	if _, err := blob.BuildBlob(ctx, int64(len(second)), bytes.NewReader(second), blobBcs, nil); err != nil {
		t.Fatal(err)
	}
	ref, _, err := blobBtx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBlob(ctx, root, []string{"blob"}, int64(len(first)), ref, true, false, nil); err != nil {
		t.Fatal(err)
	}

	// Extend both with a sparse tail.
	want := append(append(bytes.Clone(first), second...), make([]byte, 16)...)
	for _, name := range []string{"bytes", "blob"} {
		if err := TruncateFile(ctx, root, []string{name}, int64(len(want)), nil); err != nil {
			t.Fatal(err)
		}
	}

	// Compare them.
	contents, ranges := readStoredFiles(ctx, t, btx, "bytes", "blob")
	if !bytes.Equal(contents[0], want) || !bytes.Equal(contents[1], want) {
		t.Fatal("an appended file reads back different contents")
	}
	if ranges[0] != ranges[1] {
		t.Fatalf("appended bytes left %d ranges, an appended blob %d", ranges[0], ranges[1])
	}
}

// TestOverwriteDropsCoveredRange checks that overlapping writes read back as
// written, and that a write covered by a later one leaves no range.
func TestOverwriteDropsCoveredRange(t *testing.T) {
	// Overwrite parts of a file, one of them twice.
	ctx := t.Context()
	_, btx, root := newFilesTree(ctx, t, "file")
	want := bytes.Repeat([]byte("unixfs-random-overwrite-base-"), 128)
	writes := []struct {
		offset int
		data   []byte
	}{
		{0, bytes.Clone(want)},
		{96, bytes.Repeat([]byte("a"), 64)},
		{96, bytes.Repeat([]byte("b"), 64)},
		{220, bytes.Repeat([]byte("c"), 48)},
		{300, bytes.Repeat([]byte("d"), 24)},
	}
	for _, write := range writes {
		copy(want[write.offset:], write.data)
		if err := WriteAt(ctx, root, nil, []string{"file"}, int64(write.offset), int64(len(write.data)), bytes.NewReader(write.data), nil); err != nil {
			t.Fatal(err)
		}
	}

	// Read it back.
	contents, ranges := readStoredFiles(ctx, t, btx, "file")
	if !bytes.Equal(contents[0], want) {
		t.Fatal("the overwritten file reads back different contents")
	}
	if ranges[0] <= 1 || ranges[0] >= len(writes) {
		t.Fatalf("%d writes left %d ranges", len(writes), ranges[0])
	}
}
