package unixfs

import (
	"context"
	"io"
	"time"

	"github.com/pkg/errors"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// FSHandleReadWriter wraps a FSHandle to implement io reader and writer.
type FSHandleReadWriter struct {
	ctx context.Context
	h   *FSHandle
	ts  func() time.Time

	idx  int64
	size uint64
}

// NewFSHandleReadWriter constructs a new ReadWriter from a FSHandle.
// if ts is nil, uses now().
func NewFSHandleReadWriter(ctx context.Context, h *FSHandle, ts func() time.Time) *FSHandleReadWriter {
	if ts == nil {
		ts = time.Now
	}
	return &FSHandleReadWriter{ctx: ctx, h: h, ts: ts}
}

// Read reads data from the file at the index.
func (w *FSHandleReadWriter) Read(p []byte) (n int, err error) {
	// Advance past every byte read, and report EOF on the next, empty read.
	nr, err := w.h.ReadAt(w.ctx, w.idx, p)
	w.idx += nr
	if nr > 0 && err == io.EOF {
		err = nil
	}
	return int(nr), err
}

// Write writes data to the file at the index.
func (w *FSHandleReadWriter) Write(p []byte) (n int, err error) {
	// Commit the file write before advancing the stream position.
	wts := w.ts()
	err = w.h.WriteAt(w.ctx, w.idx, p, wts)
	if err != nil {
		return 0, err
	}
	w.idx += int64(len(p))
	return len(p), nil
}

// Seek moves the read/writer to a location in the file. The position stays put
// when the target is before the start of the file or whence is unknown.
func (w *FSHandleReadWriter) Seek(offset int64, whence int) (int64, error) {
	// Resolve the position the offset counts from.
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = w.idx
	case io.SeekEnd:
		size, err := w.getSize()
		if err != nil {
			return 0, err
		}
		base = int64(size) //nolint:gosec
	default:
		return 0, errors.Errorf("invalid seek whence: %d", whence)
	}

	// Move to a position within the file's address range.
	if base+offset < 0 {
		return 0, unixfs_errors.ErrNegativeOffset
	}
	w.idx = base + offset
	return w.idx, nil
}

// getSize determines the size from the cached data or by calling GetSize.
func (w *FSHandleReadWriter) getSize() (uint64, error) {
	if w.size != 0 {
		return w.size, nil
	}
	var err error
	w.size, err = w.h.GetSize(w.ctx)
	return w.size, err
}

// _ is a type assertion
var _ io.ReadWriteSeeker = (*FSHandleReadWriter)(nil)
