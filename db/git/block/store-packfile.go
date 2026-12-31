package git_block

import (
	"bytes"
	"cmp"
	"container/list"
	"context"
	"crypto"
	"io"
	"slices"
	"time"

	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/format/idxfile"
	go_git_packfile "github.com/go-git/go-git/v6/plumbing/format/packfile"
	"github.com/go-git/go-git/v6/plumbing/hash"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
)

// packfileChunkPoolLimit bounds total decoded chunk bytes shared across all
// packfile readers in one Store at 32 MiB.
const packfileChunkPoolLimit = 32 << 20

// openPackReaderLimit bounds retained open packfile readers while all readers
// share packfileChunkPoolLimit via Store.packChunkPool, eliminating chunk
// thrashing on repositories with many incremental packfiles.
const openPackReaderLimit = 32

// PackfileWriter returns a writer that stores an incoming Git packfile.
//
// The pack streams into a chunked blob as it arrives, so the writer holds a
// few chunks, not the pack. Close indexes the stored blob by reading it back
// and attaches the pack under its checksum. A writer that fails before Close
// leaves only unreferenced blocks in the transaction. Writes run on a builder
// goroutine that owns the Store's transaction until Close returns, so the
// caller must not use the Store between PackfileWriter and Close.
func (r *Store) PackfileWriter() (io.WriteCloser, error) {
	// Require the packfile tree that will hold the pack.
	if r.packTree == nil {
		return nil, errors.New("packfile tree is unavailable")
	}
	opts, err := r.packBlobBuildOpts()
	if err != nil {
		return nil, err
	}

	// Build the pack blob under detached metadata while the caller writes.
	packCs := r.packTree.GetCursor().Detach(false)
	packCs.ClearAllRefs()
	pack := &Packfile{}
	packCs.SetBlock(pack, true)
	pr, pw := io.Pipe()
	w := &storePackfileWriter{store: r, opts: opts, packCs: packCs, pack: pack, pw: pw, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		pack.PackBlob, w.buildErr = blob.BuildBlobWithReader(r.ctx, pr, packCs.FollowSubBlock(1), opts)
		// Fail the caller's next Write instead of blocking it on a dead reader.
		_ = pr.CloseWithError(cmp.Or(w.buildErr, io.ErrClosedPipe))
	}()
	return w, nil
}

// ObjectPacks returns hashes of object packs in this store.
func (r *Store) ObjectPacks() ([]plumbing.Hash, error) {
	// Return no pack hashes when the Store has no packfile tree.
	if r.packTree == nil {
		return nil, nil
	}

	// Read the stored packfile hashes through the metadata iterator.
	out := make([]plumbing.Hash, 0)
	it := r.packTree.BlockIterate(r.ctx, nil, false, false)
	defer it.Close()
	for it.Next() {
		pack, err := unmarshalPackfileCursor(r.ctx, it.ValueCursor())
		if err != nil {
			return nil, err
		}
		h, err := FromHash(pack.GetPackHash())
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}

	// Report any failure while traversing the packfile metadata.
	if err := it.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteOldObjectPackAndIndex deletes an object pack and index if old enough.
func (r *Store) DeleteOldObjectPackAndIndex(ph plumbing.Hash, t time.Time) error {
	// Keep packfiles when the caller supplied an age threshold.
	if !t.IsZero() {
		return nil
	}
	// Release the cached reader, chunks, and metadata before deleting from packTree.
	if err := r.evictPackCacheEntry(ph); err != nil {
		return err
	}
	r.packIndexLoaded = false
	return r.packTree.Delete(r.ctx, slices.Clone(ph.Bytes()))
}

// evictPackCacheEntry closes any open reader for ph, forgets its pooled
// chunks, and removes ph from packCache and packOrder.
func (r *Store) evictPackCacheEntry(ph plumbing.Hash) error {
	// Return early when ph is not cached, otherwise close any open reader.
	entry := r.packCache[ph]
	if entry == nil {
		return nil
	}
	if entry.pack != nil {
		if err := entry.pack.Close(); err != nil {
			return err
		}
		r.packLRU.Remove(entry.recent)
		entry.pack = nil
		entry.recent = nil
	}

	// Forget pooled chunks and remove the entry from packCache and packOrder.
	r.packChunkPool.Forget(entry.poolKey)
	delete(r.packCache, ph)
	r.packOrder = slices.DeleteFunc(r.packOrder, func(e *storePackCacheEntry) bool {
		return e == entry
	})
	return nil
}

// ensurePackIndexLoaded scans packTree once per transaction to populate
// packCache and packOrder without opening any pack data readers.
func (r *Store) ensurePackIndexLoaded() error {
	// Skip scanning packTree once indexes for this transaction are loaded.
	if r.packIndexLoaded || r.packTree == nil {
		return nil
	}

	// Walk packTree once, reusing already-decoded indexes in packCache.
	it := r.packTree.BlockIterate(r.ctx, nil, false, false)
	defer it.Close()
	order := make([]*storePackCacheEntry, 0, len(r.packCache))
	for it.Next() {
		entry, err := r.packCacheEntry(it.ValueCursor())
		if err != nil {
			return err
		}
		order = append(order, entry)
	}
	if err := it.Err(); err != nil {
		return err
	}

	// Retain the decoded pack list for O(N_packs) memory-only probes.
	r.packOrder = order
	r.packIndexLoaded = true
	return nil
}

func (r *Store) lookupPackedObject(ot plumbing.ObjectType, h plumbing.Hash) (plumbing.EncodedObject, error) {
	// Load pack indexes once, then probe membership purely in memory.
	if r.packTree == nil {
		return nil, plumbing.ErrObjectNotFound
	}
	if err := r.ensurePackIndexLoaded(); err != nil {
		return nil, err
	}

	// Search decoded pack indexes in MRU order and open only the matching pack.
	for i, entry := range r.packOrder {
		contains, err := entry.idx.Contains(h)
		if err != nil {
			return nil, err
		}
		if !contains {
			continue
		}
		if i > 0 {
			copy(r.packOrder[1:i+1], r.packOrder[0:i])
			r.packOrder[0] = entry
		}
		pack, err := r.openPackfileReader(entry)
		if err != nil {
			return nil, err
		}
		obj, err := pack.Get(h)
		if err != nil {
			if err == plumbing.ErrObjectNotFound {
				continue
			}
			return nil, err
		}
		if ot != plumbing.AnyObject && ot != 0 && obj.Type() != ot {
			return nil, plumbing.ErrObjectNotFound
		}
		return obj, nil
	}
	return nil, plumbing.ErrObjectNotFound
}

func (r *Store) iterPackedObjects(ot plumbing.ObjectType, seen map[plumbing.Hash]struct{}) ([]plumbing.EncodedObject, error) {
	// Return no packed objects when the Store has no packfile tree.
	if r.packTree == nil {
		return nil, nil
	}

	// Collect objects from the stored packfiles.
	out := make([]plumbing.EncodedObject, 0)
	it := r.packTree.BlockIterate(r.ctx, nil, false, false)
	defer it.Close()
	for it.Next() {
		pack, err := r.buildPackfileReader(it.ValueCursor())
		if err != nil {
			return nil, err
		}
		packIter, err := pack.GetByType(ot)
		if err != nil {
			return nil, err
		}
		err = packIter.ForEach(func(obj plumbing.EncodedObject) error {
			// Ignore packed Git objects already encountered in another storage location.
			h := obj.Hash()
			if _, ok := seen[h]; ok {
				return nil
			}

			// Retain each newly encountered packed Git object.
			seen[h] = struct{}{}
			out = append(out, obj)
			return nil
		})
		packIter.Close()
		if err != nil {
			return nil, err
		}
	}

	// Report any failure while traversing the packfile metadata.
	if err := it.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// buildPackfileReader returns a reader for the pack whose metadata block is at cs.
func (r *Store) buildPackfileReader(cs *block.Cursor) (*go_git_packfile.Packfile, error) {
	entry, err := r.packCacheEntry(cs)
	if err != nil {
		return nil, err
	}
	return r.openPackfileReader(entry)
}

// openPackfileReader retains a bounded set of open pack data readers.
func (r *Store) openPackfileReader(entry *storePackCacheEntry) (*go_git_packfile.Packfile, error) {
	// Reuse an open reader and mark it as recently used.
	if entry.pack != nil {
		r.packLRU.MoveToFront(entry.recent)
		return entry.pack, nil
	}

	// Load the pack's metadata block, which nothing before the first read of the
	// pack's data needs.
	if entry.dataCursor == nil {
		if _, err := unmarshalPackfileCursor(r.ctx, entry.metaCursor); err != nil {
			return nil, err
		}
		entry.dataCursor = entry.metaCursor.FollowSubBlock(1)
	}

	// Attach the shared chunk pool, object cache, and decoded index to a new reader.
	file, err := NewPackfileFileWithPool(r.ctx, "pack-"+entry.hash.String()+".pack", entry.dataCursor, r.packChunkPool, entry.poolKey)
	if err != nil {
		return nil, err
	}
	packReader := go_git_packfile.NewPackfile(
		file,
		go_git_packfile.WithIdx(entry.idx),
		go_git_packfile.WithCache(r.objectCache),
		go_git_packfile.WithObjectIDSize(entry.hash.Size()),
	)
	entry.pack = packReader
	entry.recent = r.packLRU.PushFront(entry)

	// Close the least recently used data reader when the retained set is full.
	if r.packLRU.Len() > openPackReaderLimit {
		oldest := r.packLRU.Back()
		old := oldest.Value.(*storePackCacheEntry)
		closeErr := old.pack.Close()
		old.pack = nil
		r.packLRU.Remove(oldest)
		old.recent = nil
		if closeErr != nil {
			return nil, closeErr
		}
	}
	return packReader, nil
}

// packCacheEntry returns the Store's entry for the pack whose metadata block is
// at cs. It takes the index from sharedPackIndexes when it can, and then reads
// no block of the pack.
func (r *Store) packCacheEntry(cs *block.Cursor) (*storePackCacheEntry, error) {
	// Look up a stored pack by its ref. A pack this transaction wrote or changed
	// has no ref that names its content yet.
	var key block.RefKey
	ref := cs.GetRef()
	stored := !cs.IsDirty() && !ref.GetEmpty()
	if stored {
		key = ref.Key()
		if idx := sharedPackIndexes.get(key); idx != nil {
			return r.addPackCacheEntry(idx.PackfileChecksum, idx, cs), nil
		}
	}

	// Read a stored pack through a detached cursor, so that the Store's own
	// cursors do not retain the data of every pack it only indexes.
	readCursor := cs
	if stored {
		readCursor = cs.DetachTransaction()
	}
	pack, err := unmarshalPackfileCursor(r.ctx, readCursor)
	if err != nil {
		return nil, err
	}
	packHash, err := FromHash(pack.GetPackHash())
	if err != nil {
		return nil, err
	}
	if entry := r.packCache[packHash]; entry != nil {
		return entry, nil
	}

	// Decode the index without materializing its backing blob.
	idxReader, err := NewPackfileFile(r.ctx, "idx-"+packHash.String()+".idx", readCursor.FollowSubBlock(2))
	if err != nil {
		return nil, err
	}
	defer idxReader.Close()
	idx := idxfile.NewMemoryIndex(packHash.Size())
	if err := idxfile.NewDecoder(idxReader, hash.New(crypto.SHA1)).Decode(idx); err != nil {
		return nil, err
	}

	// Share the index of a stored pack. A later hit takes the pack's hash from
	// the index, so leave out one that names a different pack.
	if stored && idx.PackfileChecksum == packHash {
		sharedPackIndexes.put(key, idx)
	}
	return r.addPackCacheEntry(packHash, idx, cs), nil
}

// addPackCacheEntry returns the Store's entry for the pack named packHash,
// adding one with idx and the metadata cursor cs when there is none.
func (r *Store) addPackCacheEntry(packHash plumbing.Hash, idx *idxfile.MemoryIndex, cs *block.Cursor) *storePackCacheEntry {
	// Keep the entry whose reader and chunks may already be open.
	if entry := r.packCache[packHash]; entry != nil {
		return entry
	}

	// Give the new entry its own chunk-pool owner ID.
	r.nextPackPoolKey++
	entry := &storePackCacheEntry{
		hash:       packHash,
		poolKey:    r.nextPackPoolKey,
		metaCursor: cs,
		idx:        idx,
	}
	r.packCache[packHash] = entry
	return entry
}

func (r *Store) packBlobBuildOpts() (*blob.BuildBlobOpts, error) {
	// Prepare the object store chunker for packfile blobs.
	if r.root.EncodedObjectStore == nil {
		r.root.EncodedObjectStore = &EncodedObjectStore{}
	}
	chunkerArgs, err := r.root.EncodedObjectStore.getOrGenerateChunkerArgs()
	if err != nil {
		return nil, err
	}
	return &blob.BuildBlobOpts{ChunkerArgs: chunkerArgs}, nil
}

func unmarshalPackfileCursor(ctx context.Context, cs *block.Cursor) (*Packfile, error) {
	// Decode the cursor and require a packfile metadata block.
	packi, err := cs.Unmarshal(ctx, NewPackfileBlock)
	if err != nil {
		return nil, err
	}
	pack, ok := packi.(*Packfile)
	if !ok {
		return nil, block.ErrUnexpectedType
	}
	return pack, nil
}

func clearBlobChunkerArgs(bl *blob.Blob) {
	if ci := bl.GetChunkIndex(); ci.SizeVT() != 0 {
		ci.ChunkerArgs = nil
	}
}

// storePackfileWriter streams one incoming pack into the Store.
type storePackfileWriter struct {
	store  *Store
	opts   *blob.BuildBlobOpts
	packCs *block.Cursor
	pack   *Packfile
	// pw feeds the builder goroutine, which closes done when the pack blob is
	// built or has failed with buildErr.
	pw       *io.PipeWriter
	done     chan struct{}
	buildErr error
}

// storePackCacheEntry keeps an index while its data reader enters and leaves the LRU.
type storePackCacheEntry struct {
	// hash identifies the pack and its blobs.
	hash plumbing.Hash
	// poolKey identifies this pack's chunks inside Store.packChunkPool.
	poolKey uint64
	// metaCursor points to the pack's metadata block, which may not be loaded.
	metaCursor *block.Cursor
	// dataCursor points to the pack's blob sub-block once a reader has opened,
	// so reopens skip the metadata block.
	dataCursor *block.Cursor
	// idx remains available after the data reader is evicted.
	idx *idxfile.MemoryIndex
	// pack is the open data reader, when retained.
	pack *go_git_packfile.Packfile
	// recent locates pack in the open reader LRU.
	recent *list.Element
}

// Write passes p to the pack blob builder.
func (w *storePackfileWriter) Write(p []byte) (int, error) {
	return w.pw.Write(p)
}

// Close finishes the pack blob, indexes it and attaches it to the Store.
func (w *storePackfileWriter) Close() error {
	// End the stream and wait for the builder to release the transaction.
	_ = w.pw.Close()
	<-w.done
	if w.buildErr != nil {
		return w.buildErr
	}
	if err := w.store.ctx.Err(); err != nil {
		return err
	}
	if w.pack.GetPackBlob().GetTotalSize() == 0 {
		return go_git_packfile.ErrEmptyPackfile
	}
	clearBlobChunkerArgs(w.pack.PackBlob)

	// Index the stored pack through a seekable reader: the parser rereads
	// objects from the blob instead of holding them.
	idx, err := w.indexPack()
	if err != nil {
		return err
	}
	var idxBuf bytes.Buffer
	if err := idxfile.Encode(&idxBuf, hash.New(crypto.SHA1), idx); err != nil {
		return err
	}

	// Read the pack checksum and object count from the index.
	r := w.store
	packHash := idx.PackfileChecksum
	packStoreHash, err := NewHash(packHash)
	if err != nil {
		return err
	}
	count, err := idx.Count()
	if err != nil {
		return err
	}

	// Fill the metadata from the index and the stored sizes.
	w.pack.PackHash = packStoreHash
	w.pack.ObjectCount = uint64(count) //nolint:gosec
	w.pack.PackSize = w.pack.GetPackBlob().GetTotalSize()
	w.pack.IdxSize = uint64(idxBuf.Len()) //nolint:gosec

	// Store the index blob beside the pack.
	w.pack.IdxBlob, err = blob.BuildBlob(
		r.ctx,
		int64(idxBuf.Len()),
		&idxBuf,
		w.packCs.FollowSubBlock(2),
		w.opts,
	)
	if err != nil {
		return err
	}
	clearBlobChunkerArgs(w.pack.IdxBlob)
	if err := w.pack.Validate(); err != nil {
		return err
	}

	// Discard any cached reader, chunks, and index for a replaced pack.
	if err := r.evictPackCacheEntry(packHash); err != nil {
		return err
	}
	r.packIndexLoaded = false

	// Attach the complete pack under its checksum. A pack without its index
	// would make every object lookup in the repository fail.
	return r.packTree.SetCursorAtKey(r.ctx, slices.Clone(packHash.Bytes()), w.packCs, false)
}

// indexPack parses the stored pack blob and returns its object index.
func (w *storePackfileWriter) indexPack() (*idxfile.MemoryIndex, error) {
	// Open the stored blob as a seekable pack file.
	file, err := NewPackfileFile(w.store.ctx, "pack-incoming.pack", w.packCs.FollowSubBlock(1))
	if err != nil {
		return nil, err
	}
	defer file.Close()

	// Scan the pack, letting the index writer observe each object.
	idxWriter := &idxfile.Writer{}
	parser := go_git_packfile.NewParser(file, go_git_packfile.WithScannerObservers(idxWriter))
	if _, err := parser.Parse(); err != nil {
		return nil, err
	}
	return idxWriter.Index()
}

// _ is a type assertion
var (
	_ storer.PackfileWriter     = (*Store)(nil)
	_ storer.PackedObjectStorer = (*Store)(nil)
)
