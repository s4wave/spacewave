package s4db

import (
	"bytes"
	"encoding/binary"
	"slices"

	"github.com/pkg/errors"
)

// partitionBlocks is the data blocks one index partition and one filter
// partition cover: 32 blocks, a 10 KiB filter and a 1.6 KiB index, so a cold
// lookup reads about 28 KiB with its block rather than 110 KiB, and the cache
// holds the filters of hot keys at a finer grain. A run's footer lists its
// partitions, about 10 KiB for a 64 MiB run, so readers take any size.
const partitionBlocks = 32

// footerMagic ends a legacy run footer whose filters use the low-9-bit LCG.
// footerMagicV2 ends a run footer whose filters use the top-9-bit LCG.
var (
	footerMagic   = [4]byte{'S', '4', 'R', 'N'}
	footerMagicV2 = [4]byte{'S', '4', 'R', '2'}
)

// runBuilder writes one run into reserved chunks: data blocks, then an index
// partition and a filter partition per partitionBlocks blocks, then the
// footer. No block straddles two chunks, so the chunks need not be adjacent.
type runBuilder struct {
	// s is the file.
	s storage
	// chunks and more provide the chunks to write: chunks lists them in
	// order, and more returns another when the chunks run out.
	chunks []uint64
	more   func() (uint64, error)
	// used counts the chunks written or being written.
	used int
	// buf holds the current chunk's bytes.
	buf []byte
	// wholePages pads each chunk write to a page boundary (padPage). The
	// rest of a chunk is the run's and is never written after flushChunk.
	wholePages bool
	// written and pushed count the bytes written to the file and the chunks
	// pushed to the drive, respectively.
	written int64
	pushed  int

	// bb and blockFirst build the current data block and record its first
	// key, respectively.
	bb         blockBuilder
	blockFirst []byte
	// fences holds the current partition's fences: a block's first key and
	// location.
	fences []fence
	// hashes holds the current partition's key hashes for its filter.
	hashes []uint64
	// parts holds the finished partitions.
	parts []partition
	// count, smallest and largest count the entries and bound the keys,
	// respectively.
	count             uint64
	smallest, largest []byte
	// legacyFilter writes S4RN filters and footer magic when set (tests).
	legacyFilter bool
}

// fence locates one data block by its first key.
type fence struct {
	// key is the block's first key.
	key []byte
	// at locates the block.
	at ref
}

// partition is one top index entry: the first key of its blocks and the
// locations of its index and filter partitions.
type partition struct {
	// key is the first key of the partition's first block.
	key []byte
	// index and filter locate the partition's encoded fences and filter.
	index, filter ref
}

// newRunBuilder returns a builder writing into chunks, asking more for
// another chunk when they run out. The builder clips chunks, so a chunk it
// appends never overwrites the caller's array past them, such as the
// manifest chunks reserved after a job's run chunks. wholePages pads each
// chunk write to a page boundary.
func newRunBuilder(s storage, chunks []uint64, more func() (uint64, error), wholePages bool) *runBuilder {
	return &runBuilder{s: s, chunks: slices.Clip(chunks), more: more, buf: make([]byte, 0, chunkSize), wholePages: wholePages}
}

// add appends key with value v. Keys arrive in ascending order. The first
// key out of order fails with ErrOutOfOrder.
func (rb *runBuilder) add(key []byte, v value) error {
	// Check the order and start a block when needed.
	if rb.count != 0 && bytes.Compare(key, rb.largest) <= 0 {
		return ErrOutOfOrder
	}
	if rb.bb.entries == 0 {
		rb.blockFirst = bytes.Clone(key)
	}
	if rb.count == 0 {
		rb.smallest = bytes.Clone(key)
	}
	rb.largest = append(rb.largest[:0], key...)

	// Add the entry, closing the block when it is full.
	rb.bb.add(key, v)
	rb.hashes = append(rb.hashes, keyHash(key))
	rb.count++
	if rb.bb.size() >= blockSize {
		return rb.closeBlock()
	}
	return nil
}

// closeBlock writes the current block and records its fence, closing the
// partition when it is full.
func (rb *runBuilder) closeBlock() error {
	// Write the block.
	if rb.bb.entries == 0 {
		return nil
	}
	b := rb.bb.finish()
	at, err := rb.place(b)
	if err != nil {
		return err
	}
	rb.fences = append(rb.fences, fence{key: rb.blockFirst, at: at})

	// Close the partition when it holds enough blocks.
	if len(rb.fences) >= partitionBlocks {
		return rb.closePartition()
	}
	return nil
}

// closePartition writes the current partition's index and filter.
func (rb *runBuilder) closePartition() error {
	// Encode and place the fences, then the trailer of their offsets.
	if len(rb.fences) == 0 {
		return nil
	}
	ib := make([]byte, 0, 64*len(rb.fences))
	offs := make([]uint32, len(rb.fences))
	for i, f := range rb.fences {
		offs[i] = uint32(len(ib)) // #nosec G115 -- a partition is far below 4 GiB.
		ib = binary.AppendUvarint(ib, uint64(len(f.key)))
		ib = append(ib, f.key...)
		ib = appendRef(ib, f.at)
	}
	indexAt, err := rb.place(appendOffsets(ib, offs))
	if err != nil {
		return err
	}

	// Build and place the filter.
	f := newRunFilter(len(rb.hashes))
	if rb.legacyFilter {
		for _, h := range rb.hashes {
			f.addHash(h)
		}
	} else {
		for _, h := range rb.hashes {
			f.addHashV2(h)
		}
	}
	filterAt, err := rb.place(f.encode())
	if err != nil {
		return err
	}

	// Record the partition and reset.
	rb.parts = append(rb.parts, partition{key: rb.fences[0].key, index: indexAt, filter: filterAt})
	rb.fences, rb.hashes = nil, rb.hashes[:0]
	return nil
}

// place writes b whole into the current chunk, or the next when it does not
// fit, and returns its location.
func (rb *runBuilder) place(b []byte) (ref, error) {
	// Move to the next chunk when b does not fit. A block is far smaller
	// than a chunk.
	if len(rb.buf)+len(b) > chunkSize {
		if err := rb.flushChunk(); err != nil {
			return ref{}, err
		}
	}
	if len(rb.buf) == 0 && rb.used == len(rb.chunks) {
		c, err := rb.more()
		if err != nil {
			return ref{}, err
		}
		rb.chunks = append(rb.chunks, c)
	}

	// Append to the chunk buffer.
	off := chunkStart(rb.chunks[rb.used]) + uint64(len(rb.buf))
	rb.buf = append(rb.buf, b...)
	return ref{off: off, n: uint32(len(b)), crc: checksum(b)}, nil // #nosec G115 -- a block fits a chunk.
}

// flushChunk writes the current chunk buffer and moves to the next chunk,
// pushing the run's bytes to the drive every bgDirtyMax.
func (rb *runBuilder) flushChunk() error {
	// Write the buffer at its chunk, padded to a page boundary.
	if len(rb.buf) == 0 {
		return nil
	}
	if rb.wholePages {
		rb.buf = padPage(rb.buf)
	}
	if _, err := rb.s.WriteAt(rb.buf, fileOff(chunkStart(rb.chunks[rb.used]))); err != nil {
		return err
	}

	// Advance, pushing to the drive every bgDirtyMax.
	rb.written += int64(len(rb.buf))
	rb.used++
	rb.buf = rb.buf[:0]
	return rb.push(bgDirtyMax)
}

// push writes the chunks written since the last push back to the drive once
// they hold at least atLeast bytes.
func (rb *runBuilder) push(atLeast int64) error {
	if int64(rb.used-rb.pushed)*chunkSize < atLeast {
		return nil
	}
	chunks := rb.chunks[rb.pushed:rb.used]
	rb.pushed = rb.used
	return rb.s.writeback(chunks)
}

// finish writes the last block, partition and the footer, flushes the last
// chunk, pushes the rest of the run to the drive, and returns the run's
// description for the record, with id and level filled by the caller.
func (rb *runBuilder) finish() (runMeta, error) {
	// Close what is open.
	if err := rb.closeBlock(); err != nil {
		return runMeta{}, err
	}
	if err := rb.closePartition(); err != nil {
		return runMeta{}, err
	}

	// Encode the footer's count and bounds.
	fb := make([]byte, 0, 64+len(rb.parts)*96)
	fb = binary.AppendUvarint(fb, rb.count)
	fb = binary.AppendUvarint(fb, uint64(len(rb.smallest)))
	fb = append(fb, rb.smallest...)
	fb = binary.AppendUvarint(fb, uint64(len(rb.largest)))
	fb = append(fb, rb.largest...)

	// Encode the top index and the magic.
	fb = binary.AppendUvarint(fb, uint64(len(rb.parts)))
	for _, p := range rb.parts {
		fb = binary.AppendUvarint(fb, uint64(len(p.key)))
		fb = append(fb, p.key...)
		fb = appendRef(fb, p.index)
		fb = appendRef(fb, p.filter)
	}
	if rb.legacyFilter {
		fb = append(fb, footerMagic[:]...)
	} else {
		fb = append(fb, footerMagicV2[:]...)
	}

	// Place it, flush the last chunk, and push the rest.
	footerAt, err := rb.place(fb)
	if err != nil {
		return runMeta{}, err
	}
	if err := rb.flushChunk(); err != nil {
		return runMeta{}, err
	}
	if err := rb.push(1); err != nil {
		return runMeta{}, err
	}
	return runMeta{
		chunks:   slices.Clone(rb.chunks[:rb.used]),
		count:    rb.count,
		smallest: rb.smallest,
		largest:  bytes.Clone(rb.largest),
		footer:   footerAt,
	}, nil
}

// unused returns the reserved chunks the run did not use.
func (rb *runBuilder) unused() []uint64 {
	return rb.chunks[rb.used:]
}

// appendRef encodes a location.
func appendRef(b []byte, r ref) []byte {
	b = binary.AppendUvarint(b, r.off)
	b = binary.AppendUvarint(b, uint64(r.n))
	return binary.LittleEndian.AppendUint32(b, r.crc)
}

// decodeRef reads a location.
func (d *decoder) decodeRef() ref {
	return ref{off: d.uvarint(), n: uint32(d.uvarint()), crc: d.u32()} // #nosec G115 -- appendRef wrote a uint32.
}

// runFooter is a run's decoded footer.
type runFooter struct {
	// count is the number of entries.
	count uint64
	// smallest and largest bound the keys.
	smallest, largest []byte
	// parts is the top index.
	parts []partition
	// filterV2 reports whether the run's filters use S4R2 top-9-bit probes.
	filterV2 bool
}

// decodeRunFooter reads a footer.
func decodeRunFooter(b []byte) (*runFooter, error) {
	// Check the magic and select the filter probe format.
	if len(b) < 4 {
		return nil, errors.Wrap(ErrCorrupt, "run footer magic")
	}
	var filterV2 bool
	switch [4]byte(b[len(b)-4:]) {
	case footerMagic:
	case footerMagicV2:
		filterV2 = true
	default:
		return nil, errors.Wrap(ErrCorrupt, "run footer magic")
	}

	// Decode the fields.
	d := decoder{b: b[:len(b)-4]}
	f := &runFooter{count: d.uvarint(), smallest: d.bytes(), largest: d.bytes(), filterV2: filterV2}
	f.parts = make([]partition, d.count())
	for i := range f.parts {
		f.parts[i] = partition{key: d.bytes(), index: d.decodeRef(), filter: d.decodeRef()}
	}
	if d.err != nil {
		return nil, errors.Wrap(ErrCorrupt, "run footer truncated")
	}
	return f, nil
}

// fenceIndex is an index partition read in place: a fence per data block in
// key order, each uvarint(len(key)) key and its location, then a trailer of
// their offsets, so a lookup bisects the fences without decoding them all.
type fenceIndex struct {
	// data and offs hold the fences and the offset of each, respectively.
	data []byte
	offs offsets
}

// decodeFenceIndex parses the index partition b in place. b must not change
// while the index is in use.
func decodeFenceIndex(b []byte) (fenceIndex, error) {
	data, offs, ok := cutOffsets(b)
	if !ok || offs.len() == 0 {
		return fenceIndex{}, errors.Wrap(ErrCorrupt, "index partition trailer")
	}
	return fenceIndex{data: data, offs: offs}, nil
}

// len returns the number of fences.
func (x fenceIndex) len() int {
	return x.offs.len()
}

// at decodes fence i.
func (x fenceIndex) at(i int) (fence, error) {
	d := decoder{b: x.data[min(x.offs.at(i), len(x.data)):]}
	f := fence{key: d.bytes(), at: d.decodeRef()}
	if d.err != nil {
		return fence{}, errors.Wrap(ErrCorrupt, "index partition truncated")
	}
	return f, nil
}

// floor returns the index of the last fence at or below key, or -1 when key
// is below the first fence.
func (x fenceIndex) floor(key []byte) (int, error) {
	// Bisect for the first fence above key.
	lo, hi := 0, x.len()
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		f, err := x.at(m)
		if err != nil {
			return 0, err
		}
		if bytes.Compare(f.key, key) > 0 {
			hi = m
		} else {
			lo = m + 1
		}
	}
	return lo - 1, nil
}
