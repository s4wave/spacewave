package plan9fs

import (
	"testing"

	"github.com/pkg/errors"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// TestCrossFsRenameErrno checks that the guest is told to copy instead.
func TestCrossFsRenameErrno(t *testing.T) {
	if got := toErrno(errors.Wrap(unixfs_errors.ErrCrossFsRename, "rename")); got != EXDEV {
		t.Fatalf("errno = %d, want EXDEV", got)
	}
}
