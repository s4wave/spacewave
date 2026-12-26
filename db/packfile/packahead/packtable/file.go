package packtable

import (
	"encoding/binary"
	"hash/crc32"
	"io"
	"os"
	"sync"
	"unsafe"

	"github.com/pkg/errors"
)

// segmentBytes is the room a segment takes in a file.
const segmentBytes = 65536

// chunkSegments is how many segments a file grows by. A write waits for it,
// about 0.4 ms for 16 of them, which is what a split takes.
const chunkSegments = 16

// layoutVersion is the version of slot, segmentSlots, home and Table.hash.
// Change it with any of them.
const layoutVersion = 1

// footerBytes is the length of what ends a closed file: the state's length and
// checksum, and footerMagic.
const footerBytes = 16

// footerMagic ends every file that a table closed.
const footerMagic = 0x31425450

// stateSums is the checksum of a file's state.
var stateSums = crc32.MakeTable(crc32.Castagnoli)

// file holds a table's segments in a mapped file, so the next process can adopt
// them where they are.
//
// A closed file ends with the table's state, its checksum and a mark. The table
// that adopts the file first cuts that end off, and only Close writes one again.
// So a process killed at any moment leaves a file that nobody adopts.
// TableFile.tla, beside the log, checks the handover.
//
// The checksum covers the state, not the segments, which an adopting table does
// not read. They stay in the host's memory between two processes, where they are
// as safe as in one that goes on.
type file struct {
	// path is the file's name.
	path string
	// f is the file.
	f *os.File
	// mtx guards the fields below while several Load calls run.
	mtx sync.Mutex
	// maps are the mappings of the file, in order.
	maps [][]byte
	// size is how many segments the file has room for.
	size uint32
	// used is how many of them have ever been in use.
	used uint32
	// free are the segments that a split or a compaction replaced.
	free []segmentMemory
	// err is why the file could not grow. The segments after it are on the
	// heap, so the file no longer holds the table.
	err error
}

// segmentMemory is where a segment's slots are.
type segmentMemory struct {
	// slots are the slots.
	slots *[segmentSlots]slot
	// index is the segment's place in the table's file.
	index uint32
	// mapped is set when the slots are in the file, not on the heap.
	mapped bool
}

// Open returns a table for at least entries values whose segments live in the
// file at path. A table that an earlier process closed there is adopted when
// adopt accepts its packs. Open then returns nil. Otherwise it returns an empty
// table and why it adopted none. The table works in either case: one that cannot
// have a file keeps its segments on the heap.
//
// The caller owns path until Close, and keeps other processes from it.
func Open(path string, entries int, adopt func(packs []*PackState) error) (*Table, error) {
	// Adopt the table a process closed.
	t := New(entries)
	boot, err := bootID()
	if err != nil {
		return t, err
	}
	adopted, err := openClosed(path, boot, adopt)
	if err == nil {
		return adopted, nil
	}
	if os.IsNotExist(err) {
		err = errors.New("no table was closed here")
	}

	// Start a new file, or stay on the heap without one.
	if rmErr := Remove(path); rmErr != nil {
		return t, rmErr
	}
	f, createErr := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- the caller chooses the path.
	if createErr != nil {
		return t, createErr
	}
	t.file = &file{path: path, f: f}
	return t, err
}

// Remove removes the file at path that a table used or closed.
func Remove(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// openClosed opens the table a process closed in this boot, once adopt accepts
// its packs.
func openClosed(path, boot string, adopt func(packs []*PackState) error) (*Table, error) {
	// Close the file unless the table takes it.
	f, err := openPrivate(path)
	if err != nil {
		return nil, err
	}
	held := &file{path: path, f: f}
	ok := false
	defer func() {
		if !ok {
			held.release()
		}
	}()

	// Read what the earlier process wrote, and refuse another format or boot.
	state, err := held.readState()
	if err != nil {
		return nil, err
	}
	if state.GetLayout() != layoutVersion || state.GetBootId() != boot {
		return nil, errors.New("the table is of another layout or boot")
	}

	// Map the segments and rebuild the directories over them.
	if held.size != 0 {
		m, err := mapFile(f, 0, int64(held.size)*segmentBytes)
		if err != nil {
			return nil, errors.Wrap(err, "map the table")
		}
		held.maps = append(held.maps, m)
	}
	t, err := held.buildTable(state)
	if err != nil {
		return nil, err
	}

	// Cut the end off before anything changes, so nobody adopts the file until
	// Close writes another. The file then grows with zeros in its place.
	if err := f.Truncate(int64(held.size) * segmentBytes); err != nil {
		return nil, err
	}
	if err := adopt(state.GetPacks()); err != nil {
		return nil, err
	}
	ok = true
	return t, nil
}

// readState reads the state at the end of a closed file and sets how many
// segments come before it.
func (h *file) readState() (*TableState, error) {
	// Read the footer.
	info, err := h.f.Stat()
	if err != nil {
		return nil, err
	}
	var footer [footerBytes]byte
	if info.Size() < footerBytes {
		return nil, io.ErrUnexpectedEOF
	}
	if _, err := h.f.ReadAt(footer[:], info.Size()-footerBytes); err != nil {
		return nil, err
	}
	length := int64(binary.LittleEndian.Uint64(footer[:])) //nolint:gosec // checked below.
	start := info.Size() - footerBytes - length
	if binary.LittleEndian.Uint32(footer[12:]) != footerMagic || length < 0 || start < 0 || start%segmentBytes != 0 {
		return nil, errors.New("the table's file has no valid end")
	}

	// Read the state it describes.
	data := make([]byte, length)
	if _, err := h.f.ReadAt(data, start); err != nil {
		return nil, err
	}
	if crc32.Checksum(data, stateSums) != binary.LittleEndian.Uint32(footer[8:]) {
		return nil, errors.New("the table's state is damaged")
	}
	state := &TableState{}
	if err := state.UnmarshalVT(data); err != nil {
		return nil, err
	}
	h.size, h.used = uint32(start/segmentBytes), state.GetUsedSegments() //nolint:gosec // a file of under 256 TiB.
	return state, nil
}

// buildTable rebuilds the table that state describes over the mapped segments.
func (h *file) buildTable(state *TableState) (*Table, error) {
	// Take the seed and the partitions.
	parts := state.GetPartitions()
	t := &Table{seed: [2]uint64{state.GetSeedA(), state.GetSeedB()}, parts: make([]partition, len(parts)), file: h}
	for 1<<t.bits < len(parts) {
		t.bits++
	}
	if len(parts) != 1<<t.bits || t.bits > maxPartitionBits || h.used > h.size {
		return nil, errors.New("the table's state does not fit its file")
	}

	// Point each directory at its segments, each of which has one place.
	taken := make([]bool, h.used)
	for i, from := range parts {
		p := &t.parts[i]
		p.depth = uint(from.GetDepth())
		if p.depth > 32 {
			return nil, errors.New("the table's state does not fit its file")
		}
		for _, seg := range from.GetSegments() {
			if seg.GetIndex() >= h.used || taken[seg.GetIndex()] || uint(seg.GetDepth()) > p.depth {
				return nil, errors.New("the table's state does not fit its file")
			}
			taken[seg.GetIndex()] = true
			s := &segment{
				segmentMemory: h.at(seg.GetIndex()),
				depth:         uint(seg.GetDepth()), filled: int(seg.GetFilled()), live: int(seg.GetLive()),
			}
			p.live += s.live
			for range p.span(s) {
				p.dir = append(p.dir, s)
			}
		}
		if n := len(p.dir); n != 0 && n != 1<<p.depth {
			return nil, errors.New("the table's state does not fit its file")
		}
	}

	// Reuse the segments that no directory names.
	for i, used := range taken {
		if !used {
			h.free = append(h.free, h.at(uint32(i))) //nolint:gosec // below used.
		}
	}
	return t, nil
}

// at returns the memory of segment index, which a mapping holds.
func (h *file) at(index uint32) segmentMemory {
	off := int(index) * segmentBytes
	for _, m := range h.maps {
		if off < len(m) {
			// A mapping starts on a page and a segment on a multiple of its
			// size, so the slots' words are aligned.
			return segmentMemory{slots: (*[segmentSlots]slot)(unsafe.Pointer(&m[off])), index: index, mapped: true} // #nosec G103 -- slots hold no pointer.
		}
		off -= len(m)
	}
	panic("packtable: segment past the file")
}

// take returns empty memory for a segment: one that was replaced, the next of
// the file, or one on the heap once the file cannot grow.
func (h *file) take() segmentMemory {
	// Clear and reuse a replaced one.
	h.mtx.Lock()
	if n := len(h.free); n != 0 {
		m := h.free[n-1]
		h.free = h.free[:n-1]
		h.mtx.Unlock()
		*m.slots = [segmentSlots]slot{}
		return m
	}

	// Use the next one of the file, which is zero.
	defer h.mtx.Unlock()
	if h.used == h.size && h.err == nil {
		h.err = h.grow()
	}
	if h.used == h.size {
		return segmentMemory{slots: new([segmentSlots]slot)}
	}
	h.used++
	return h.at(h.used - 1)
}

// put takes back the memory of a segment that nothing reads any more.
func (h *file) put(m segmentMemory) {
	if m.mapped {
		h.mtx.Lock()
		h.free = append(h.free, m)
		h.mtx.Unlock()
	}
}

// grow adds one chunk of zeroed segments to the file. The caller holds mtx.
func (h *file) grow() error {
	// Have the memory set aside before anything writes to its mapping.
	off := int64(h.size) * segmentBytes
	if err := reserve(h.f, off, chunkSegments*segmentBytes); err != nil {
		return errors.Wrap(err, "reserve memory for the table")
	}
	m, err := mapFile(h.f, off, chunkSegments*segmentBytes)
	if err != nil {
		return errors.Wrap(err, "map the table")
	}
	h.maps = append(h.maps, m)
	h.size += chunkSegments
	return nil
}

// release ends the mappings and closes the file. No segment of it may be read
// afterward.
func (h *file) release() {
	for _, m := range h.maps {
		_ = unmapFile(m)
	}
	h.maps = nil
	_ = h.f.Close()
}

// HasFile reports whether the table keeps its segments in a file that Close can
// leave to the next Open.
func (t *Table) HasFile() bool {
	return t.file != nil
}

// Close leaves the table's file to the next Open, with packs as the packs that
// the table's locations name. When it cannot, it removes the file and returns
// why. A table without a file is left alone. The table must not be used again.
func (t *Table) Close(packs []*PackState) error {
	// Write the end, or remove a file that nobody may adopt.
	if t.file == nil {
		return nil
	}
	err := t.file.writeState(t, packs)
	t.file.release()
	if err != nil {
		_ = Remove(t.file.path)
	}
	return err
}

// Discard removes the table's file. The table must not be used again.
func (t *Table) Discard() error {
	if t.file == nil {
		return nil
	}
	t.file.release()
	return Remove(t.file.path)
}

// writeState writes the state of t after its segments.
func (h *file) writeState(t *Table, packs []*PackState) error {
	// Refuse a table that is partly on the heap.
	if h.err != nil {
		return h.err
	}
	boot, err := bootID()
	if err != nil {
		return err
	}

	// Describe each directory by its segments.
	state := &TableState{Layout: layoutVersion, BootId: boot, SeedA: t.seed[0], SeedB: t.seed[1], UsedSegments: h.used, Packs: packs}
	for i := range t.parts {
		p := &t.parts[i]
		part := &PartitionState{Depth: uint32(p.depth)} //nolint:gosec // at most 32.
		for j := 0; j < len(p.dir); j += p.span(p.dir[j]) {
			s := p.dir[j]
			part.Segments = append(part.Segments, &SegmentState{
				Index: s.index, Depth: uint32(s.depth), Filled: uint32(s.filled), Live: uint32(s.live), //nolint:gosec // bounded by a segment.
			})
		}
		state.Partitions = append(state.Partitions, part)
	}

	// End the file with it.
	data, err := state.MarshalVT()
	if err != nil {
		return err
	}
	return h.appendState(data)
}

// appendState writes the encoded state and its footer after the segments.
func (h *file) appendState(data []byte) error {
	// Write both at once, the footer last.
	var footer [footerBytes]byte
	binary.LittleEndian.PutUint64(footer[:], uint64(len(data)))
	binary.LittleEndian.PutUint32(footer[8:], crc32.Checksum(data, stateSums))
	binary.LittleEndian.PutUint32(footer[12:], footerMagic)
	_, err := h.f.WriteAt(append(data, footer[:]...), int64(h.size)*segmentBytes)
	return err
}
