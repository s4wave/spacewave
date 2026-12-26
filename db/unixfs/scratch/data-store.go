//go:build !js

package unixfs_scratch

import (
	"os"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/osfs"
)

// newDataStore creates a private directory for file contents. The returned
// function removes it.
func newDataStore() (billy.Filesystem, func(), error) {
	dir, err := os.MkdirTemp("", "spacewave-scratch-*")
	if err != nil {
		return nil, nil, wrapStorageError(err)
	}
	return osfs.New(dir), func() { _ = os.RemoveAll(dir) }, nil
}
