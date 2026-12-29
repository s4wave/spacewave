package folder

import unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"

// FolderLinkOptions configures optional capture behavior for FolderLink.
type FolderLinkOptions struct {
	// TwoWay also applies the changes others make to the Drive to the folder.
	TwoWay bool
	// IncludeSymlinks records symbolic links as UnixFS SYMLINK entries without
	// following their targets. Not supported with TwoWay.
	IncludeSymlinks bool
	// IncludeXattrs records non-ephemeral extended attributes on captured
	// files, directories, and symlinks, using ctime in the SegmentIndex to
	// skip listxattr and getxattr syscalls on unchanged entries.
	IncludeXattrs bool
	// HonorBackupExclude skips files, directories, and symlinks carrying
	// com.apple.metadata:com_apple_backup_excludeItem.
	HonorBackupExclude bool
	// Background marks World reads and commits under block.WithBackground.
	Background bool
	// ReadXattrs optionally overrides extended attribute reading for tests or
	// custom adapters. Nil reads from the local filesystem.
	ReadXattrs func(path string) ([]*unixfs_block.FSXattr, bool, error)
}
