package os_container

import (
	"os"
	"path"
	"strings"

	"github.com/go-git/go-billy/v6/memfs"
	billy_util "github.com/go-git/go-billy/v6/util"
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

// readOnlyTree returns the tree to serve for the read-only UnixFS mount m, which
// has a mountpoint for each of the mounts later that goes below it. A read-only
// tree cannot gain one when that mount is made, and the workload cannot make a
// mount read-only itself.
//
// The mountpoints are in memory, so m.Cursor does not change. The caller still
// owns m.Cursor and need not release the result, which holds nothing else.
func readOnlyTree(m *MountSpec, later []MountSpec) (unixfs.FSCursor, error) {
	// Collect the mountpoints below m.
	upper := memfs.New()
	target := path.Clean(m.Target)
	var found bool
	for i := range later {
		rel, ok := strings.CutPrefix(path.Clean(later[i].Target), target+"/")
		if !ok {
			continue
		}
		found = true

		// Match a host file with a file, and everything else with a directory.
		if later[i].Cursor == nil && !later[i].Tmpfs {
			info, err := os.Stat(later[i].Source)
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				if err := billy_util.WriteFile(upper, rel, nil, 0o644); err != nil {
					return nil, err
				}
				continue
			}
		}
		if err := upper.MkdirAll(rel, 0o755); err != nil {
			return nil, err
		}
	}

	// Lay them over the tree.
	if !found {
		return m.Cursor, nil
	}
	tree, _, err := NewWritableRootCursor(m.Cursor, unixfs_billy.NewBillyFSCursor(upper, ""))
	return tree, err
}
