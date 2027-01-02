package buffered_reader_at

import (
	"cmp"
	"errors"
	"io"
	"slices"
	"sort"
	"sync"
)

// SliceReaderAt supports reading data at a larger range than the buffer provided to ReadAt.
type SliceReaderAt interface {
	// SliceReadAt reads a slice of data from the requested location.
	// NOTE: the returned slice may start before or after the requested
	// location and length.
	// NOTE: SliceReadAt may return a completely different range than the
	// caller requested.
	SliceReadAt(offset, length int64) (dataOffset int64, data []byte, err error)
}

// BufferedReaderAt enhances io.ReaderAt with caching, page alignment, and
// concurrency.
//
// TODO: implement time and size based cache eviction, memory budget.
type BufferedReaderAt struct {
	reader   io.ReaderAt
	pageSize int64

	// mtx guards the fields below.
	mtx   sync.Mutex
	cache []*cacheRange
}

// cacheRange represents a range of cached data.
type cacheRange struct {
	start  int64         // start is the offset the load asked for.
	offset int64         // offset is the start offset of the cache range.
	size   int64         // size is the size of the cache range.
	data   []byte        // data holds the actual cached data.
	done   chan struct{} // done signals completion of the read operation.
	err    error         // err holds any error encountered during the read.
	eof    bool          // eof means the source ends where the range ends.
}

// NewBufferedReaderAt creates a new BufferedReaderAt with the specified page
// size.
func NewBufferedReaderAt(reader io.ReaderAt, pageSize int64) *BufferedReaderAt {
	if pageSize <= 0 {
		pageSize = 4096 // Default page size
	}
	return &BufferedReaderAt{
		reader:   reader,
		pageSize: pageSize,
		cache:    make([]*cacheRange, 0),
	}
}

// alignOffset adjusts the offset to align with the previous page boundary.
func (br *BufferedReaderAt) alignOffset(offset int64) int64 {
	return (offset / br.pageSize) * br.pageSize
}

// ReadAt reads from the underlying io.ReaderAt into p, implementing caching,
// page alignment, and preventing overlapping cache pages. It returns io.EOF
// when the source ends before p is full. Supports concurrent requests.
func (br *BufferedReaderAt) ReadAt(p []byte, off int64) (n int, err error) {
	// A negative offset has no page.
	if off < 0 {
		return 0, errors.New("negative offset")
	}

	// Copy each cached range until the request is complete.
	for n < len(p) {
		// Wait for the range that covers the next unread byte.
		currentOffset := off + int64(n)
		matchedRange, loads := br.acquireCacheRange(currentOffset, int64(len(p)-n))
		<-matchedRange.done
		if matchedRange.err != nil {
			return n, matchedRange.err
		}
		if len(matchedRange.data) == 0 {
			return n, errors.New("shorter range of data returned than expected")
		}

		// Copy the bytes the range holds.
		copyStart := currentOffset - matchedRange.offset
		rangeLen := int64(len(matchedRange.data))
		if copyStart >= 0 && copyStart < rangeLen {
			n += copy(p[n:], matchedRange.data[copyStart:])
			continue
		}
		if copyStart >= rangeLen && matchedRange.eof {
			return n, io.EOF
		}

		// The source returned another range than the load asked for. The next
		// lookup loads the bytes that follow a short range, and a load for another
		// reader says nothing about this offset. A source that answers this
		// reader's own load with nothing at its start would be asked forever.
		if loads && (copyStart < 0 || matchedRange.offset+rangeLen <= matchedRange.start) {
			return n, errors.New("incorrect range of data returned")
		}
	}
	return n, nil
}

// acquireCacheRange returns the range that covers offset, starting to load one
// when none does, which loads reports. A new range covers the pages of the
// length bytes at offset and never overlaps its neighbors. An offset past the
// end of the source gets the range that ends there.
func (br *BufferedReaderAt) acquireCacheRange(offset, length int64) (nr *cacheRange, loads bool) {
	// Find the first range that starts after the offset.
	br.mtx.Lock()
	defer br.mtx.Unlock()
	nextIndex := sort.Search(len(br.cache), func(i int) bool {
		return br.cache[i].offset > offset
	})

	// Use the range before it when it reaches the offset. Otherwise start after
	// that range, which holds the beginning of the page.
	startOffset := br.alignOffset(offset)
	if nextIndex > 0 {
		prev := br.cache[nextIndex-1]
		prevEnd := prev.offset + prev.size
		if prevEnd > offset || prev.eof {
			return prev, false
		}
		startOffset = max(startOffset, prevEnd)
	}

	// Load whole pages up to the next range.
	endOffset := offset + length
	if endOffset%br.pageSize != 0 {
		endOffset = br.alignOffset(endOffset) + br.pageSize
	}
	if nextIndex < len(br.cache) {
		endOffset = min(endOffset, br.cache[nextIndex].offset)
	}
	nr = &cacheRange{
		start:  startOffset,
		offset: startOffset,
		size:   endOffset - startOffset,
		done:   make(chan struct{}),
	}
	br.cache = slices.Insert(br.cache, nextIndex, nr)
	go br.loadCacheRange(nr)
	return nr, true
}

// loadCacheRange fetches nr from the underlying reader and publishes the result.
func (br *BufferedReaderAt) loadCacheRange(nr *cacheRange) {
	// If the reader is a DynamicReaderAt, request the data and keep the entire
	// result. For HTTP fetchers, the full result handles status 200 when 206 is
	// expected.
	var data []byte
	dataOffset := nr.offset
	var readErr error
	sliceReader, sliceReaderOk := br.reader.(SliceReaderAt)
	if sliceReaderOk {
		readDataOffset, readData, err := sliceReader.SliceReadAt(nr.offset, nr.size)
		if err != nil {
			readErr = err
		}
		dataOffset = readDataOffset
		data = readData
	}

	// Only ReadAt reports where the source ends. A slice read may return io.EOF
	// with a whole response that stops at the end of the range it was asked for.
	var ended bool

	// if !sliceReaderOk or if the slice reader returned len(0) try ReadAt
	if !sliceReaderOk || (len(data) == 0 && readErr == nil) {
		dataOffset = nr.offset
		data = make([]byte, nr.size)
		var readN int
		readN, readErr = br.reader.ReadAt(data, nr.offset)
		data = data[:min(readN, len(data))]
		ended = readErr == io.EOF
	}

	// Publish range metadata under the same lock used by cache lookup.
	br.mtx.Lock()
	offsetChanged := nr.offset != dataOffset
	nr.offset = dataOffset
	nr.size = int64(len(data))
	nr.data = data
	nr.eof = ended
	if readErr != nil && (readErr != io.EOF || len(data) == 0) {
		nr.err = readErr
	}

	// Remove failed cache ranges or restore ordering after an offset shift.
	if nr.err != nil || nr.size == 0 {
		// Existing waiters receive this attempt's error. Later reads retry the
		// source instead of retaining a poisoned cache page.
		idx := slices.Index(br.cache, nr)
		if idx >= 0 {
			br.cache = slices.Delete(br.cache, idx, idx+1)
		}
	} else if offsetChanged {
		slices.SortFunc(br.cache, func(a, b *cacheRange) int {
			return cmp.Compare(a.offset, b.offset)
		})
	}

	// Wake cache range readers after publishing the loaded data.
	close(nr.done)
	br.mtx.Unlock()
}

// _ is a type assertion
var _ io.ReaderAt = (*BufferedReaderAt)(nil)
