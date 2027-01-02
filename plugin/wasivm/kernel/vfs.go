package kernel

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/util"
)

// VFS is the kernel's filesystem: an in-memory tree over an optional root
// filesystem. A lookup that misses the tree loads the node from the same path
// in the root filesystem, so in-memory nodes overlay it.
type VFS struct {
	root *VNode
	// nextIno is the inode number of the next node.
	nextIno uint64
	// host is the root filesystem, or nil for a tree held only in memory.
	host billy.Filesystem
	// private is set when only the kernel changes host, as
	// Config.RootFSPrivate states: the tree then answers a name a listed
	// directory lacks, and a host file's size and times, without a host call.
	private bool
	// nameGen counts the names the kernel removed from directories. A
	// listing read without the kernel lock is installed only if it is
	// unchanged, since the listing may hold a name removed meanwhile.
	nameGen uint64
}

// newVFS creates a VFS with an empty root directory.
func newVFS() *VFS {
	// Create the root directory as the first node.
	v := &VFS{nextIno: 1}
	v.root = v.newDir(0o755)
	return v
}

// allocIno returns a fresh inode number.
func (v *VFS) allocIno() uint64 {
	ino := v.nextIno
	v.nextIno++
	return ino
}

// newNode creates a detached node of mode with a fresh inode number.
func (v *VFS) newNode(mode uint32) *VNode {
	now := time.Now()
	return &VNode{ino: v.allocIno(), mode: mode, nlink: 1, atime: now, mtime: now, ctime: now, seals: sealSeal}
}

// newDir creates a detached empty directory.
func (v *VFS) newDir(perm uint32) *VNode {
	node := v.newNode(sIFDIR | perm)
	node.nlink = 2
	node.children = make(map[string]*VNode)
	return node
}

// link enters node in directory parent as name.
func link(parent *VNode, name string, node *VNode) {
	node.parent = parent
	parent.children[name] = node
}

// mkNode creates a node of mode under parent. rdev is the device number of a
// device node.
func (v *VFS) mkNode(parent *VNode, name string, mode uint32, rdev uint64) *VNode {
	node := v.newNode(mode)
	node.rdev = rdev
	link(parent, name, node)
	return node
}

// mkDir creates a directory under parent.
func (v *VFS) mkDir(parent *VNode, name string) *VNode {
	// Link an empty directory, whose ".." entry adds a link to parent.
	node := v.newDir(0o755)
	link(parent, name, node)
	parent.nlink++
	return node
}

// mkGenFile creates a read-only file under parent whose content gen
// generates at each open.
func (v *VFS) mkGenFile(parent *VNode, name string, gen func() []byte) *VNode {
	node := v.mkNode(parent, name, sIFREG|0o444, 0)
	node.gen = gen
	return node
}

// mkFile creates a regular file under parent holding a copy of content.
func (v *VFS) mkFile(parent *VNode, name string, content []byte, perm uint32) *VNode {
	node := v.mkNode(parent, name, sIFREG|perm&0o7777, 0)
	node.data = bytes.Clone(content)
	node.size = int64(len(content))
	return node
}

// Device numbers of the character devices in /dev, the major number in the
// high byte and the minor in the low.
const (
	devNull    = 1<<8 | 3
	devZero    = 1<<8 | 5
	devURandom = 1<<8 | 9
	devTTY     = 5 << 8
	devConsole = 5<<8 | 1
)

// mkCharDev creates a character device under parent with device number rdev.
func (v *VFS) mkCharDev(parent *VNode, name string, rdev uint64) *VNode {
	return v.mkNode(parent, name, sIFCHR|0o666, rdev)
}

// mkSymlink creates a symbolic link under parent pointing to target.
func (v *VFS) mkSymlink(parent *VNode, name, target string) *VNode {
	node := v.mkNode(parent, name, sIFLNK|0o777, 0)
	node.setSymlink(target)
	return node
}

// vnodeFromHost creates a node for a root filesystem path without following
// a final symlink. It returns nil when the path does not exist.
func (v *VFS) vnodeFromHost(hostPath string) *VNode {
	info, err := v.host.Lstat(hostPath)
	if err != nil {
		return nil
	}
	return v.vnodeFromInfo(hostPath, info)
}

// vnodeFromInfo creates a node for the root filesystem path hostPath from its
// Lstat info, reading a symlink's target.
func (v *VFS) vnodeFromInfo(hostPath string, info os.FileInfo) *VNode {
	entry := hostEntry{info: info}
	if info.Mode()&os.ModeSymlink != 0 {
		entry.target, _ = v.host.Readlink(hostPath)
	}
	return v.vnodeFromEntry(hostPath, entry)
}

// vnodeFromEntry creates a node for the root filesystem path hostPath from a
// listing's entry.
func (v *VFS) vnodeFromEntry(hostPath string, entry hostEntry) *VNode {
	// Create the node with the path's type, size and times.
	info := entry.info
	mode := uint32(info.Mode().Perm())
	switch {
	case info.IsDir():
		mode |= sIFDIR
	case info.Mode()&os.ModeSymlink != 0:
		mode |= sIFLNK
	default:
		mode |= sIFREG
	}
	node := v.newNode(mode)
	node.size = info.Size()
	node.hostPath = hostPath
	node.atime, node.mtime, node.ctime = info.ModTime(), info.ModTime(), info.ModTime()

	// Add what its type needs.
	switch mode & sIFMT {
	case sIFDIR:
		node.children = make(map[string]*VNode)
		node.nlink = 2
	case sIFLNK:
		node.setSymlink(entry.target)
	}
	return node
}

// refreshHost updates a host-backed node's size and modification time from
// the root filesystem. With a private root filesystem the node is current,
// since the kernel records its own writes in it.
func (v *VFS) refreshHost(node *VNode) {
	if node.hostPath == "" || v.private {
		return
	}
	if info, err := v.host.Lstat(node.hostPath); err == nil {
		node.size = info.Size()
		node.mtime = info.ModTime()
	}
}

// refreshDirChildren updates a synthesized directory's entries, or loads the
// missing entries of a host-backed directory while preserving in-memory
// overlays. A listed directory over a private root filesystem has them all.
func (v *VFS) refreshDirChildren(node *VNode) {
	switch {
	case node == nil || node.mode&sIFMT != sIFDIR:
	case node.list != nil:
		node.list(node)
	case node.hostPath != "" && (!v.private || !node.listed):
		v.loadHostChildren(node, node.hostPath)
	}
}

// hostEntry is an entry of a root filesystem directory listing: its name,
// its info, and its target when it is a symlink.
type hostEntry struct {
	name   string
	info   os.FileInfo
	target string
}

// readHostDir lists the root filesystem directory at hostPath with each
// entry's info and a symlink's target. It touches no kernel state, so it may
// run without the kernel lock. It reports whether hostPath is a directory it
// listed.
func readHostDir(host billy.Filesystem, hostPath string) ([]hostEntry, bool) {
	// List the directory, then read each entry as a node needs it.
	entries, err := host.ReadDir(hostPath)
	if err != nil {
		return nil, false
	}
	out := make([]hostEntry, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		e := hostEntry{name: entry.Name(), info: info}
		if info.Mode()&os.ModeSymlink != 0 {
			e.target, _ = host.Readlink(hostChildPath(hostPath, entry.Name()))
		}
		out = append(out, e)
	}
	return out, true
}

// loadHostChildren adds the entries of the root filesystem directory at
// hostPath to node, keeping children node already has.
func (v *VFS) loadHostChildren(node *VNode, hostPath string) {
	if entries, ok := readHostDir(v.host, hostPath); ok {
		v.installHostChildren(node, hostPath, entries)
	}
}

// installHostChildren adds the entries of a listing of the root filesystem
// directory at hostPath to node, keeping children node already has, and
// marks node listed. The listing must hold no name the kernel removed since
// it was read.
func (v *VFS) installHostChildren(node *VNode, hostPath string, entries []hostEntry) {
	// Add the entries the tree lacks.
	if node.children == nil {
		node.children = make(map[string]*VNode)
	}
	for _, entry := range entries {
		name := entry.name
		if node.children[name] != nil {
			continue
		}
		child := v.vnodeFromEntry(hostChildPath(hostPath, name), entry)
		child.parent = node
		node.children[name] = child
	}
	node.listed = true
}

// hostDirPath returns the root filesystem path that holds the new entries of
// directory dir, or "" when dir is in memory.
func (v *VFS) hostDirPath(dir *VNode) string {
	if dir == v.root && v.host != nil {
		return "/"
	}
	return dir.hostPath
}

// dropHostName takes the host-backed node's name in directory dir off the
// root filesystem. The file goes with its only name. A file with more names
// moves to the next one when it loses the name the root filesystem holds.
func (v *VFS) dropHostName(node *VNode, dir *VNode, name string) error {
	// Remove a file with one name.
	if node.links == nil {
		return v.host.Remove(node.hostPath)
	}

	// Move the file to its next name.
	at := slices.Index(node.links, dirEntry{dir: dir, name: name})
	if at == 0 {
		next := node.links[1]
		hostPath := hostChildPath(v.hostDirPath(next.dir), next.name)
		if err := v.host.Rename(node.hostPath, hostPath); err != nil {
			return err
		}
		node.hostPath, node.parent = hostPath, next.dir
		node.hostLocal = node.mode&sIFMT == sIFREG
	}

	// Forget the name. The parent alone then records the directory of a file
	// with one name left.
	if at >= 0 {
		node.links = slices.Delete(node.links, at, at+1)
	}
	if len(node.links) == 1 {
		node.parent = node.links[0].dir
		node.links = nil
	}
	return nil
}

// moveHostPath records that the root filesystem holds node at hostPath, and
// the loaded entries of a directory below it.
func (v *VFS) moveHostPath(node *VNode, hostPath string) {
	for name, child := range node.children {
		if child.hostPath != "" && child.hostPath == hostChildPath(node.hostPath, name) {
			v.moveHostPath(child, hostChildPath(hostPath, name))
		}
	}
	node.hostPath = hostPath
}

// unlinkChild removes the entry name from directory dir.
func (v *VFS) unlinkChild(dir *VNode, name string) {
	delete(dir.children, name)
	v.nameGen++
}

// readFile returns a copy of a whole file, read from the root filesystem
// when the file is host-backed. A root filesystem read releases the kernel
// lock for a host call of a process in ctx, as readNodeBytes does.
func (v *VFS) readFile(ctx context.Context, node *VNode) ([]byte, error) {
	// Copy an in-memory file, or read the root filesystem unlocked.
	if node.hostPath == "" {
		return bytes.Clone(node.data), nil
	}
	var data []byte
	var err error
	host, hostPath := v.host, node.hostPath
	blocking(ctx, func() { data, err = util.ReadFile(host, hostPath) })
	return data, err
}

// hostFileComparePool holds the buffers hostFileEquals streams files through.
var hostFileComparePool = sync.Pool{New: func() any { return new([32 << 10]byte) }}

// hostFileEquals reports whether the root filesystem file at hostPath holds
// exactly want. It touches no kernel state, so it runs without the kernel
// lock. It streams the file through a pooled 32 KiB buffer, so it
// allocates nothing per call, and stops at the first differing chunk. The
// answer holds for the bytes read; a write racing the read may land on
// either side of it, as with a read of the whole file.
func (v *VFS) hostFileEquals(hostPath string, want []byte) (bool, error) {
	// Open the file and borrow a buffer.
	f, err := v.host.Open(hostPath)
	if err != nil {
		return false, err
	}
	defer f.Close()
	buf := hostFileComparePool.Get().(*[32 << 10]byte)
	defer hostFileComparePool.Put(buf)

	// Compare chunk by chunk until EOF or the first difference.
	off := 0
	for {
		n, err := f.Read(buf[:])
		if n > len(want)-off || !bytes.Equal(buf[:n], want[off:off+n]) {
			return false, nil
		}
		off += n
		if err == io.EOF {
			return off == len(want), nil
		}
		if err != nil {
			return false, err
		}
	}
}

// truncateHost resizes a root filesystem file.
func (v *VFS) truncateHost(hostPath string, size int64) error {
	// Open the file, resize it and report the first error.
	f, err := v.host.OpenFile(hostPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// chtimesHost sets a root filesystem file's times. A root filesystem
// without times support keeps them only in the VNode.
func (v *VFS) chtimesHost(hostPath string, atime, mtime time.Time) error {
	ch, ok := v.host.(billy.Change)
	if !ok {
		return nil
	}
	return ch.Chtimes(hostPath, atime, mtime)
}

// chmodHost sets the permission bits of a root filesystem file, which
// vnodeFromHost reads back. A root filesystem that cannot change modes keeps
// them.
func (v *VFS) chmodHost(hostPath string, mode uint32) error {
	ch, ok := v.host.(billy.Change)
	if !ok {
		return nil
	}
	return ch.Chmod(hostPath, os.FileMode(mode&0o777))
}

// hostChildPath joins a root filesystem directory path and an entry name.
func hostChildPath(dir, name string) string {
	if dir == "/" {
		return "/" + name
	}
	return dir + "/" + name
}

// lookup returns the node at an absolute path, following symlinks, or nil.
func (v *VFS) lookup(path string) *VNode {
	return v.lookupDepth(path, 0)
}

// maxSymlinkDepth is how many symlinks a lookup follows before it fails, as
// Linux fails with ELOOP.
const maxSymlinkDepth = 40

// lookupDepth returns the node at path after following depth symlinks, or
// nil.
func (v *VFS) lookupDepth(path string, depth int) *VNode {
	// Walk the components from the root.
	if depth > maxSymlinkDepth {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	cur := v.root
	for i, name := range parts {
		switch name {
		case "", ".":
			continue
		case "..":
			cur = cmp.Or(cur.parent, cur)
			continue
		}
		child := v.child(cur, name)
		if child == nil {
			return nil
		}

		// Continue from a symlink's target with the rest of the path.
		if child.mode&sIFMT == sIFLNK {
			target := child.symlink
			if !strings.HasPrefix(target, "/") {
				target = v.nodePath(cur) + "/" + target
			}
			rest := append([]string{target}, parts[i+1:]...)
			return v.lookupDepth(cleanPath(strings.Join(rest, "/")), depth+1)
		}
		cur = child
	}
	return cur
}

// lookupNoFollow returns the node at an absolute path, or nil. A symlink at
// the end of the path is the node itself.
func (v *VFS) lookupNoFollow(path string) *VNode {
	// Follow the parent's path, then take the last entry as it is.
	if path == "" || path == "/" {
		return v.root
	}
	dir, name := splitPath(path)
	parent := v.lookup(dir)
	if parent == nil {
		return nil
	}
	return v.child(parent, name)
}

// child returns the entry name of directory dir, loading it from the root
// filesystem when the tree lacks it, or nil.
func (v *VFS) child(dir *VNode, name string) *VNode {
	// Use the tree's entry, updating a synthesized directory first. A
	// listed directory over a private root filesystem holds every entry.
	if dir.list != nil {
		dir.list(dir)
	}
	if child := dir.children[name]; child != nil || v.host == nil || dir.list != nil || (v.private && dir.listed) {
		return child
	}

	// Load the entry from the root filesystem.
	child := v.vnodeFromHost(hostChildPath(v.nodePath(dir), name))
	if child == nil {
		return nil
	}
	if dir.children == nil {
		dir.children = make(map[string]*VNode)
	}
	child.parent = dir
	dir.children[name] = child
	return child
}

// nodePath returns the absolute path of node by walking its parents.
func (v *VFS) nodePath(node *VNode) string {
	// Find each node's name in its parent, from node up to the root.
	var names []string
	for cur := node; cur != v.root && cur.parent != nil; cur = cur.parent {
		names = append(names, nameIn(cur.parent, cur))
	}

	// Join them from the root down.
	slices.Reverse(names)
	return "/" + strings.Join(names, "/")
}

// nameIn returns the name of node in directory dir, or "" when dir does not
// hold it.
func nameIn(dir, node *VNode) string {
	for name, child := range dir.children {
		if child == node {
			return name
		}
	}
	return ""
}

// mkDirAll creates the in-memory directories along an absolute path and
// returns the last directory.
func (v *VFS) mkDirAll(path string) *VNode {
	cur := v.root
	for name := range strings.SplitSeq(path, "/") {
		switch {
		case name == "" || name == ".":
		case cur.children[name] != nil:
			cur = cur.children[name]
		default:
			cur = v.mkDir(cur, name)
		}
	}
	return cur
}

// addFile creates an in-memory file at an absolute path, creating its parent
// directories.
func (v *VFS) addFile(path string, content []byte, perm uint32) *VNode {
	dir, name := splitPath(path)
	return v.mkFile(v.mkDirAll(dir), name, content, perm)
}

// splitPath splits an absolute path into its directory and base name.
func splitPath(p string) (string, string) {
	dir, name := path.Split(strings.TrimSuffix(p, "/"))
	if dir != "/" {
		dir = strings.TrimSuffix(dir, "/")
	}
	return cmp.Or(dir, "/"), name
}

// cleanPath returns the shortest absolute path equivalent to path, resolving
// "." and ".." lexically.
func cleanPath(p string) string {
	return path.Clean("/" + p)
}

// resolve resolves path as resolvePath does and warms the root filesystem
// directories on it, before the call's first lookup.
func (p *Process) resolve(ctx context.Context, dirfd uint32, path string) string {
	resolved := resolvePath(p.cwd, p.fds, dirfd, path)
	p.kernel.warmPath(ctx, resolved)
	return resolved
}

// resolvePath resolves path against the directory of descriptor dirfd, or
// against cwd for AT_FDCWD or an unknown descriptor.
func resolvePath(cwd string, fds map[uint32]*OpenFile, dirfd uint32, p string) string {
	if strings.HasPrefix(p, "/") {
		return cleanPath(p)
	}
	base := cwd
	if of, ok := fds[dirfd]; ok && dirfd != atFDCWD {
		base = of.path
	}
	return cleanPath(base + "/" + p)
}
