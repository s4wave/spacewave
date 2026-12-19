package os_sources_service

import (
	"context"
	"io"

	"github.com/s4wave/spacewave/db/unixfs"
)

// fsHandleReader streams bytes sequentially from a unixfs.FSHandle via ReadAt
// without buffering the full file in memory.
type fsHandleReader struct {
	// ctx bounds block reads from handle.
	ctx context.Context
	// handle is the open source file handle.
	handle *unixfs.FSHandle
	// size is the total regular file length in bytes.
	size int64
	// offset is the next byte position to read.
	offset int64
}

// Read implements io.Reader over handle from offset up to size.
func (r *fsHandleReader) Read(p []byte) (int, error) {
	// Return io.EOF once all declared file bytes have been read.
	if r.offset >= r.size {
		return 0, io.EOF
	}
	rem := r.size - r.offset
	buf := p
	if int64(len(buf)) > rem {
		buf = p[:rem]
	}

	// Read the bounded slice from handle and advance offset.
	n, err := r.handle.ReadAt(r.ctx, r.offset, buf)
	r.offset += n
	if err != nil && err != io.EOF {
		return int(n), err
	}
	if r.offset >= r.size {
		return int(n), io.EOF
	}
	return int(n), nil
}

// _ is a type assertion.
var _ io.Reader = (*fsHandleReader)(nil)
