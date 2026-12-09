package os_container

import (
	"github.com/go-git/go-billy/v6/memfs"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_overlay "github.com/s4wave/spacewave/db/unixfs/overlay"
)

// NewWritableRootCursor wraps lower in a copy-on-write OverlayFSCursor backed
// by upper, avoiding any host temporary-directory copy of the base tree. When
// upper is nil, an in-memory writable cursor is allocated.
func NewWritableRootCursor(lower, upper unixfs.FSCursor) (unixfs.FSCursor, unixfs.FSCursor, error) {
	// Require a lower root cursor before constructing the overlay.
	if lower == nil {
		return nil, nil, errors.New("container: lower root cursor is required")
	}

	// Allocate an in-memory upper layer when no durable Hydra upper cursor is
	// supplied.
	if upper == nil {
		upper = unixfs_billy.NewBillyFSCursor(memfs.New(), "")
	}

	// Compose the copy-on-write overlay cursor over lower and upper.
	return unixfs_overlay.NewOverlayFSCursor(lower, upper), upper, nil
}
