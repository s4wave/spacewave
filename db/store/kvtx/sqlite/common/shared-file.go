package common

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/s4wave/spacewave/db/kvtx"
)

// sharedFiles is the database files Stores in this process hold.
//
// Closing any descriptor of a file drops every POSIX fcntl lock the process
// holds on it, including the SHARED lock SQLite holds on the database file in
// WAL mode. mattn's SQLite takes such locks, and so does modernc's unless the
// process opts into OFD locks. ncruces takes OFD locks, which belong to the
// descriptor that took them. So a Store holds its file before its pool opens,
// each connection of the pool holds it from before it opens until after it
// closes, and the descriptor closes with the last hold: no close here drops a
// lock a connection still open holds, even one a caller keeps in use past the
// Store's Close. The locks are the process's, so the table is too.
var sharedFiles = newFileTable()

// fileTable is the database files held in one process by path, each with the
// one descriptor their checkpointers write it back through. Paths are joined
// through symlinks. A hard link to a file defeats this descriptor sharing, as
// does code outside this package closing a descriptor of the file.
//
// Every hold, a Store's or a connection's, is taken through acquire, which
// finds the file's entry by path, so a file has an entry in open exactly
// while it has holds: acquire adds the entry with its first hold and release
// removes it with its last. A hold taken after a file's last release, such as
// a connection a closed pool was still opening, makes a new entry rather than
// reviving the old one, and a release can only remove its own file's entry.
//
// marks is the fail-stop mark of each database file a Store holds, matched
// by the file's identity with os.SameFile rather than by its path, so a hard
// link to a file shares its mark and a new file at the path does not. A mark
// holds the file's one kvtx.FailStop, which every Store's flusher on the file
// shares, so the file's WAL flushes run one at a time and a failure of any of
// them refuses every Store's transactions, commits, checkpoints and flushes,
// waiting out those already admitted: a Store whose own flush did not fail
// would otherwise read the frames the other's flush lost as committed, and
// its own flush of the file could succeed without them. A failed mark stays
// until the process exits: while it runs, the kernel's page cache may hold
// WAL frames the drive never received, and the failed Store's pool, left
// open, keeps the WAL index that maps them. Each mark keeps a descriptor of
// its file, which a failed mark never closes, so the file's inode cannot be
// reused by a new file that would then match the mark, even when the failure
// came from the flush at open and no pool kept the file open.
type fileTable struct {
	mtx   sync.Mutex
	open  map[string]*sharedFile
	marks []*fileMark
}

// newFileTable returns an empty fileTable.
func newFileTable() *fileTable {
	return &fileTable{open: make(map[string]*sharedFile)}
}

// fileMark is the fail-stop mark of one database file, shared by the Stores
// in the process that hold it.
type fileMark struct {
	// fd is a descriptor of the file, held so its inode stays allocated while
	// the mark exists. A failed mark never closes it; a released healthy mark
	// retires it to the releasing hold's file, since closing it would drop the
	// locks the process holds on the file.
	fd *os.File
	// info identifies the file for os.SameFile, read through fd.
	info os.FileInfo
	// refs counts the holds marked with it, guarded by the table's mtx.
	refs int
	// stop is the file's fail-stop state.
	stop *kvtx.FailStop
	// syncErr is the first failure syncDatabase met, guarded by syncMtx.
	syncErr error
	syncMtx sync.Mutex
}

// syncDatabase flushes the database file and returns its first failure from
// then on. SQLite forgets a checkpoint's failed fsync: the kernel drops the
// error once told, so the retry succeeds without the lost pages. The kernel
// tells each descriptor once, so this one, open since before the Store's pool
// and synced only here, still hears of a failure SQLite's descriptors heard.
func (m *fileMark) syncDatabase() error {
	m.syncMtx.Lock()
	defer m.syncMtx.Unlock()
	if m.syncErr == nil {
		m.syncErr = syncDatabaseFile(m.fd)
	}
	return m.syncErr
}

// healthy reports whether no flush of the file or its log failed. It waits for
// a running syncDatabase, so call it only for a mark no Store still uses.
func (m *fileMark) healthy() bool {
	m.syncMtx.Lock()
	defer m.syncMtx.Unlock()
	return m.syncErr == nil && m.stop.Failed() == nil
}

// syncDatabaseFile is syncFileData, replaced by tests.
var syncDatabaseFile = syncFileData

// sharedFile is one database file Stores in this process hold.
type sharedFile struct {
	// path is the file's key in its fileTable.
	path string
	// holds counts the unreleased holds, guarded by the table's mtx.
	holds int
	// fd is the descriptor checkpointers write back through, opened on first
	// use and closed with the last hold, guarded by the table's mtx.
	fd *os.File
	// fdInfo identifies the file fd names for os.SameFile, read through fd
	// when it was opened, nil when that read failed. Guarded by the table's
	// mtx.
	fdInfo os.FileInfo
	// retired is the descriptors fd held before create or writeBack replaced
	// it with one of a new file at the path, kept open until the last hold,
	// since their close would drop the locks the process holds on the files
	// they name, and a writeBack of another goroutine may still use them.
	// Guarded by the table's mtx.
	retired []*os.File
}

// fileHold is one Store's hold on a sharedFile.
type fileHold struct {
	table *fileTable
	file  *sharedFile
	// mark is the file's fail-stop mark, set by markFile before the Store
	// that owns the hold exists and nil for a hold without one.
	mark *fileMark
	// released is set by the first release, guarded by the table's mtx.
	released bool
}

// hold holds the database file at path, nil for a path filepath.Abs rejects.
func (t *fileTable) hold(path string) *fileHold {
	// Key the file by its path with symlinks resolved, or its directory's
	// for a file not yet created.
	abs, err := filepath.Abs(path)
	if path == "" || err != nil {
		return nil
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	} else if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		abs = filepath.Join(dir, filepath.Base(abs))
	}

	// Count the hold on the file's entry.
	return t.acquire(abs)
}

// acquire takes a hold on the file keyed path, adding its entry with the
// first hold.
func (t *fileTable) acquire(path string) *fileHold {
	// Find or add the entry and count the hold.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	f := t.open[path]
	if f == nil {
		f = &sharedFile{path: path}
		t.open[path] = f
	}
	f.holds++
	return &fileHold{table: t, file: f}
}

// again takes another hold on the file at h's path, nil for a nil h. Once
// h's file has lost its last hold, the new hold is on a new entry.
func (h *fileHold) again() *fileHold {
	// Hold the path again through the table.
	if h == nil {
		return nil
	}
	return h.table.acquire(h.file.path)
}

// create creates the file h holds unless it exists, keeping the new file's
// descriptor as the one writeBack uses, which closes only with the file's
// last hold: closing a descriptor opened only to create the file would drop
// the locks the process holds on it. A descriptor of an earlier file at the
// path, renamed or removed since, is retired.
func (h *fileHold) create() error {
	// Leave an existing file to SQLite.
	h.table.mtx.Lock()
	defer h.table.mtx.Unlock()
	if _, err := os.Stat(h.file.path); err == nil {
		return nil
	}

	// Create the file, unless another process just did.
	fd, err := os.OpenFile(h.file.path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	h.file.setFD(fd)
	return nil
}

// setFD makes fd the descriptor writeBack uses, retiring the one it replaces.
// The caller holds the table's mtx.
func (f *sharedFile) setFD(fd *os.File) {
	// Retire the descriptor of an earlier file at the path.
	if f.fd != nil {
		f.retired = append(f.retired, f.fd)
	}

	// Identify the new file through its descriptor.
	f.fd, f.fdInfo = fd, nil
	if info, err := fd.Stat(); err == nil {
		f.fdInfo = info
	}
}

// writeFD returns the descriptor to write the file at path back through: the
// one held while it still names the file at path, and otherwise a descriptor
// of the file at path now, which replaces it. A file replaced since, as by
// another process that created the file at the path after this one removed or
// renamed it, leaves the held descriptor naming an unlinked inode, whose
// hint reaches nothing the file at the path holds. The replaced descriptor is
// retired, never closed, since it holds the process's locks on its file and
// another goroutine may be writing through it. It returns nil when there is
// no file at path to hint. The caller holds the table's mtx.
func (f *sharedFile) writeFD(path string) *os.File {
	// Keep the held descriptor while it names the file at path, or when the
	// path cannot be read for a reason other than a missing file.
	info, err := os.Stat(path)
	if f.fd != nil {
		if err == nil && f.fdInfo != nil && os.SameFile(f.fdInfo, info) {
			return f.fd
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return f.fd
		}
	}

	// Hint nothing when no file is at the path.
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	// Open the file at path now in place of the stale descriptor.
	fd, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	f.setFD(fd)
	return fd
}

// writeBack writes the file's dirty pages back through its descriptor,
// opening file, the name SQLite reports for it, on first use and again when
// the file at that name is no longer the one the descriptor names, as
// sharedFile.writeFD describes. The caller holds h unreleased, and a
// descriptor is closed only by the file's last release, so the descriptor
// stays open while it writes.
func (h *fileHold) writeBack(file string) {
	// Take the descriptor of the file at the path now.
	if h == nil {
		return
	}
	h.table.mtx.Lock()
	fd := h.file.writeFD(file)
	h.table.mtx.Unlock()
	if fd == nil {
		return
	}
	_ = writeBackFile(fd)
}

// markFile takes the fail-stop mark of the file h holds, which must exist,
// for h to keep until its release. The marks are few, one per file the
// process holds, so it scans them.
func (h *fileHold) markFile() error {
	// Open the file the path names now and identify it through the
	// descriptor, which reads its identity on every platform.
	fd, err := os.Open(h.file.path)
	if err != nil {
		return err
	}
	info, err := fd.Stat()
	if err != nil {
		return errors.Join(err, fd.Close())
	}

	// Find or add its mark and count the hold. A found mark already holds
	// the file, so fd is retired, not closed, as release retires one.
	h.table.mtx.Lock()
	defer h.table.mtx.Unlock()
	var m *fileMark
	for _, mark := range h.table.marks {
		if os.SameFile(mark.info, info) {
			m = mark
			break
		}
	}
	if m == nil {
		m = &fileMark{fd: fd, info: info, stop: kvtx.NewFailStop()}
		h.table.marks = append(h.table.marks, m)
	} else {
		h.file.retired = append(h.file.retired, fd)
	}
	m.refs++
	h.mark = m
	return nil
}

// failStop returns the fail-stop state of h's file, shared by every Store on
// it, or a new one for a nil h or a hold without a mark.
func (h *fileHold) failStop() *kvtx.FailStop {
	if h == nil || h.mark == nil {
		return kvtx.NewFailStop()
	}
	return h.mark.stop
}

// release drops the hold, closing the descriptors with the file's last. Only
// the first release of h counts. It follows the close of the pool that held
// the file, or the end of the Store's use of a pool left open after a failed
// WAL flush, whose connections keep their own holds and so the descriptor.
func (h *fileHold) release() error {
	// Count the hold out once.
	if h == nil {
		return nil
	}
	h.table.mtx.Lock()
	defer h.table.mtx.Unlock()
	if h.released {
		return nil
	}
	h.released = true
	f := h.file
	if m := h.mark; m != nil {
		if m.refs--; m.refs == 0 && m.healthy() {
			h.table.marks = slices.DeleteFunc(h.table.marks, func(mark *fileMark) bool { return mark == m })
			f.retired = append(f.retired, m.fd)
		}
	}
	if f.holds--; f.holds > 0 {
		return nil
	}

	// Remove the entry, its own while it has holds, and close the descriptors
	// with the last hold.
	delete(h.table.open, f.path)
	var err error
	for _, fd := range append(f.retired, f.fd) {
		if fd != nil {
			err = errors.Join(err, fd.Close())
		}
	}
	f.fd, f.fdInfo, f.retired = nil, nil, nil
	return err
}
