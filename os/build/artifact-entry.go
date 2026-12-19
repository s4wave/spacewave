package os_build

import "io/fs"

// ArtifactEntry describes one readable file or symlink inside a verified
// UnixFS output tree.
type ArtifactEntry struct {
	// Path is the relative slash-separated path inside the tree.
	Path string
	// Size is the file length in bytes (zero for symlinks).
	Size int64
	// Mode is the recorded POSIX file mode.
	Mode fs.FileMode
	// SHA256 is the hex-encoded SHA-256 content digest for regular files.
	SHA256 string
	// SymlinkTarget holds the link target when Mode includes fs.ModeSymlink.
	SymlinkTarget string
}
