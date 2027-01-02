package packfile

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"strconv"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
)

// ErrNoTrailer is returned for a packfile of no bytes. Even a packfile with no
// blocks holds its trailer, so a file or a catalog entry of no bytes is a lost
// or unwritten packfile, and never one that is known to hold no blocks.
var ErrNoTrailer = errors.New("packfile of no bytes has no trailer")

// ReadIndex reads the key index of a packfile of size bytes from ra, without
// its block values. The entries are in key order.
func ReadIndex(ra io.ReaderAt, size uint64) ([]*kvfile.IndexEntry, error) {
	// A packfile always ends with its trailer.
	if size == 0 {
		return nil, ErrNoTrailer
	}

	// Read the index at the tail of the packfile.
	_, tail, err := kvfile.ReadIndexTail(ra, size)
	if err != nil {
		return nil, errors.Wrap(err, "read packfile index")
	}

	// Collect its entries.
	var index []*kvfile.IndexEntry
	err = ScanIndexTail(tail, size, func(ie *kvfile.IndexEntry) error {
		index = append(index, ie.CloneVT())
		return nil
	})
	return index, err
}

// IndexTailFirstRead is the length of the first read from the end of a
// packfile for its index tail when its block count is unknown. It covers the
// whole tail of a typical pack, so one read usually suffices.
const IndexTailFirstRead = 812 << 10

// indexEntryReadBytes bounds one block's index entry for a first read sized
// from the block count: a go-kvfile entry of a packfile block key takes about
// 53 bytes.
const indexEntryReadBytes = 64

// indexTrailerReadBytes covers the kvfile trailer beyond the entries.
const indexTrailerReadBytes = 4 << 10

// IndexTailReadSize returns the length of the first read for the index tail
// of a packfile of blockCount blocks: enough for the tail, so one read of
// about its size suffices, or IndexTailFirstRead when the count is unknown.
func IndexTailReadSize(blockCount uint64) uint64 {
	if blockCount == 0 || blockCount > (IndexTailFirstRead-indexTrailerReadBytes)/indexEntryReadBytes {
		return IndexTailFirstRead
	}
	return blockCount*indexEntryReadBytes + indexTrailerReadBytes
}

// maxIndexEntrySize is the largest index entry go-kvfile writes. A read that
// reaches this far below the first entry's length varint covers the entry.
const maxIndexEntrySize = 2048

// ReadIndexTail returns the index tail of a packfile of size bytes, reading
// backwards from its end with read, which returns exactly length bytes at off.
// The first read takes the last firstRead bytes, such as IndexTailReadSize of
// the block count. When the tail starts below what was read, each further
// read takes only the missing prefix, sized by the kvfile trailer, so a tail
// costs at most three reads and at most maxIndexEntrySize bytes beyond the
// tail and the first read. A trailer that places the tail further back than
// its entry count can fill is refused before those bytes are read.
func ReadIndexTail(ctx context.Context, size, firstRead uint64, read func(ctx context.Context, off int64, length int) ([]byte, error)) ([]byte, error) {
	// A packfile ends with its trailer, and offsets into it are int64.
	if size == 0 {
		return nil, ErrNoTrailer
	}
	if size > math.MaxInt64 {
		return nil, errors.Errorf("packfile size %d overflows int64", size)
	}

	// Read the end of the packfile, then each missing prefix the trailer asks for.
	base := size - min(size, max(firstRead, 1))
	suffix, err := readIndexRange(ctx, read, base, size)
	if err != nil {
		return nil, err
	}
	for {
		start, err := kvfile.IndexTailOffset(&suffixReaderAt{base: base, data: suffix}, size)
		var miss *suffixMiss
		switch {
		case errors.As(err, &miss):
			start = miss.off - min(miss.off, maxIndexEntrySize)
		case err != nil:
			return nil, errors.Wrap(err, "locate packfile index")
		case start >= base:
			return suffix[start-base:], nil
		}

		// Refuse a tail longer than its entry count can fill. Until the
		// count is read, the missing prefix only reaches it.
		if n := len(suffix); n >= 8 {
			count := binary.LittleEndian.Uint64(suffix[n-8:])
			maxTail, err := kvfile.MaxIndexTailSize(count)
			if err != nil {
				return nil, errors.Wrap(err, "bound packfile index")
			}
			if size-start > maxTail+maxIndexEntrySize {
				return nil, errors.Errorf("packfile index tail of %d bytes is too long for %d entries", size-start, count)
			}
		}

		// Prepend the missing prefix [start, base).
		prefix, err := readIndexRange(ctx, read, start, base)
		if err != nil {
			return nil, err
		}
		suffix = append(prefix, suffix...)
		base = start
	}
}

// readIndexRange reads [start, end) of a packfile with read.
func readIndexRange(ctx context.Context, read func(ctx context.Context, off int64, length int) ([]byte, error), start, end uint64) ([]byte, error) {
	// An empty range needs no read.
	if end == start {
		return nil, nil
	}
	data, err := read(ctx, int64(start), int(end-start)) //nolint:gosec // end is at most a size checked against MaxInt64.
	if err != nil {
		return nil, errors.Wrap(err, "read packfile index")
	}
	if uint64(len(data)) != end-start {
		return nil, errors.Errorf("read packfile index at %d: got %d bytes, want %d", start, len(data), end-start)
	}
	return data, nil
}

// suffixReaderAt reads the bytes of a packfile from base to its end, and
// reports a read that reaches below base as a suffixMiss.
type suffixReaderAt struct {
	base uint64
	data []byte
}

// ReadAt reads len(p) bytes at off.
func (r *suffixReaderAt) ReadAt(p []byte, off int64) (int, error) {
	// Report a read below base as a miss at its offset.
	if off < 0 {
		return 0, errors.Errorf("negative offset %d", off)
	}
	if uint64(off) < r.base {
		return 0, &suffixMiss{off: uint64(off)}
	}

	// Copy what the suffix holds at off.
	rel := uint64(off) - r.base
	if rel >= uint64(len(r.data)) {
		return 0, io.EOF
	}
	n := copy(p, r.data[rel:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// suffixMiss reports a read at off, below the bytes read so far.
type suffixMiss struct {
	off uint64
}

// Error describes the missing offset.
func (m *suffixMiss) Error() string {
	return "packfile offset " + strconv.FormatUint(m.off, 10) + " is below the bytes read"
}

// ScanIndexTail calls fn with each index entry of the packfile of size bytes
// whose index tail is tail, in key order, without collecting them. fn must copy
// what it keeps of the entry.
//
// It fails before passing on an entry no writer makes: keys ascend strictly,
// each value lies before the index tail, and the values together are no longer
// than the bytes before it. A writer appends each value once, so entries that
// name more bytes than that overlap. Callers sum and read the values the
// entries name, and a small packfile could otherwise name unbounded bytes.
func ScanIndexTail(tail []byte, size uint64, fn func(*kvfile.IndexEntry) error) error {
	// A packfile always ends with its trailer.
	if size == 0 {
		return ErrNoTrailer
	}

	// Open a reader over the tail alone, then scan its entries.
	rd, err := kvfile.BuildReaderWithIndexTail(tail, size)
	if err != nil {
		return errors.Wrap(err, "open packfile index")
	}
	left := size - uint64(len(tail))
	valuesEnd := left
	var prev []byte
	err = rd.ScanPrefixEntries(nil, func(ie *kvfile.IndexEntry, idx int) error {
		// Refuse a key that does not follow the one before it.
		if idx != 0 && bytes.Compare(ie.GetKey(), prev) <= 0 {
			return errors.Errorf("packfile index entry %d is out of key order", idx)
		}
		prev = append(prev[:0], ie.GetKey()...)

		// Refuse a value that reaches into the index tail, or one that
		// takes the values past the bytes that can hold them.
		if ie.GetOffset() > valuesEnd || ie.GetSize() > valuesEnd-ie.GetOffset() {
			return errors.Errorf("packfile entry of %d bytes at %d exceeds its bounds", ie.GetSize(), ie.GetOffset())
		}
		if ie.GetSize() > left {
			return errors.New("packfile index entries overlap")
		}
		left -= ie.GetSize()
		return fn(ie)
	})
	if err != nil {
		return errors.Wrap(err, "scan packfile index")
	}
	return nil
}

// _ is a type assertion
var (
	_ io.ReaderAt = (*suffixReaderAt)(nil)
	_ error       = (*suffixMiss)(nil)
)
