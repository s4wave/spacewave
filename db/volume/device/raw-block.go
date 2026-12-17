package device

import (
	"context"
	"io"
	"os"
	"sync"

	"github.com/pkg/errors"
)

// RawBlockDevice implements Device over a single raw block partition or
// preallocated backing file, allowing s4db.OpenDevice to read and write
// directly without a CoW filesystem underneath.
type RawBlockDevice struct {
	// file is the open raw block device or backing file.
	file *os.File
	// name is the single logical s4db file name mapped onto the raw partition.
	name string
	// mtx guards file, logicalSize and capacity. Read and List take it shared
	// and use only positional reads, so concurrent reads overlap down to the
	// backing file; every call that writes or changes the size, and Close,
	// takes it exclusive.
	mtx sync.RWMutex
	// logicalSize tracks the active byte length of the single s4db file.
	logicalSize int64
	// capacity is the maximum byte capacity of the underlying block device.
	capacity int64
}

// OpenRawBlockDevice opens path as a raw block Device serving a single named
// s4db volume (for example "data.s4wave").
func OpenRawBlockDevice(path, name string) (*RawBlockDevice, error) {
	// Validate the logical file name and open the raw backing file or device.
	if err := ValidName(name); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // operator-configured raw partition path
	if err != nil {
		return nil, err
	}
	capBytes, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &RawBlockDevice{
		file:        f,
		name:        name,
		logicalSize: capBytes,
		capacity:    capBytes,
	}, nil
}

// Close flushes and closes the underlying raw block file.
func (d *RawBlockDevice) Close() error {
	// Sync before closing so any final writes reach the raw block device.
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.file == nil {
		return nil
	}
	err := d.file.Sync()
	closeErr := d.file.Close()
	d.file = nil
	if err != nil {
		return err
	}
	return closeErr
}

// Write applies writes in order to the raw block device and syncs when flush
// is set.
func (d *RawBlockDevice) Write(ctx context.Context, writes []Write, flush bool) error {
	// Check cancellation before issuing positional writes.
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if d.file == nil {
		return errors.New("raw block device is closed")
	}

	// Write each range directly at its byte offset on the raw partition.
	for _, w := range writes {
		if w.Name != d.name {
			return errors.Errorf("raw block device only serves %q, got %q", d.name, w.Name)
		}
		if w.Offset < 0 {
			return errors.New("negative write offset")
		}
		end := w.Offset + int64(len(w.Data))
		if d.capacity > 0 && end > d.capacity {
			return errors.Errorf("write past raw partition capacity (%d > %d)", end, d.capacity)
		}
		if _, err := d.file.WriteAt(w.Data, w.Offset); err != nil {
			return err
		}
		if end > d.logicalSize {
			d.logicalSize = end
		}
	}
	if flush {
		return d.file.Sync()
	}
	return nil
}

// Read fills every read directly from the raw block device with positional
// reads, which do not move a file offset, so concurrent reads overlap.
func (d *RawBlockDevice) Read(ctx context.Context, reads []Read) error {
	// Check cancellation before issuing positional reads.
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	if d.file == nil {
		return errors.New("raw block device is closed")
	}

	// Fill each requested range, returning ErrShortRead past logicalSize.
	for _, r := range reads {
		if r.Name != d.name {
			return ErrShortRead
		}
		if r.Offset < 0 || r.Offset+int64(len(r.Data)) > d.logicalSize {
			return ErrShortRead
		}
		if _, err := d.file.ReadAt(r.Data, r.Offset); err != nil {
			if errors.Is(err, io.EOF) {
				return ErrShortRead
			}
			return err
		}
	}
	return nil
}

// Truncate adjusts the logical file length within the raw partition capacity.
func (d *RawBlockDevice) Truncate(ctx context.Context, name string, size int64) error {
	// Validate target name and bounds against the raw partition capacity.
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mtx.Lock()
	defer d.mtx.Unlock()
	if name != d.name || size < 0 {
		return errors.Errorf("invalid truncate target %q size %d", name, size)
	}
	if d.capacity > 0 && size > d.capacity {
		return errors.Errorf("truncate past raw partition capacity (%d > %d)", size, d.capacity)
	}
	d.logicalSize = size
	return nil
}

// Remove resets logicalSize to zero if name matches the raw partition file.
func (d *RawBlockDevice) Remove(ctx context.Context, names []string) error {
	// Reset logicalSize when removing the partition's file name.
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mtx.Lock()
	defer d.mtx.Unlock()
	for _, name := range names {
		if name == d.name {
			d.logicalSize = 0
		}
	}
	return nil
}

// List returns the single logical file backed by the raw block partition.
func (d *RawBlockDevice) List(ctx context.Context) ([]File, error) {
	// Return the logical file entry when non-empty.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mtx.RLock()
	defer d.mtx.RUnlock()
	if d.logicalSize == 0 {
		return nil, nil
	}
	return []File{{Name: d.name, Size: d.logicalSize}}, nil
}
