package kvtx_block_pagetree

import "encoding/binary"

// pageWriter encodes the entries of one page in key order and indexes them as
// it goes, so the finished page needs no decode.
type pageWriter struct {
	// data is the encoded header and entries so far.
	data []byte
	// index locates each encoded entry.
	index []pageEntry
	// prev is the key of the last entry.
	prev []byte
}

// newPageWriter returns a writer of an empty page of the given level, with
// room for an encoding of size bytes and count entries.
func newPageWriter(level uint8, size, count int) *pageWriter {
	data := append(make([]byte, 0, max(size, pageFixedSize)), pageFormat, level)
	return &pageWriter{data: data, index: make([]pageEntry, 0, count)}
}

// add appends an entry. key must be greater than every key added before.
func (w *pageWriter) add(key []byte, kind valueKind, payload []byte) {
	// A restart entry stores its whole key.
	shared := 0
	if len(w.index)%restartInterval != 0 {
		shared = commonPrefix(w.prev, key)
	}

	// Encode the entry's lengths, key suffix and payload.
	tag := uint64(len(payload))<<kindBits | uint64(kind)
	w.data = binary.AppendUvarint(w.data, uint64(shared))
	w.data = binary.AppendUvarint(w.data, uint64(len(key)-shared))
	w.data = binary.AppendUvarint(w.data, tag)
	suffix := len(w.data)
	w.data = append(append(w.data, key[shared:]...), payload...)

	// Index the entry and remember its key for the next one.
	w.index = append(w.index, pageEntry{
		Suffix:   uint32(suffix),            //nolint:gosec // a page is one block, below maxPageBytes
		Shared:   uint32(shared),            //nolint:gosec // shared is within the key length
		Unshared: uint32(len(key) - shared), //nolint:gosec // a key lies within its page
		Tag:      uint32(tag),               //nolint:gosec // a payload lies within its page
	})
	w.prev = append(w.prev[:0], key...)
}

// finish appends the restart array and the entry count and returns the page.
// The writer must not be used again.
func (w *pageWriter) finish() *Page {
	// Record where each restart run begins: at its first entry's lengths,
	// which are one byte for the zero shared length and the suffix length
	// and tag before the suffix.
	for i := 0; i < len(w.index); i += restartInterval {
		e := &w.index[i]
		start := e.Suffix - uint32(1+uvarintLen(uint64(e.Unshared))+uvarintLen(uint64(e.Tag))) //nolint:gosec // three varints are at most 30 bytes
		w.data = binary.LittleEndian.AppendUint32(w.data, start)
	}

	// Close the page with its entry count.
	w.data = binary.LittleEndian.AppendUint32(w.data, uint32(len(w.index))) //nolint:gosec // a page holds fewer entries than bytes
	return &Page{data: w.data, level: w.data[1], index: w.index}
}
