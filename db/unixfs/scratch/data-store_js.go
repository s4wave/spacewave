//go:build js

package unixfs_scratch

import (
	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/memfs"
)

// newDataStore keeps file contents in memory, since a browser has no temporary
// directory.
func newDataStore() (billy.Filesystem, func(), error) {
	return memfs.New(), func() {}, nil
}
