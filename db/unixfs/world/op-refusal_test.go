package unixfs_world

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/s4wave/spacewave/db/world"
)

// TestFsRefusalTypesTreeDecisions pins that fsRefusal types what the tree
// decides from its nodes, including a stored name the tree cannot hold, and
// leaves read failures untyped.
func TestFsRefusalTypesTreeDecisions(t *testing.T) {
	// Every tree decision, wrapped as the tree wraps it, is a refusal.
	decisions := []error{
		unixfs_errors.ErrNotDirectory,
		unixfs_block.ErrDirectoryNameEmpty,
		unixfs_block.ErrDirectoryNameInvalidUTF8,
		unixfs_block.ErrDirectoryNameInvalidReserved,
		unixfs_block.ValidateDirentName("a/b"),
	}
	for _, cause := range decisions {
		err := fsRefusal(cause)
		if !world.IsOpRefusedError(err) || !errors.Is(err, cause) {
			t.Fatalf("fsRefusal(%v) = %v, want typed refusal wrapping it", cause, err)
		}
	}

	// A read failure, a cancellation and an OS error are not refusals.
	for _, failure := range []error{block.ErrNotFound, context.Canceled, fs.ErrNotExist, errors.New("read failed")} {
		if err := fsRefusal(failure); world.IsOpRefusedError(err) || !errors.Is(err, failure) {
			t.Fatalf("fsRefusal(%v) = %v, want the failure untyped", failure, err)
		}
	}
}
