package unixfs_block

import (
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/testbed"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/sirupsen/logrus"
)

// newTestTree builds an empty directory in a new testbed.
func newTestTree(t *testing.T) *FSTree {
	// Start a testbed with an empty object cursor.
	ctx := t.Context()
	tb, err := testbed.NewTestbed(ctx, logrus.NewEntry(logrus.New()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	oc, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(oc.Release)

	// Initialize the root directory.
	_, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(NewFSNode(NodeType_NodeType_DIRECTORY, 0, nil), true)
	tree, err := NewFSTree(ctx, bcs, NodeType_NodeType_DIRECTORY)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// TestInvalidNamesAreRefused checks that no entry is stored under a name or type
// that makes its directory fail validation when it is read back.
func TestInvalidNamesAreRefused(t *testing.T) {
	// Try each invalid name as a file and as a symlink.
	tree := newTestTree(t)
	lnk := NewFSSymlink(NewFSPath([]string{"target"}, false))
	for _, name := range []string{"", ".", "..", "a/b", "bad\xff"} {
		if _, err := tree.Mknod(name, NodeType_NodeType_FILE, nil, 0, nil); err == nil {
			t.Errorf("created file %q", name)
		}
		if _, err := tree.Symlink(false, name, lnk, nil); err == nil {
			t.Errorf("created symlink %q", name)
		}
	}

	// Refuse a node type no reader accepts.
	if _, err := tree.Mknod("unknown", NodeType_NodeType_UNKNOWN, nil, 0, nil); err == nil {
		t.Error("created a node of unknown type")
	}

	// The directory stays readable.
	if err := tree.node.Validate(false); err != nil {
		t.Fatalf("directory no longer validates: %v", err)
	}
}

// TestWriteAtRefusesNegativeOffset checks that a negative offset is refused
// before it wraps to a huge position.
func TestWriteAtRefusesNegativeOffset(t *testing.T) {
	tree := newTestTree(t)
	file, err := tree.Mknod("file", NodeType_NodeType_FILE, nil, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	err = file.WriteAt(t.Context(), nil, -1, 4, strings.NewReader("data"), nil)
	if err != unixfs_errors.ErrNegativeOffset || file.FileSize() != 0 {
		t.Fatalf("write at -1 = %v with size %d", err, file.FileSize())
	}
}

// TestPathCloneKeepsAbsolute checks that a cloned path keeps its kind.
func TestPathCloneKeepsAbsolute(t *testing.T) {
	if p := NewFSPath([]string{"etc"}, true).Clone(); !p.GetAbsolute() {
		t.Fatal("clone of an absolute path is relative")
	}
}
