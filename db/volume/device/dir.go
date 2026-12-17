//go:build !js

package device

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/pkg/errors"
)

// Dir is a Device over an operating system directory. It keeps one open
// handle per file and flushes with fsync of each file written since the last
// flush and of the directory when files were created or removed.
type Dir struct {
	// root is the directory holding the files.
	root string
	// mtx guards the fields below. Read takes it shared while every file it
	// reads is already open, and List takes it shared, so concurrent reads
	// overlap down to pread. A call that opens a file, writes, truncates or
	// removes takes it exclusive.
	mtx sync.RWMutex
	// files holds the open handles by name.
	files map[string]*os.File
	// dirty holds files written or truncated since the last flush.
	dirty map[string]*os.File
	// dirDirty records a created or removed file since the last flush.
	dirDirty bool
}

// OpenDir opens a directory device, creating root when absent.
func OpenDir(root string) (*Dir, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	return &Dir{
		root:  root,
		files: make(map[string]*os.File),
		dirty: make(map[string]*os.File),
	}, nil
}

// Close closes every open handle without flushing.
func (d *Dir) Close() error {
	// Close and forget the directory device file handles under its lock.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	var firstErr error
	for name, f := range d.files {
		if err := f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		delete(d.files, name)
	}
	clear(d.dirty)
	return firstErr
}

// Write applies writes in order and flushes when flush is set.
func (d *Dir) Write(ctx context.Context, writes []Write, flush bool) error {
	// Honor cancellation before writing directory device files.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Write each file range under the device lock and record it for flushing.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	for _, w := range writes {
		f, err := d.open(w.Name, true)
		if err != nil {
			return err
		}
		if _, err := f.WriteAt(w.Data, w.Offset); err != nil {
			return err
		}
		d.dirty[w.Name] = f
	}
	if !flush {
		return nil
	}

	// Flush file contents before the directory entries that name them.
	for name, f := range d.dirty {
		if err := f.Sync(); err != nil {
			return errors.Wrapf(err, "flush %s", name)
		}
		delete(d.dirty, name)
	}

	// Flush changed directory entries after file contents are durable.
	if !d.dirDirty {
		return nil
	}
	if err := syncDir(d.root); err != nil {
		return err
	}
	d.dirDirty = false
	return nil
}

// Read fills every read. Reads of files that are already open run under the
// shared lock and overlap; the first read of a file opens it under the
// exclusive lock.
func (d *Dir) Read(ctx context.Context, reads []Read) error {
	// Honor cancellation before reading directory device files.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Read under the shared lock, opening a file the cache lacks under the
	// exclusive lock and trying again, since a remove may close it meanwhile.
	for {
		cold, err := d.readOpen(reads)
		if err != nil || cold < 0 {
			return err
		}
		if err := d.openForRead(reads[cold]); err != nil {
			return err
		}
	}
}

// openForRead opens the file r reads and caches its handle. A missing file is
// a short read.
func (d *Dir) openForRead(r Read) error {
	// Open the file under the exclusive lock.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	_, err := d.open(r.Name, false)
	if errors.Is(err, os.ErrNotExist) {
		return errors.Wrapf(ErrShortRead, "%s at %d", r.Name, r.Offset)
	}
	return err
}

// readOpen fills the reads under the shared lock. It returns the index of the
// first read whose file is not open, having read nothing, or -1 when every
// read was filled.
func (d *Dir) readOpen(reads []Read) (int, error) {
	// Find the files the reads name, leaving at the first one not open.
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	handles := make([]*os.File, len(reads))
	for i, r := range reads {
		handles[i] = d.files[r.Name]
		if handles[i] == nil {
			return i, nil
		}
	}

	// Fill the requested ranges and report short reads.
	for i, r := range reads {
		f := handles[i]
		_, err := f.ReadAt(r.Data, r.Offset)
		if errors.Is(err, io.EOF) {
			return -1, errors.Wrapf(ErrShortRead, "%s at %d", r.Name, r.Offset)
		}
		if err != nil {
			return -1, err
		}
	}
	return -1, nil
}

// Truncate sets a file's length.
func (d *Dir) Truncate(ctx context.Context, name string, size int64) error {
	// Honor cancellation before truncating a directory device file.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Truncate the file under the device lock and record it for flushing.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	f, err := d.open(name, true)
	if err != nil {
		return err
	}
	if err := f.Truncate(size); err != nil {
		return err
	}
	d.dirty[name] = f
	return nil
}

// Remove deletes files.
func (d *Dir) Remove(ctx context.Context, names []string) error {
	// Honor cancellation before removing directory device files.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Close and remove the selected files under the device lock.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	for _, name := range names {
		if err := ValidName(name); err != nil {
			return err
		}
		if f := d.files[name]; f != nil {
			_ = f.Close()
			delete(d.files, name)
			delete(d.dirty, name)
		}
		err := os.Remove(filepath.Join(d.root, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		d.dirDirty = true
	}
	return nil
}

// List returns every file in the directory.
func (d *Dir) List(ctx context.Context) ([]File, error) {
	// Honor cancellation before listing directory device files.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Read directory entries under the shared lock, which no call that changes
	// the directory holds.
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	entries, err := os.ReadDir(d.root)
	if err != nil {
		return nil, err
	}

	// Collect names and sizes of regular files in the directory.
	files := make([]File, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if info.Mode().IsRegular() {
			files = append(files, File{Name: entry.Name(), Size: info.Size()})
		}
	}
	return files, nil
}

// open returns the handle for name, opening it when needed. With create set a
// missing file is created. The caller holds mtx.
func (d *Dir) open(name string, create bool) (*os.File, error) {
	// Reuse the cached directory device handle when the file is already open.
	if f := d.files[name]; f != nil {
		return f, nil
	}

	// Validate the device file name before opening its filesystem path.
	if err := ValidName(name); err != nil {
		return nil, err
	}

	// Open or create the device file and retain its handle for later calls.
	path := filepath.Join(d.root, name)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) && create {
		f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
		d.dirDirty = true
	}
	if err != nil {
		return nil, err
	}
	d.files[name] = f
	return f, nil
}

// syncDir flushes a directory's entries.
func syncDir(root string) error {
	// Open the directory to flush its entries.
	dir, err := os.Open(root)
	if err != nil {
		return err
	}

	// Flush and close the directory, preserving the flush error when present.
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return errors.Wrap(syncErr, "flush directory")
	}
	return closeErr
}

// _ is a type assertion
var _ Device = (*Dir)(nil)
