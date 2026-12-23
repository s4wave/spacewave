package packcopy

import (
	"context"
	"io"
	"math/rand/v2"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/packfile"
	"golang.org/x/sync/errgroup"
)

// KeyTail is the tail of a block's pack index key (packfile.BlockKey) that a
// pack index's h rows and HashPacks key blocks by.
type KeyTail [block.BlockDigestTailLen]byte

// KeyTailOf returns the tail of a pack index key, and false for a key shorter
// than a tail.
func KeyTailOf(key []byte) (KeyTail, bool) {
	var t KeyTail
	if len(key) < len(t) {
		return t, false
	}
	copy(t[:], key[len(key)-len(t):])
	return t, true
}

// hashPackLoc places one block's encoded value in a pack of a HashPacks.
type hashPackLoc struct {
	// off is the value's offset in the pack.
	off uint64
	// pack is the pack's index in HashPacks.keys.
	pack uint32
	// size is the value's length.
	size uint32
}

// HashPacks is a read-only Source over a directory of finalized packs that
// carry ids no pack index names, such as a host's fill cache, which a
// packahead Log writes under locally minted ids. It locates each block by
// its hash through the packs' own key indexes, which it reads once at open
// into a map from key tail to extent. A pack index names none of these
// packs, so a PackDir under a PackStore would find none of their blocks.
//
// It opens the packs through a PackDir, so every read is confined to the
// directory, read-only, and opens the file again. Only finalized packs,
// <seq>-<id>.pack, are listed: an .open tail is still being written. A key
// tail held by more than one pack keeps one location. Every read decodes the
// value as a block object and verifies its bytes against the ref; a block it
// does not place, a file removed or shortened since open, an undecodable
// value, bytes that fail the hash and any read error answer no block, so the
// next source reads it. Its blocks are read, not held, so they prove nothing
// about a target.
//
// The map costs about 64 bytes per block in memory, built once by reading
// each pack's index tail, and each read then costs one file open and one
// range read of the value.
type HashPacks struct {
	// dir serves the pack files.
	dir *PackDir
	// keys holds the object key of each pack whose index was read.
	keys []string
	// locs places each block by its key tail.
	locs map[KeyTail]hashPackLoc
	// unreadable counts the packs whose index could not be read at open.
	unreadable int
	// dups counts the index entries whose key tail another pack also held.
	dups int

	// hits counts the blocks served.
	hits atomic.Uint64
	// hitBytes counts their data bytes.
	hitBytes atomic.Uint64
	// errs counts the reads that failed, failed to decode or failed the
	// hash, and fell through.
	errs atomic.Uint64
}

// OpenHashPacks lists the finalized packs in dir and reads every pack's key
// index, reading up to reads indexes at once (GOMAXPROCS when reads < 1). A
// pack whose index cannot be read is counted as unreadable and skipped, so
// its blocks fall through to the next source. The caller closes it.
func OpenHashPacks(ctx context.Context, dir string, reads int) (*HashPacks, error) {
	// List the packs.
	pd, err := OpenPackDir(dir, "")
	if err != nil {
		return nil, err
	}
	type listed struct {
		key  string
		size int64
	}
	var packs []listed
	err = pd.ListObjects(ctx, "", "", func(key string, size int64) error {
		packs = append(packs, listed{key: key, size: size})
		return nil
	})
	if err != nil {
		_ = pd.Close()
		return nil, err
	}

	// Read each pack's index, placing its blocks as it completes.
	h := &HashPacks{dir: pd, locs: make(map[KeyTail]hashPackLoc)}
	var mtx sync.Mutex
	eg, ectx := errgroup.WithContext(ctx)
	if reads < 1 {
		reads = runtime.GOMAXPROCS(0)
	}
	eg.SetLimit(reads)
	for _, p := range packs {
		eg.Go(func() error {
			// Read the index, then place it under the lock, skipping
			// an unreadable pack.
			index, err := readPackIndex(ectx, pd, p.key, p.size)
			mtx.Lock()
			defer mtx.Unlock()
			if err != nil {
				if ectx.Err() != nil {
					return context.Cause(ectx)
				}
				h.unreadable++
				return nil
			}
			h.place(p.key, index)
			return nil
		})
	}
	if err := eg.Wait(); err != nil {
		_ = pd.Close()
		return nil, err
	}
	return h, nil
}

// readPackIndex reads the key index of the pack at key, of size bytes.
func readPackIndex(ctx context.Context, pd *PackDir, key string, size int64) ([]packIndexEntry, error) {
	// Open the pack's file.
	rc, err := pd.GetObject(ctx, "", key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	ra, ok := rc.(io.ReaderAt)
	if !ok || size < 0 {
		return nil, errors.Errorf("pack %s is not readable at offsets", key)
	}

	// Read its index, keeping each block's tail and extent.
	index, err := packfile.ReadIndex(ra, uint64(size))
	if err != nil {
		return nil, err
	}
	out := make([]packIndexEntry, 0, len(index))
	for _, ie := range index {
		tail, ok := KeyTailOf(ie.GetKey())
		if !ok || ie.GetSize() > uint64(^uint32(0)) || ie.GetOffset() > uint64(size) || ie.GetSize() > uint64(size)-ie.GetOffset() {
			return nil, errors.Errorf("pack %s entry of %d bytes at %d exceeds its bounds", key, ie.GetSize(), ie.GetOffset())
		}
		out = append(out, packIndexEntry{tail: tail, off: ie.GetOffset(), size: uint32(ie.GetSize())}) //nolint:gosec // bounded above.
	}
	return out, nil
}

// packIndexEntry is one block of a pack's key index.
type packIndexEntry struct {
	tail KeyTail
	off  uint64
	size uint32
}

// place adds a pack's blocks to the map. The caller holds the open's lock.
func (h *HashPacks) place(key string, index []packIndexEntry) {
	pack := uint32(len(h.keys)) //nolint:gosec // far fewer than 2^32 packs.
	h.keys = append(h.keys, key)
	for _, e := range index {
		if _, held := h.locs[e.tail]; held {
			h.dups++
			continue
		}
		h.locs[e.tail] = hashPackLoc{off: e.off, pack: pack, size: e.size}
	}
}

// Packs returns the packs whose index was read.
func (h *HashPacks) Packs() int { return len(h.keys) }

// Blocks returns the distinct blocks the packs place.
func (h *HashPacks) Blocks() int { return len(h.locs) }

// Unreadable returns the packs whose index could not be read at open.
func (h *HashPacks) Unreadable() int { return h.unreadable }

// Dups returns the index entries whose block another pack also held.
func (h *HashPacks) Dups() int { return h.dups }

// Holds reports whether the packs place the block with key tail tail, and
// the size of its encoded value, without reading it.
func (h *HashPacks) Holds(tail KeyTail) (size uint32, ok bool) {
	loc, ok := h.locs[tail]
	return loc.size, ok
}

// LocateBlocks reports the blocks the packs place.
func (h *HashPacks) LocateBlocks(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
	held := make([]bool, len(refs))
	for i, ref := range refs {
		if tail, ok := KeyTailOf(packfile.BlockKey(ref.GetHash())); ok {
			_, held[i] = h.Holds(tail)
		}
	}
	return held, nil
}

// SampleRefs returns the refs of up to n blocks from packs chosen at random,
// reading those packs' indexes again for the full keys the map does not keep.
// A key that does not parse as a hash is skipped.
func (h *HashPacks) SampleRefs(ctx context.Context, n int) ([]*block.BlockRef, error) {
	var refs []*block.BlockRef
	for _, pack := range rand.Perm(len(h.keys)) { //nolint:gosec // a sample draw, not a secret.
		// Read the pack's index with its full keys.
		if len(refs) >= n {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, context.Cause(ctx)
		}
		rc, err := h.dir.GetObject(ctx, "", h.keys[pack])
		if err != nil {
			continue
		}
		f, ok := rc.(*os.File)
		var index []*kvfile.IndexEntry
		if info, serr := f.Stat(); ok && serr == nil {
			index, err = packfile.ReadIndex(f, uint64(info.Size())) //nolint:gosec // a file size is not negative.
		}
		_ = rc.Close()
		if err != nil {
			continue
		}

		// Take a few blocks from each pack, so the sample spans packs.
		for _, i := range rand.Perm(len(index))[:min(len(index), max(n/64, 1), n-len(refs))] { //nolint:gosec // a sample draw, not a secret.
			hsh, err := packfile.ParseBlockKey(index[i].GetKey())
			if err == nil {
				refs = append(refs, block.NewBlockRef(hsh))
			}
		}
	}
	return refs, nil
}

// Hits returns the blocks served.
func (h *HashPacks) Hits() uint64 { return h.hits.Load() }

// HitBytes returns the data bytes of the blocks served.
func (h *HashPacks) HitBytes() uint64 { return h.hitBytes.Load() }

// Errors returns the reads that failed and fell through.
func (h *HashPacks) Errors() uint64 { return h.errs.Load() }

// Dir returns the PackDir, whose counts report the file reads.
func (h *HashPacks) Dir() *PackDir { return h.dir }

// Close releases the directory.
func (h *HashPacks) Close() error { return h.dir.Close() }

// IsLocal reports that the packs are on local disk.
func (h *HashPacks) IsLocal() bool { return true }

// GetStoredBlock reads and verifies one block, or answers none.
func (h *HashPacks) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Locate the block by its key tail. A ref without a hash has no key.
	tail, ok := KeyTailOf(packfile.BlockKey(ref.GetHash()))
	if !ok {
		return nil, nil
	}
	loc, ok := h.locs[tail]
	if !ok {
		return nil, nil
	}

	// Read the value. A missing or short file is a miss the PackDir counts.
	value, err := h.dir.GetObjectRange(ctx, "", h.keys[loc.pack], int64(loc.off), int(loc.size)) //nolint:gosec // bounded by the pack's size at open.
	if err != nil || len(value) != int(loc.size) {
		if ctx.Err() != nil {
			return nil, context.Cause(ctx)
		}
		if err != nil && !errors.Is(err, block_store_s3.ErrNotFound) {
			h.errs.Add(1)
			return nil, err
		}
		return nil, nil
	}

	// Decode it and check its bytes against the ref.
	stored, err := block.DecodeBlockObject(value)
	if err == nil {
		err = block.VerifyRead(ref, stored.Data, "")
	}
	if err != nil {
		h.errs.Add(1)
		return nil, nil
	}
	h.hits.Add(1)
	h.hitBytes.Add(uint64(len(stored.Data)))
	return stored, nil
}

// GetStoredBlockBatch reads the blocks the packs hold, answering every other
// ref with no block. A failed read answers its error.
func (h *HashPacks) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	for i, ref := range refs {
		stored, err := h.GetStoredBlock(ctx, ref)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := fn(i, stored, err); err != nil {
			return err
		}
	}
	return nil
}

// _ checks HashPacks is a local batch source.
var (
	_ BatchSource = (*HashPacks)(nil)
	_ LocalSource = (*HashPacks)(nil)
	_ Locator     = (*HashPacks)(nil)
)
