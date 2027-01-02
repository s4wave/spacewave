package unixfs_s4fs

import (
	"testing"

	"github.com/pkg/errors"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// TestCrossFsRenameCode checks that the kernel is told to copy instead.
func TestCrossFsRenameCode(t *testing.T) {
	if got := mapError(errors.Wrap(unixfs_errors.ErrCrossFsRename, "rename")); got != ErrXDEV {
		t.Fatalf("code = %d, want ErrXDEV", got)
	}
}
