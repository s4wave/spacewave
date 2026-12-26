// Package unixfs_scratch is a temporary filesystem that behaves the same on
// every device.
package unixfs_scratch

import (
	"cmp"
	"io/fs"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-billy/v6/helper/chroot"
	"github.com/go-git/go-billy/v6/util"
	"github.com/pkg/errors"
)

// FS is a temporary filesystem for work whose result must be the same on every
// device, such as a Git checkout that each member of a Space replays.
//
// It holds names, types, permissions, times and link targets itself, and gives
// only the contents of files to the device. The device's umask, clock, case
// rules and support for links or executable files therefore change nothing. A
// written file takes the fixed time that New got. Paths are always split on
// forward slashes, so a backslash is an ordinary character on every device.
//
// A symbolic link leads nowhere: it can be listed, read and removed, but nothing
// opens or passes through it, except below a Chroot. A link that someone else
// chose can never reach a file of the device.
//
// Its methods are safe for concurrent use. Call Release when done.
type FS struct {
	// now is the time of every write.
	now time.Time
	// data stores the contents of files under opaque names.
	data billy.Filesystem
	// releaseData removes data.
	releaseData func()

	// mtx guards the fields below and every node.
	mtx sync.Mutex
	// root is the root directory.
	root *node
	// nextData numbers the files in data.
	nextData uint64
}

// node is a directory, file or symbolic link.
type node struct {
	// mode is the type and permissions.
	mode fs.FileMode
	// modTime is the modification time.
	modTime time.Time
	// entries are the children of a directory by name.
	entries map[string]*node
	// data is the name of a file's contents.
	data string
	// target is the target of a symbolic link, exactly as it was given.
	target string
}

// New constructs an empty FS whose writes all happen at the time now.
func New(now time.Time) (*FS, error) {
	data, releaseData, err := newDataStore()
	if err != nil {
		return nil, err
	}
	return newWithDataStore(now, data, releaseData), nil
}

func newWithDataStore(now time.Time, data billy.Filesystem, releaseData func()) *FS {
	if releaseData == nil {
		releaseData = func() {}
	}
	return &FS{
		now:         now,
		data:        data,
		releaseData: releaseData,
		root:        &node{mode: fs.ModeDir | 0o755, modTime: now, entries: make(map[string]*node)},
	}
}

// Release removes the contents of all files.
func (f *FS) Release() {
	f.releaseData()
}

// split returns the POSIX components of a path below the root.
func split(name string) []string {
	name = path.Clean("/" + name)
	if name == "/" {
		return nil
	}
	return strings.Split(name[1:], "/")
}

// pathError returns err for an operation on a path.
func pathError(op, name string, err error) error {
	return &fs.PathError{Op: op, Path: name, Err: err}
}

// find returns the node at the path, or nil. The caller holds mtx.
func (f *FS) find(parts []string) *node {
	n := f.root
	for _, part := range parts {
		if n = n.entries[part]; n == nil {
			return nil
		}
	}
	return n
}

// mkdirAll returns the directory at the path and creates what is missing of it.
// It returns nil if something else is in the way. The caller holds mtx.
func (f *FS) mkdirAll(parts []string, perm fs.FileMode) *node {
	n := f.root
	for _, part := range parts {
		child := n.entries[part]
		if child == nil {
			child = &node{mode: fs.ModeDir | perm.Perm(), modTime: f.now, entries: make(map[string]*node)}
			n.entries[part] = child
		}
		if !child.mode.IsDir() {
			return nil
		}
		n = child
	}
	return n
}

// info describes the node, which has the given name. The caller holds mtx.
func (f *FS) info(name string, n *node) (fs.FileInfo, error) {
	info := &fileInfo{name: name, mode: n.mode, modTime: n.modTime}
	switch n.mode.Type() {
	case 0:
		data, err := f.data.Stat(n.data)
		if err != nil {
			return nil, wrapStorageError(err)
		}
		info.size = data.Size()
	case fs.ModeSymlink:
		info.size = int64(len(n.target))
	}
	return info, nil
}

// Create creates or empties a file.
func (f *FS) Create(name string) (billy.File, error) {
	return f.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o666)
}

// Open opens a file for reading.
func (f *FS) Open(name string) (billy.File, error) {
	return f.OpenFile(name, os.O_RDONLY, 0)
}

// OpenFile opens a file. It creates a missing file with exactly the permissions
// perm, and its missing parent directories, if flag has os.O_CREATE.
func (f *FS) OpenFile(name string, flag int, perm fs.FileMode) (billy.File, error) {
	// Hold the tree while finding or adding the file.
	f.mtx.Lock()
	defer f.mtx.Unlock()

	// Find the file, or decide to create it.
	parts := split(name)
	n := f.find(parts)
	create := flag&os.O_CREATE != 0
	switch {
	case n == nil && !create, n != nil && n.mode.Type() == fs.ModeSymlink && !create:
		return nil, pathError("open", name, fs.ErrNotExist)
	case n != nil && (n.mode.Type() != 0 || create && flag&os.O_EXCL != 0):
		return nil, pathError("open", name, fs.ErrExist)
	}

	// Add a file with no contents.
	if n == nil {
		dir := f.mkdirAll(parts[:len(parts)-1], 0o755)
		if dir == nil {
			return nil, pathError("open", name, errNotDirectory)
		}
		f.nextData++
		n = &node{mode: perm.Perm(), modTime: f.now, data: strconv.FormatUint(f.nextData, 10)}
		dir.entries[parts[len(parts)-1]] = n
	}

	// Open its contents, which this device may always read and write.
	data, err := f.data.OpenFile(n.data, flag&^os.O_EXCL, 0o600)
	if err != nil {
		return nil, pathError("open", name, wrapStorageError(err))
	}
	if flag&os.O_TRUNC != 0 {
		n.modTime = f.now
	}
	return &file{File: data, fs: f, node: n, name: name}, nil
}

// Stat describes the entry at the path. A symbolic link leads nowhere.
func (f *FS) Stat(name string) (fs.FileInfo, error) {
	info, err := f.Lstat(name)
	if err == nil && info.Mode().Type() == fs.ModeSymlink {
		return nil, pathError("stat", name, fs.ErrNotExist)
	}
	return info, err
}

// Lstat describes the entry at the path, which may be a symbolic link.
func (f *FS) Lstat(name string) (fs.FileInfo, error) {
	// Describe the entry under the lock.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	n := f.find(split(name))
	if n == nil {
		return nil, pathError("lstat", name, fs.ErrNotExist)
	}
	return f.info(path.Base(name), n)
}

// Rename moves an entry and replaces a file or link at the new path.
func (f *FS) Rename(from, to string) error {
	// Hold the tree for the whole move.
	f.mtx.Lock()
	defer f.mtx.Unlock()

	// Find the entry and the directory it moves to.
	src, dst := split(from), split(to)
	n := f.find(src)
	if n == nil {
		return pathError("rename", from, fs.ErrNotExist)
	}
	if len(src) == 0 || len(dst) == 0 {
		return billy.ErrBaseDirCannotBeRenamed
	}
	if len(dst) > len(src) && slices.Equal(src, dst[:len(src)]) {
		return pathError("rename", to, fs.ErrInvalid)
	}
	dir := f.mkdirAll(dst[:len(dst)-1], 0o755)
	if dir == nil {
		return pathError("rename", to, errNotDirectory)
	}

	// Move it, unless that would drop the contents of a directory.
	name := dst[len(dst)-1]
	if old := dir.entries[name]; old != nil && old != n && len(old.entries) != 0 {
		return pathError("rename", to, errNotEmpty)
	}
	delete(f.find(src[:len(src)-1]).entries, src[len(src)-1])
	dir.entries[name] = n
	return nil
}

// Remove removes a file, a link or an empty directory.
func (f *FS) Remove(name string) error {
	// Hold the tree for the whole removal.
	f.mtx.Lock()
	defer f.mtx.Unlock()

	// Refuse an entry that is missing, the root, or a directory with entries.
	parts := split(name)
	n := f.find(parts)
	switch {
	case n == nil:
		return pathError("remove", name, fs.ErrNotExist)
	case len(parts) == 0:
		return billy.ErrBaseDirCannotBeRemoved
	case len(n.entries) != 0:
		return pathError("remove", name, errNotEmpty)
	}

	// Remove it. Release removes its contents, which may still be open.
	delete(f.find(parts[:len(parts)-1]).entries, parts[len(parts)-1])
	return nil
}

// Join joins the elements to a path.
func (f *FS) Join(elem ...string) string {
	return path.Join(elem...)
}

// TempFile creates a file with an unused name.
func (f *FS) TempFile(dir, prefix string) (billy.File, error) {
	return util.TempFile(f, dir, prefix)
}

// ReadDir lists a directory in the order of the names.
func (f *FS) ReadDir(name string) ([]fs.DirEntry, error) {
	// Hold the tree while listing the directory.
	f.mtx.Lock()
	defer f.mtx.Unlock()

	// Find the directory.
	n := f.find(split(name))
	switch {
	case n == nil:
		return nil, pathError("readdir", name, fs.ErrNotExist)
	case !n.mode.IsDir():
		return nil, pathError("readdir", name, errNotDirectory)
	}

	// Describe each entry.
	entries := make([]fs.DirEntry, 0, len(n.entries))
	for childName, child := range n.entries {
		info, err := f.info(childName, child)
		if err != nil {
			return nil, err
		}
		entries = append(entries, fs.FileInfoToDirEntry(info))
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	return entries, nil
}

// MkdirAll creates a directory and its missing parents with exactly the
// permissions perm.
func (f *FS) MkdirAll(name string, perm fs.FileMode) error {
	// Create what is missing under the lock.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.mkdirAll(split(name), perm) == nil {
		return pathError("mkdir", name, errNotDirectory)
	}
	return nil
}

// Symlink creates a link and its missing parent directories. It keeps every byte
// of the target.
func (f *FS) Symlink(target, link string) error {
	// Hold the tree while adding the link.
	f.mtx.Lock()
	defer f.mtx.Unlock()

	// Refuse to replace an entry.
	parts := split(link)
	if f.find(parts) != nil {
		return pathError("symlink", link, fs.ErrExist)
	}
	dir := f.mkdirAll(parts[:len(parts)-1], 0o755)
	if dir == nil {
		return pathError("symlink", link, errNotDirectory)
	}

	// Add the link, which has no permissions of its own.
	dir.entries[parts[len(parts)-1]] = &node{mode: fs.ModeSymlink, modTime: f.now, target: target}
	return nil
}

// Readlink returns the target of a link.
func (f *FS) Readlink(link string) (string, error) {
	// Read the target under the lock.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	n := f.find(split(link))
	switch {
	case n == nil:
		return "", pathError("readlink", link, fs.ErrNotExist)
	case n.mode.Type() != fs.ModeSymlink:
		return "", pathError("readlink", link, fs.ErrInvalid)
	}
	return n.target, nil
}

// Chtimes sets the modification time of an entry.
func (f *FS) Chtimes(name string, _, mtime time.Time) error {
	// Set the time under the lock.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	n := f.find(split(name))
	if n == nil {
		return pathError("chtimes", name, fs.ErrNotExist)
	}
	n.modTime = mtime
	return nil
}

// Chroot returns the filesystem below a directory. That one follows links, which
// still cannot lead out of f.
func (f *FS) Chroot(name string) (billy.Filesystem, error) {
	return chroot.New(f, name), nil
}

// Root returns the path of the root.
func (f *FS) Root() string {
	return "/"
}

var (
	// errNotDirectory reports a file or link where a directory has to be.
	errNotDirectory = errors.New("not a directory")
	// errNotEmpty reports a directory that still has entries.
	errNotEmpty = errors.New("directory not empty")
)

// _ is a type assertion
var _ billy.Filesystem = (*FS)(nil)
