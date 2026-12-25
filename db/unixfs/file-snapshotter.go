package unixfs

import (
	"context"
	"io"
)

// FileSnapshotter opens the content a file holds now.
type FileSnapshotter interface {
	// OpenFileSnapshot returns a reader over the file's current content. Later
	// writes to the file do not change what the reader returns. Reads fail with
	// ErrReleased once the filesystem is released, and end with ctx. The caller
	// closes the reader. The reader is not safe for concurrent use.
	OpenFileSnapshot(ctx context.Context) (io.ReadSeekCloser, error)
}
