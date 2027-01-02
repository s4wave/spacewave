package unixfs_block_fs

import (
	"math"
	"testing"

	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/sirupsen/logrus"
)

// TestReaddirAllSkip checks that a skip resumes a listing, and that one no
// signed integer holds lists nothing instead of walking up from a negative
// index.
func TestReaddirAllSkip(t *testing.T) {
	// Store a directory of three entries.
	ctx := t.Context()
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	root, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	if err := unixfs_block.Mknod(root, [][]string{{"a"}, {"b"}, {"c"}}, unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil); err != nil {
		t.Fatal(err)
	}
	res, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	oc.SetRootRef(res)

	// Open the directory.
	cursor, err := NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc, nil).GetProxyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ops, err := cursor.GetCursorOps(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// List it from each skip.
	for skip, want := range map[uint64]int{0: 3, 2: 1, 3: 0, 1 << 62: 0, 1 << 63: 0, math.MaxUint64: 0} {
		got := 0
		err := ops.ReaddirAll(ctx, skip, func(unixfs.FSCursorDirent) error {
			got++
			return nil
		})
		if err != nil || got != want {
			t.Errorf("skip %d listed %d entries with error %v, want %d", skip, got, err, want)
		}
	}
}
