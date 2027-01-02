package kernel

import "time"

// VNode is a file, directory, symlink or device in the VFS. A host-backed
// node mirrors the file at hostPath in the root filesystem, which holds its
// content. A host-backed directory loads its entries on demand.
type VNode struct {
	// ino is the inode number.
	ino uint64
	// mode holds the file type and permission bits.
	mode  uint32
	nlink uint32
	// rdev is the device number of a device node.
	rdev uint64
	size int64
	// data is an in-memory regular file's content.
	data []byte
	// children holds a directory's entries by name.
	children map[string]*VNode
	// xattrs holds the extended attributes by full name.
	xattrs map[string][]byte
	parent *VNode
	// symlink is a symlink's target.
	symlink string
	// socket is the listening socket bound to a socket node, or nil.
	socket *unixSocket
	// tty is the terminal of /dev/console or a /dev/pts node, or nil.
	tty *tty
	// hostPath is the root filesystem path of a host-backed node, or empty.
	hostPath string
	// links holds the names of a host-backed node that has more than one,
	// oldest first, or nil. The root filesystem holds the file only under the
	// first. The others are in the tree alone.
	links []dirEntry
	// hostLocal is set once the root filesystem holds what the kernel reads
	// of this host-backed file locally: a file the kernel has written,
	// resized or changed the attributes of, which sits in the writable
	// layer. It is a hint: a node that lacks it only warms again.
	hostLocal bool
	// listed is set on a host-backed directory once the tree holds every
	// entry of its root filesystem listing. Over a private root filesystem
	// the tree then answers every lookup in it.
	listed bool
	// gen generates a synthesized file's content, which each open takes a
	// snapshot of.
	gen func() []byte
	// list updates a synthesized directory's entries before each use.
	list  func(dir *VNode)
	atime time.Time
	mtime time.Time
	ctime time.Time
	// seals holds the file seals of an in-memory regular file.
	seals uint32
}

// dirEntry is a name in a directory.
type dirEntry struct {
	// dir is the directory.
	dir *VNode
	// name is the entry's name in dir.
	name string
}

// setSymlink points a symlink at target.
func (node *VNode) setSymlink(target string) {
	node.symlink = target
	node.size = int64(len(target))
}
