package os_image_merge

import "github.com/s4wave/spacewave/db/unixfs"

// NamedTree pairs a package or layer name with its read-only UnixFS cursor.
type NamedTree struct {
	// Name identifies the package or layer supplying Cursor.
	Name string
	// Cursor is the read-only UnixFS root cursor for this package tree.
	Cursor unixfs.FSCursor
}
