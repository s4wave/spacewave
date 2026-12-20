//go:build darwin || linux

package rootwalk_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world/refwalk"
)

const (
	// spillFastTag marks a canonical 32-byte digest key on disk.
	spillFastTag byte = 0x00
	// spillSlowTag marks a variable-length BlockRef.MapKey fallback key on disk.
	spillSlowTag byte = 0x01
	// spillFastKeyLen is the encoded byte length of a canonical fast key.
	spillFastKeyLen = 1 + 4 + 32
	// spillBlockTargetBytes is the target uncompressed payload size per spill block.
	spillBlockTargetBytes = 2 << 10
	// spillMaxRuns is the run fanout threshold that triggers a k-way compaction.
	spillMaxRuns = 6
	// spillTierRatio triggers size-tiered compaction when a newer run reaches 1/ratio of its predecessor.
	spillTierRatio = 4
	// spillEntryOverheadBytes is the conservative RAM charge per fast map entry.
	spillEntryOverheadBytes = 80
	// spillMinHotBytes is the minimum in-memory hot buffer retained after metadata accounting.
	spillMinHotBytes = 2048
	// spillBloomBitsPerKey is the Bloom filter sizing when metadata budget allows.
	spillBloomBitsPerKey = 10
	// spillBloomProbes is the number of double-hashed bit probes per Bloom lookup.
	spillBloomProbes = 7
)

// spillCRC32CTable is the Castagnoli table used to integrity-check every spill block.
var spillCRC32CTable = crc32.MakeTable(crc32.Castagnoli)

// spillFastKey stores a standard 32-byte block reference inline without heap
// pointers so Go's GC skips scanning the hot visited map.
type spillFastKey struct {
	// hashType is the hash algorithm identifier from Hash.HashType.
	hashType int32
	// digest is the 32-byte hash digest.
	digest [32]byte
}

// spillBlockMeta describes one CRC-checked sorted data block inside a spill run.
type spillBlockMeta struct {
	// firstKey is the canonical key of the first entry in the block.
	firstKey []byte
	// offset is the byte offset of the block frame inside the run file.
	offset int64
	// payloadLen is the byte length of the entry payload before the trailing CRC32C.
	payloadLen uint32
}

// spillRun describes one immutable sorted temporary spill file on disk.
type spillRun struct {
	// path is the temporary file path on disk.
	path string
	// fileBytes is the exact byte length of the file when written.
	fileBytes int64
	// entries is the count of distinct keys stored in the run.
	entries int
	// index holds one sparse entry per sorted block in ascending firstKey order.
	index []spillBlockMeta
	// bloom is an optional exact-negative filter; a positive always verifies on disk.
	bloom []byte
	// metaBytes is the estimated RAM retained by index and bloom.
	metaBytes int64
}

// spillEntry holds one canonical key and its bitwise-OR type mask.
type spillEntry struct {
	// key is the canonical encoded fast or slow key.
	key []byte
	// mask holds bit 0 for untyped scan and bits 1..63 for typed visits.
	mask uint64
}

// spillStats reports spill traffic, compaction, and memory metadata counters.
type spillStats struct {
	// Flushes counts how many times the hot RAM buffer spilled to disk.
	Flushes uint64
	// Compactions counts how many k-way run merges ran.
	Compactions uint64
	// BytesWritten counts total bytes written across flushes and compactions.
	BytesWritten uint64
	// BytesRead counts total bytes read across lookups and compactions.
	BytesRead uint64
	// BlockReads counts CRC-checked spill blocks read from disk during lookups.
	BlockReads uint64
	// FileOpens counts spill run file opens during lookups.
	FileOpens uint64
	// BloomSkips counts run lookups avoided by exact-negative Bloom misses.
	BloomSkips uint64
	// BloomFalsePos counts Bloom positives that did not match an exact key in the block.
	BloomFalsePos uint64
	// DiskCurBytes is the current total size of active spill files on disk.
	DiskCurBytes int64
	// DiskPeakBytes is the peak total size of active spill files on disk.
	DiskPeakBytes int64
	// MetaBytes is the current RAM retained by run indexes and Bloom filters.
	MetaBytes int64
	// ActiveRuns is the current number of live spill run files.
	ActiveRuns int
}

// spillVisited implements refwalk.Visited with a fixed RAM budget and a
// temporary exact sorted-run spill index per pass. Every spill hit verifies
// the exact canonical key and type bitmask from CRC32C-checked disk blocks.
// Any I/O or integrity error latches failed and fails closed.
type spillVisited struct {
	// dir is the temporary directory holding this pass's spill files.
	dir string
	// ramBudgetBytes is the total RAM budget shared by hot entries and run metadata.
	ramBudgetBytes int64
	// hotFast holds buffered 32-byte refs and their type bitmasks.
	hotFast map[spillFastKey]uint64
	// hotSlow holds buffered non-32-byte or nil refs by BlockRef.MapKey.
	hotSlow map[string]uint64
	// hotBytes tracks estimated RAM bytes currently held in hotFast and hotSlow.
	hotBytes int64
	// bits maps each type name to its bitmask, with "" at bit 0.
	bits map[string]uint64
	// runs holds active immutable spill runs from oldest to newest.
	runs []*spillRun
	// nextRunID generates unique temporary filenames inside dir.
	nextRunID uint64
	// stats tracks spill I/O and metadata counters.
	stats spillStats
	// failed latches the first I/O or integrity error so all later calls fail closed.
	failed error
	// injectWriteErr optionally fails a spill write after injectAfterWrites flushes.
	injectWriteErr error
	// injectAfterWrites delays injectWriteErr for the given number of successful flushes.
	injectAfterWrites int
	// injectReadErr optionally fails the next spill block read.
	injectReadErr error
	// readBuf is a reusable single-goroutine scratch buffer for CRC-checked block reads.
	readBuf []byte
}

// newSpillVisited constructs a bounded-RAM exact spill Visited backed by dir.
func newSpillVisited(dir string, ramBudgetBytes int64) *spillVisited {
	if ramBudgetBytes < spillMinHotBytes {
		ramBudgetBytes = spillMinHotBytes
	}
	return &spillVisited{
		dir:            dir,
		ramBudgetBytes: ramBudgetBytes,
		hotFast:        make(map[spillFastKey]uint64),
		bits:           map[string]uint64{"": 1},
	}
}

// spillExtractFastKey extracts a pointer-free key for a standard 32-byte BlockRef.
func spillExtractFastKey(ref *block.BlockRef) (spillFastKey, bool) {
	// Require a 32-byte hash digest to pack into the inline key.
	h := ref.GetHash()
	if h == nil || len(h.GetHash()) != 32 {
		return spillFastKey{}, false
	}

	// Copy hash type and 32-byte digest into the value key.
	k := spillFastKey{hashType: int32(h.GetHashType())}
	copy(k.digest[:], h.GetHash())
	return k, true
}

// encodeSpillFastKey encodes a standard 32-byte key into its canonical sortable form.
func encodeSpillFastKey(k spillFastKey) []byte {
	// Pack the fast tag, big-endian hash type, and 32-byte digest.
	buf := make([]byte, spillFastKeyLen)
	buf[0] = spillFastTag
	binary.BigEndian.PutUint32(buf[1:5], uint32(k.hashType))
	copy(buf[5:], k.digest[:])
	return buf
}

// encodeSpillSlowKey encodes a fallback BlockRef.MapKey into its canonical sortable form.
func encodeSpillSlowKey(mk string) []byte {
	// Pack the slow tag, big-endian length prefix, and fallback MapKey.
	buf := make([]byte, 1+4+len(mk))
	buf[0] = spillSlowTag
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(mk)))
	copy(buf[5:], mk)
	return buf
}

// encodeSpillRef encodes ref into its canonical sortable key bytes.
func encodeSpillRef(ref *block.BlockRef) []byte {
	if k, ok := spillExtractFastKey(ref); ok {
		return encodeSpillFastKey(k)
	}
	return encodeSpillSlowKey(ref.MapKey())
}

// spillBloomHashes computes two independent 64-bit hashes for double-hashing Bloom probes.
func spillBloomHashes(key []byte) (uint64, uint64) {
	// Mix all bytes with FNV-1a and a second rotated multiplier.
	const (
		offset1 uint64 = 14695981039346656037
		prime1  uint64 = 1099511628211
		offset2 uint64 = 0x9e3779b97f4a7c15
		prime2  uint64 = 0xbf58476d1ce4e5b9
	)
	h1 := offset1
	h2 := offset2
	for _, b := range key {
		h1 ^= uint64(b)
		h1 *= prime1
		h2 = (h2 ^ uint64(b)) * prime2
		h2 ^= h2 >> 31
	}
	if h2 == 0 {
		h2 = 1
	}
	return h1, h2
}

// spillBloomAdd sets all probe bits for key in bloom.
func spillBloomAdd(bloom []byte, key []byte) {
	bits := uint64(len(bloom)) * 8
	h1, h2 := spillBloomHashes(key)
	for i := range uint64(spillBloomProbes) {
		pos := (h1 + i*h2) % bits
		bloom[pos/8] |= 1 << (pos % 8)
	}
}

// spillBloomMayContain reports whether key might exist in bloom (zero false negatives).
func spillBloomMayContain(bloom []byte, key []byte) bool {
	// Treat an absent Bloom filter as a conservative pass to exact disk lookup.
	if len(bloom) == 0 {
		return true
	}
	bits := uint64(len(bloom)) * 8
	h1, h2 := spillBloomHashes(key)
	for i := range uint64(spillBloomProbes) {
		pos := (h1 + i*h2) % bits
		if bloom[pos/8]&(1<<(pos%8)) == 0 {
			return false
		}
	}
	return true
}

// failClosed latches err so all subsequent Visited operations abort cleanly.
func (v *spillVisited) failClosed(err error) error {
	if v.failed == nil && err != nil {
		v.failed = err
	}
	return v.failed
}

// hotLookup returns the type bitmask currently buffered in RAM for ref.
func (v *spillVisited) hotLookup(ref *block.BlockRef) uint64 {
	if k, ok := spillExtractFastKey(ref); ok {
		return v.hotFast[k]
	}
	if v.hotSlow == nil {
		return 0
	}
	return v.hotSlow[ref.MapKey()]
}

// hotLimit returns the current RAM ceiling available for hot entries.
func (v *spillVisited) hotLimit() int64 {
	rem := v.ramBudgetBytes - v.stats.MetaBytes
	if rem < spillMinHotBytes {
		return spillMinHotBytes
	}
	return rem
}

// Stats returns a snapshot of the spill index counters.
func (v *spillVisited) Stats() spillStats {
	st := v.stats
	st.ActiveRuns = len(v.runs)
	return st
}

// Close removes all temporary spill run files owned by this pass.
func (v *spillVisited) Close() error {
	var firstErr error
	for _, run := range v.runs {
		if err := os.Remove(run.path); err != nil && !os.IsNotExist(err) && firstErr == nil {
			firstErr = err
		}
	}
	v.runs = nil
	v.stats.DiskCurBytes = 0
	v.stats.MetaBytes = 0
	return firstErr
}

// Finished reports, for each key, whether a walk finished it. It checks RAM
// first, then batches remaining lookups in sorted key order against spilled runs.
func (v *spillVisited) Finished(ctx context.Context, keys []refwalk.VisitKey) ([]bool, error) {
	// Abort immediately on context cancellation or a prior fail-closed error.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if v.failed != nil {
		return nil, v.failed
	}

	// Check the in-memory hot buffer first and collect unresolved queries.
	out := make([]bool, len(keys))
	type queryItem struct {
		idx  int
		bit  uint64
		key  []byte
		mask uint64
	}
	var pending []queryItem
	for i, key := range keys {
		bit := v.bits[key.Type]
		if bit == 0 {
			continue
		}
		mask := v.hotLookup(key.Ref)
		if mask&bit != 0 {
			out[i] = true
			continue
		}
		if len(v.runs) > 0 {
			pending = append(pending, queryItem{
				idx:  i,
				bit:  bit,
				key:  encodeSpillRef(key.Ref),
				mask: mask,
			})
		}
	}
	if len(pending) == 0 {
		return out, nil
	}

	// Sort unresolved queries once by canonical key so each spill block is read at most once.
	slices.SortFunc(pending, func(a, b queryItem) int {
		return bytes.Compare(a.key, b.key)
	})

	// Probe runs from newest to oldest, stopping early once every query is resolved.
	for rIdx := len(v.runs) - 1; rIdx >= 0; rIdx-- {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		run := v.runs[rIdx]

		// Filter to still-unresolved queries that pass this run's exact-negative Bloom filter.
		var candidates []int
		for pIdx := range pending {
			if out[pending[pIdx].idx] {
				continue
			}
			if !spillBloomMayContain(run.bloom, pending[pIdx].key) {
				v.stats.BloomSkips++
				continue
			}
			candidates = append(candidates, pIdx)
		}
		if len(candidates) == 0 {
			continue
		}

		// Open the run file once for this batch and fail closed if lost or unreadable.
		f, err := os.Open(run.path)
		if err != nil {
			return nil, v.failClosed(errors.Wrap(err, "open spill run"))
		}
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return nil, v.failClosed(errors.Wrap(statErr, "stat spill run"))
		}
		if info.Size() != run.fileBytes {
			_ = f.Close()
			return nil, v.failClosed(errors.Errorf("spill run %s size %d != expected %d", run.path, info.Size(), run.fileBytes))
		}
		v.stats.FileOpens++

		// Walk candidate queries in sorted key order, reading each matching block at most once.
		var loadedBlockIdx = -1
		var loadedEntries []spillEntry
		for _, pIdx := range candidates {
			q := &pending[pIdx]
			bIdx := spillLocateBlock(run.index, q.key)
			if bIdx < 0 {
				if len(run.bloom) > 0 {
					v.stats.BloomFalsePos++
				}
				continue
			}
			if bIdx != loadedBlockIdx {
				entries, readErr := v.readSpillBlock(f, run.index[bIdx], &v.readBuf)
				if readErr != nil {
					_ = f.Close()
					return nil, v.failClosed(readErr)
				}
				loadedBlockIdx = bIdx
				loadedEntries = entries
				v.stats.BlockReads++
			}
			mask, found := spillSearchEntries(loadedEntries, q.key)
			if !found {
				if len(run.bloom) > 0 {
					v.stats.BloomFalsePos++
				}
				continue
			}
			q.mask |= mask
			if q.mask&q.bit != 0 {
				out[q.idx] = true
			}
		}
		if err := f.Close(); err != nil {
			return nil, v.failClosed(errors.Wrap(err, "close spill run"))
		}
	}
	return out, nil
}

// Finish records that a walk finished key, spilling the hot buffer to disk
// whenever the RAM budget is reached.
func (v *spillVisited) Finish(ctx context.Context, key refwalk.VisitKey) error {
	// Abort immediately on context cancellation or a prior fail-closed error.
	if err := ctx.Err(); err != nil {
		return err
	}
	if v.failed != nil {
		return v.failed
	}

	// Assign a stable bit for each type name up to 64 distinct types.
	bit, ok := v.bits[key.Type]
	if !ok {
		if len(v.bits) == 64 {
			return errors.Errorf("more than 64 block types, at %s", key.Type)
		}
		bit = 1 << len(v.bits)
		v.bits[key.Type] = bit
	}

	// Merge the type bit into the in-memory hot buffer and charge RAM for new keys.
	if k, ok := spillExtractFastKey(key.Ref); ok {
		if _, exists := v.hotFast[k]; !exists {
			v.hotBytes += spillEntryOverheadBytes
		}
		v.hotFast[k] |= bit
	} else {
		if v.hotSlow == nil {
			v.hotSlow = make(map[string]uint64)
		}
		mk := key.Ref.MapKey()
		if _, exists := v.hotSlow[mk]; !exists {
			v.hotBytes += spillEntryOverheadBytes + int64(len(mk))
		}
		v.hotSlow[mk] |= bit
	}

	// Spill the hot buffer to a sorted on-disk run when it reaches the RAM ceiling.
	if v.hotBytes >= v.hotLimit() {
		if err := v.flushHot(ctx); err != nil {
			return v.failClosed(err)
		}
	}
	return nil
}

// Reached reports whether a walk finished ref under a type, and whether one
// finished it by scanning.
func (v *spillVisited) Reached(ctx context.Context, ref *block.BlockRef) (typed, scanned bool, err error) {
	// Abort immediately on context cancellation or a prior fail-closed error.
	if err := ctx.Err(); err != nil {
		return false, false, err
	}
	if v.failed != nil {
		return false, false, v.failed
	}

	// Combine the hot mask with exact lookups in spilled runs until both bits are known.
	mask := v.hotLookup(ref)
	if mask&^1 != 0 && mask&1 != 0 {
		return true, true, nil
	}
	if len(v.runs) == 0 {
		return mask&^1 != 0, mask&1 != 0, nil
	}
	key := encodeSpillRef(ref)
	for rIdx := len(v.runs) - 1; rIdx >= 0; rIdx-- {
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		run := v.runs[rIdx]
		if !spillBloomMayContain(run.bloom, key) {
			v.stats.BloomSkips++
			continue
		}
		bIdx := spillLocateBlock(run.index, key)
		if bIdx < 0 {
			if len(run.bloom) > 0 {
				v.stats.BloomFalsePos++
			}
			continue
		}
		f, err := os.Open(run.path)
		if err != nil {
			return false, false, v.failClosed(errors.Wrap(err, "open spill run"))
		}
		info, statErr := f.Stat()
		if statErr != nil {
			_ = f.Close()
			return false, false, v.failClosed(errors.Wrap(statErr, "stat spill run"))
		}
		if info.Size() != run.fileBytes {
			_ = f.Close()
			return false, false, v.failClosed(errors.Errorf("spill run %s size %d != expected %d", run.path, info.Size(), run.fileBytes))
		}
		v.stats.FileOpens++
		entries, readErr := v.readSpillBlock(f, run.index[bIdx], &v.readBuf)
		closeErr := f.Close()
		if readErr != nil {
			return false, false, v.failClosed(readErr)
		}
		if closeErr != nil {
			return false, false, v.failClosed(errors.Wrap(closeErr, "close spill run"))
		}
		v.stats.BlockReads++
		if rMask, found := spillSearchEntries(entries, key); found {
			mask |= rMask
			if mask&^1 != 0 && mask&1 != 0 {
				return true, true, nil
			}
		} else if len(run.bloom) > 0 {
			v.stats.BloomFalsePos++
		}
	}
	return mask&^1 != 0, mask&1 != 0, nil
}

// flushHot sorts the buffered hot entries, writes a new immutable spill run,
// clears the hot maps, and compacts runs when the fanout reaches spillMaxRuns.
func (v *spillVisited) flushHot(ctx context.Context) error {
	// Honor fault injection for fail-closed write error testing.
	if v.injectWriteErr != nil {
		if v.injectAfterWrites <= 0 {
			return v.injectWriteErr
		}
		v.injectAfterWrites--
	}

	// Materialize and sort all buffered hot entries in canonical key order.
	entries := make([]spillEntry, 0, len(v.hotFast)+len(v.hotSlow))
	for k, mask := range v.hotFast {
		entries = append(entries, spillEntry{key: encodeSpillFastKey(k), mask: mask})
	}
	for mk, mask := range v.hotSlow {
		entries = append(entries, spillEntry{key: encodeSpillSlowKey(mk), mask: mask})
	}
	slices.SortFunc(entries, func(a, b spillEntry) int {
		return bytes.Compare(a.key, b.key)
	})

	// Write the sorted entries into a CRC-checked temporary run file.
	run, err := v.writeSpillRun(ctx, entries, v.stats.MetaBytes)
	if err != nil {
		return err
	}
	v.runs = append(v.runs, run)
	v.stats.Flushes++
	v.stats.DiskCurBytes += run.fileBytes
	if v.stats.DiskCurBytes > v.stats.DiskPeakBytes {
		v.stats.DiskPeakBytes = v.stats.DiskCurBytes
	}
	v.stats.MetaBytes += run.metaBytes

	// Reset the hot maps so heap memory is released back to the runtime.
	v.hotFast = make(map[spillFastKey]uint64)
	v.hotSlow = nil
	v.hotBytes = 0

	// Run size-tiered compaction to keep both write amplification and run fanout bounded.
	for {
		startIdx := v.pickCompactionStart()
		if startIdx < 0 {
			break
		}
		if err := v.compactRange(ctx, startIdx); err != nil {
			return err
		}
	}
	return nil
}

// writeSpillRun encodes sorted entries into a new CRC-checked run file.
func (v *spillVisited) writeSpillRun(ctx context.Context, entries []spillEntry, baseMetaBytes int64) (*spillRun, error) {
	// Create the new run file inside the pass temporary directory.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v.nextRunID++
	path := filepath.Join(v.dir, fmt.Sprintf("spill-run-%06d.bin", v.nextRunID))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, errors.Wrap(err, "create spill run")
	}

	// Size an optional Bloom filter only if metadata stays within half the RAM budget.
	bloomLen := max(64, (len(entries)*spillBloomBitsPerKey+7)/8)
	estBlocks := max(1, (len(entries)*45+spillBlockTargetBytes-1)/spillBlockTargetBytes)
	estIndexBytes := int64(estBlocks) * 96
	var bloom []byte
	if baseMetaBytes+estIndexBytes+int64(bloomLen) <= v.ramBudgetBytes/2 {
		bloom = make([]byte, bloomLen)
	}

	// Stream entries into fixed-target CRC-checked blocks and record sparse index entries.
	var (
		index    []spillBlockMeta
		payload  = make([]byte, 0, spillBlockTargetBytes+256)
		firstKey []byte
		offset   int64
		frameHdr [4]byte
		frameCRC [4]byte
	)
	flushBlock := func() error {
		if len(payload) == 0 {
			return nil
		}
		binary.LittleEndian.PutUint32(frameHdr[:], uint32(len(payload)))
		binary.LittleEndian.PutUint32(frameCRC[:], crc32.Checksum(payload, spillCRC32CTable))
		if _, werr := f.Write(frameHdr[:]); werr != nil {
			return errors.Wrap(werr, "write spill block header")
		}
		if _, werr := f.Write(payload); werr != nil {
			return errors.Wrap(werr, "write spill block payload")
		}
		if _, werr := f.Write(frameCRC[:]); werr != nil {
			return errors.Wrap(werr, "write spill block crc")
		}
		written := int64(4 + len(payload) + 4)
		v.stats.BytesWritten += uint64(written)
		index = append(index, spillBlockMeta{
			firstKey:   bytes.Clone(firstKey),
			offset:     offset,
			payloadLen: uint32(len(payload)),
		})
		offset += written
		payload = payload[:0]
		firstKey = nil
		return nil
	}

	var maskBuf [8]byte
	for _, e := range entries {
		if len(payload) > 0 && len(payload)+len(e.key)+8 > spillBlockTargetBytes {
			if err := flushBlock(); err != nil {
				_ = f.Close()
				_ = os.Remove(path)
				return nil, err
			}
		}
		if len(payload) == 0 {
			firstKey = e.key
		}
		if bloom != nil {
			spillBloomAdd(bloom, e.key)
		}
		payload = append(payload, e.key...)
		binary.LittleEndian.PutUint64(maskBuf[:], e.mask)
		payload = append(payload, maskBuf[:]...)
	}
	if err := flushBlock(); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return nil, errors.Wrap(err, "close new spill run")
	}

	// Compute the retained metadata byte footprint for this run.
	metaBytes := int64(len(bloom))
	for _, m := range index {
		metaBytes += int64(len(m.firstKey)) + 48
	}
	return &spillRun{
		path:      path,
		fileBytes: offset,
		entries:   len(entries),
		index:     index,
		bloom:     bloom,
		metaBytes: metaBytes,
	}, nil
}

// pickCompactionStart returns the starting run index for size-tiered compaction,
// or -1 when run sizes are well-tiered and below spillMaxRuns.
func (v *spillVisited) pickCompactionStart() int {
	// Compact the newest suffix whenever a newer run catches up to its predecessor's tier.
	n := len(v.runs)
	for i := n - 1; i > 0; i-- {
		if v.runs[i].entries*spillTierRatio >= v.runs[i-1].entries {
			return i - 1
		}
	}
	if n >= spillMaxRuns {
		return 0
	}
	return -1
}

// compactRange merges v.runs[startIdx:] into a single sorted, deduplicated
// run file using streaming block readers, bitwise-ORing masks for identical keys.
func (v *spillVisited) compactRange(ctx context.Context, startIdx int) error {
	// Open every run in v.runs[startIdx:] and validate its exact file size before merging.
	targetRuns := v.runs[startIdx:]
	type runCursor struct {
		run      *spillRun
		f        *os.File
		blockIdx int
		entries  []spillEntry
		entryIdx int
		done     bool
		buf      []byte
	}
	cursors := make([]*runCursor, 0, len(v.runs))
	closeAll := func() {
		for _, c := range cursors {
			if c.f != nil {
				_ = c.f.Close()
			}
		}
	}
	for _, run := range targetRuns {
		f, err := os.Open(run.path)
		if err != nil {
			closeAll()
			return errors.Wrap(err, "open spill run for compaction")
		}
		info, err := f.Stat()
		if err != nil {
			_ = f.Close()
			closeAll()
			return errors.Wrap(err, "stat spill run for compaction")
		}
		if info.Size() != run.fileBytes {
			_ = f.Close()
			closeAll()
			return errors.Errorf("compaction spill run %s size %d != expected %d", run.path, info.Size(), run.fileBytes)
		}
		c := &runCursor{run: run, f: f}
		if len(run.index) == 0 {
			c.done = true
		} else {
			ents, rerr := v.readSpillBlock(f, run.index[0], &c.buf)
			if rerr != nil {
				_ = f.Close()
				closeAll()
				return rerr
			}
			c.entries = ents
		}
		cursors = append(cursors, c)
	}
	defer closeAll()

	// Stream the k-way merge directly into a single compacted run file.
	v.nextRunID++
	outPath := filepath.Join(v.dir, fmt.Sprintf("spill-run-%06d.bin", v.nextRunID))
	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return errors.Wrap(err, "create compacted spill run")
	}

	// Estimate merged entry count and kept metadata to size the optional Bloom filter.
	var keptMetaBytes int64
	for _, run := range v.runs[:startIdx] {
		keptMetaBytes += run.metaBytes
	}
	totalEstEntries := 0
	for _, run := range targetRuns {
		totalEstEntries += run.entries
	}
	bloomLen := max(64, (totalEstEntries*spillBloomBitsPerKey+7)/8)
	estBlocks := max(1, (totalEstEntries*45+spillBlockTargetBytes-1)/spillBlockTargetBytes)
	estIndexBytes := int64(estBlocks) * 96
	var bloom []byte
	if keptMetaBytes+estIndexBytes+int64(bloomLen) <= v.ramBudgetBytes/2 {
		bloom = make([]byte, bloomLen)
	}

	var (
		index     []spillBlockMeta
		payload   = make([]byte, 0, spillBlockTargetBytes+256)
		firstKey  []byte
		offset    int64
		mergedCnt int
		frameHdr  [4]byte
		frameCRC  [4]byte
		maskBuf   [8]byte
	)
	flushBlock := func() error {
		if len(payload) == 0 {
			return nil
		}
		binary.LittleEndian.PutUint32(frameHdr[:], uint32(len(payload)))
		binary.LittleEndian.PutUint32(frameCRC[:], crc32.Checksum(payload, spillCRC32CTable))
		if _, werr := outFile.Write(frameHdr[:]); werr != nil {
			return errors.Wrap(werr, "write compacted block header")
		}
		if _, werr := outFile.Write(payload); werr != nil {
			return errors.Wrap(werr, "write compacted block payload")
		}
		if _, werr := outFile.Write(frameCRC[:]); werr != nil {
			return errors.Wrap(werr, "write compacted block crc")
		}
		written := int64(4 + len(payload) + 4)
		v.stats.BytesWritten += uint64(written)
		index = append(index, spillBlockMeta{
			firstKey:   bytes.Clone(firstKey),
			offset:     offset,
			payloadLen: uint32(len(payload)),
		})
		offset += written
		payload = payload[:0]
		firstKey = nil
		return nil
	}
	advance := func(c *runCursor) error {
		// Advance within the current block before loading the next block.
		c.entryIdx++
		if c.entryIdx < len(c.entries) {
			return nil
		}
		c.blockIdx++
		if c.blockIdx >= len(c.run.index) {
			c.done = true
			c.entries = nil
			return nil
		}

		// Read and decode the next CRC-checked block into this cursor's scratch buffer.
		ents, rerr := v.readSpillBlock(c.f, c.run.index[c.blockIdx], &c.buf)
		if rerr != nil {
			return rerr
		}
		c.entries = ents
		c.entryIdx = 0
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			_ = outFile.Close()
			_ = os.Remove(outPath)
			return err
		}
		var minKey []byte
		for _, c := range cursors {
			if c.done {
				continue
			}
			k := c.entries[c.entryIdx].key
			if minKey == nil || bytes.Compare(k, minKey) < 0 {
				minKey = k
			}
		}
		if minKey == nil {
			break
		}
		minKey = bytes.Clone(minKey)
		var mergedMask uint64
		for _, c := range cursors {
			if c.done {
				continue
			}
			if bytes.Equal(c.entries[c.entryIdx].key, minKey) {
				mergedMask |= c.entries[c.entryIdx].mask
				if err := advance(c); err != nil {
					_ = outFile.Close()
					_ = os.Remove(outPath)
					return err
				}
			}
		}
		if len(payload) > 0 && len(payload)+len(minKey)+8 > spillBlockTargetBytes {
			if err := flushBlock(); err != nil {
				_ = outFile.Close()
				_ = os.Remove(outPath)
				return err
			}
		}
		if len(payload) == 0 {
			firstKey = minKey
		}
		if bloom != nil {
			spillBloomAdd(bloom, minKey)
		}
		payload = append(payload, minKey...)
		binary.LittleEndian.PutUint64(maskBuf[:], mergedMask)
		payload = append(payload, maskBuf[:]...)
		mergedCnt++
	}
	if err := flushBlock(); err != nil {
		_ = outFile.Close()
		_ = os.Remove(outPath)
		return err
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(outPath)
		return errors.Wrap(err, "close compacted spill run")
	}

	// Swap in the compacted run and update disk and metadata accounting.
	closeAll()
	oldRuns := slices.Clone(targetRuns)
	metaBytes := int64(len(bloom))
	for _, m := range index {
		metaBytes += int64(len(m.firstKey)) + 48
	}

	// Replace the compacted suffix and remove superseded temporary run files.
	newRun := &spillRun{
		path:      outPath,
		fileBytes: offset,
		entries:   mergedCnt,
		index:     index,
		bloom:     bloom,
		metaBytes: metaBytes,
	}
	v.runs = append(v.runs[:startIdx], newRun)
	v.stats.Compactions++
	v.stats.DiskCurBytes += newRun.fileBytes
	if v.stats.DiskCurBytes > v.stats.DiskPeakBytes {
		v.stats.DiskPeakBytes = v.stats.DiskCurBytes
	}
	for _, old := range oldRuns {
		_ = os.Remove(old.path)
		v.stats.DiskCurBytes -= old.fileBytes
	}
	v.stats.MetaBytes = keptMetaBytes + newRun.metaBytes
	return nil
}

// readSpillBlock reads one framed block from f, verifies its length and CRC32C,
// and decodes all sorted entries inside it.
func (v *spillVisited) readSpillBlock(f *os.File, meta spillBlockMeta, scratch *[]byte) ([]spillEntry, error) {
	// Honor fault injection for fail-closed read error testing.
	if v.injectReadErr != nil {
		return nil, v.injectReadErr
	}

	// Read the full framed block at meta.offset into the caller's scratch buffer.
	frameSize := int(4 + meta.payloadLen + 4)
	if cap(*scratch) < frameSize {
		*scratch = make([]byte, frameSize)
	}
	buf := (*scratch)[:frameSize]
	n, err := f.ReadAt(buf, meta.offset)
	v.stats.BytesRead += uint64(n)
	if err != nil && err != io.EOF {
		return nil, errors.Wrap(err, "read spill block")
	}
	if n != frameSize {
		return nil, errors.Errorf("short spill block read: got %d, want %d", n, frameSize)
	}

	// Verify the stored payload length and Castagnoli CRC32C checksum.
	gotLen := binary.LittleEndian.Uint32(buf[:4])
	if gotLen != meta.payloadLen {
		return nil, errors.Errorf("spill block length mismatch: got %d, want %d", gotLen, meta.payloadLen)
	}
	payload := buf[4 : 4+meta.payloadLen]
	wantCRC := binary.LittleEndian.Uint32(buf[4+meta.payloadLen:])
	if gotCRC := crc32.Checksum(payload, spillCRC32CTable); gotCRC != wantCRC {
		return nil, errors.Errorf("spill block crc32c mismatch: got %08x, want %08x", gotCRC, wantCRC)
	}

	// Decode every canonical key and bitmask in the verified payload.
	entries := make([]spillEntry, 0, int(meta.payloadLen)/45+1)
	pos := 0
	for pos < len(payload) {
		tag := payload[pos]
		var keyLen int
		switch tag {
		case spillFastTag:
			keyLen = spillFastKeyLen
		case spillSlowTag:
			if pos+5 > len(payload) {
				return nil, errors.New("truncated slow spill key header")
			}
			keyLen = 5 + int(binary.BigEndian.Uint32(payload[pos+1:pos+5]))
		default:
			return nil, errors.Errorf("unknown spill entry tag %d", tag)
		}
		if pos+keyLen+8 > len(payload) {
			return nil, errors.New("truncated spill entry payload")
		}
		key := payload[pos : pos+keyLen]
		mask := binary.LittleEndian.Uint64(payload[pos+keyLen : pos+keyLen+8])
		entries = append(entries, spillEntry{key: key, mask: mask})
		pos += keyLen + 8
	}
	return entries, nil
}

// spillLocateBlock returns the index of the last block whose firstKey <= key,
// or -1 if key sorts before every block in index.
func spillLocateBlock(index []spillBlockMeta, key []byte) int {
	lo, hi := 0, len(index)
	for lo < hi {
		mid := lo + (hi-lo)/2
		if bytes.Compare(index[mid].firstKey, key) <= 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo - 1
}

// spillSearchEntries binary-searches sorted block entries for exact key equality.
func spillSearchEntries(entries []spillEntry, key []byte) (uint64, bool) {
	lo, hi := 0, len(entries)
	for lo < hi {
		mid := lo + (hi-lo)/2
		cmp := bytes.Compare(entries[mid].key, key)
		if cmp == 0 {
			return entries[mid].mask, true
		}
		if cmp < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return 0, false
}

var _ refwalk.Visited = (*spillVisited)(nil)
