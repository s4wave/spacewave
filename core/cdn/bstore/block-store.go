package cdn_bstore

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/cdn"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/net/hash"
)

// CdnBlockStore is a read-only block.StoreOps backed by the public Spacewave
// CDN. Reads are served by a packfile_store.PackfileStore fed by an anonymous
// HTTP Range opener. Writes return ErrReadOnly. The cached root pointer is
// refreshed lazily when the TTL expires or Invalidate is called.
type CdnBlockStore struct {
	opts     Options
	root     *RootPointerFetcher
	opener   packfile_store.Opener
	memCache *memIndexCache
	pfs      *packfile_store.PackfileStore

	decodedBlocks *block.DecodedBlockCache

	// bcast guards pointer, decoded-cache, writeback, and shutdown state.
	bcast broadcast.Broadcast
	// closed prevents a fetched root pointer from publishing after Close.
	closed          bool
	pointer         *cdn.CdnRootPointer
	pointerTime     time.Time
	pointerEpoch    uint64
	writebackTarget block.StoreOps
	pointerLoad     *rootPointerLoad
	// loadSeq numbers the root pointer fetches started, and fetchedSeq is the
	// number of the latest one that succeeded, fetchedAt when it ended. A miss
	// is final only against a fetch that began after its read did.
	loadSeq, fetchedSeq uint64
	fetchedAt           time.Time
}

// missRefreshInterval is how long a successful root pointer fetch confirms
// misses after it ends, so sequential misses, as from a reader whose blocks
// the Space does not hold, cost at most one fetch per interval.
const missRefreshInterval = time.Second

// rootPointerLoad is one root pointer fetch that concurrent readers share.
type rootPointerLoad struct {
	// seq numbers the fetch among those the store started.
	seq  uint64
	done chan struct{}
	ptr  *cdn.CdnRootPointer
	err  error
}

// NewCdnBlockStore constructs a new CdnBlockStore. The pointer is fetched
// lazily on the first read; pass a pre-populated pointer via SetPointer if
// the caller already has one.
func NewCdnBlockStore(opts Options) (*CdnBlockStore, error) {
	// Validate CDN configuration and select dependencies.
	if opts.CdnBaseURL == "" {
		return nil, errors.New("cdn bstore: CdnBaseURL required")
	}
	if opts.SpaceID == "" {
		return nil, errors.New("cdn bstore: SpaceID required")
	}
	cli := opts.HttpClient
	if cli == nil {
		cli = http.DefaultClient
	}

	// Configure index caching and the anonymous packfile opener.
	cache := opts.IndexCache
	var memCache *memIndexCache
	if cache == nil {
		memCache = newMemIndexCache()
		cache = memCache
	}
	opener := NewAnonymousOpener(cli, opts.CdnBaseURL, opts.SpaceID)
	pfs := packfile_store.NewPackfileStore(opener, cache)

	// Allocate the decoded-block cache.
	decodedBlocks := block.NewDecodedBlockCache()

	// Assemble the CDN block store.
	return &CdnBlockStore{
		opts:          opts,
		root:          NewRootPointerFetcher(cli, RootPointerBaseURL(opts.CdnBaseURL, opts.RootPointerBaseURL), opts.SpaceID, NewPointerTrust(opts.SpaceID, opts.CheckpointSigners)),
		opener:        opener,
		memCache:      memCache,
		pfs:           pfs,
		decodedBlocks: decodedBlocks,
	}, nil
}

// GetID returns the block store id; CDN block stores use the Space ULID
// verbatim because the mount is 1:1 with a Space.
func (s *CdnBlockStore) GetID() string {
	return s.opts.SpaceID
}

// GetHashType returns the preferred block hash type.
func (s *CdnBlockStore) GetHashType() hash.HashType {
	return s.pfs.GetHashType()
}

// GetSupportedFeatures returns the native feature bitset.
func (s *CdnBlockStore) GetSupportedFeatures() block.StoreFeature {
	return 0
}

// GetDecodedBlockCache returns the lifecycle-owned decoded-block cache.
func (s *CdnBlockStore) GetDecodedBlockCache() *block.DecodedBlockCache {
	return s.decodedBlocks
}

// ReclaimStorage returns zero: the CDN block store is read-only.
func (s *CdnBlockStore) ReclaimStorage(context.Context, bstore.ReclaimFence) (time.Time, error) {
	return time.Time{}, nil
}

// BeginReadOperation returns the CDN block store as the scoped read handle.
func (s *CdnBlockStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// Close fences root publication, then cancels pack transport work and releases
// the decoded-block cache.
func (s *CdnBlockStore) Close() {
	// Fence CDN root publication before closing pack transport.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore repeated shutdown of the CDN block store.
		if s.closed {
			return
		}

		// Clear the CDN pointer and writeback state under the broadcast lock.
		s.closed = true
		if s.memCache != nil {
			s.memCache.reset()
		}
		s.pointer = nil
		s.pointerTime = time.Time{}
		s.pointerEpoch++
		s.writebackTarget = nil

		// Release the decoded-block cache and notify store waiters.
		if s.decodedBlocks != nil {
			s.decodedBlocks.Close()
			s.decodedBlocks = nil
		}
		broadcast()
	})

	// Cancel packfile transport work after root publication is fenced.
	s.pfs.Close()
}

// SetWriteback enables local co-block persistence through the underlying
// packfile store.
func (s *CdnBlockStore) SetWriteback(ctx context.Context, target block.StoreOps, windowBytes int64) {
	configured := false
	s.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
		if s.closed {
			return
		}
		s.writebackTarget = target
		configured = true
		broadcastFn()
	})
	if !configured {
		return
	}
	s.pfs.SetWriteback(ctx, target, windowBytes)
}

// SetRangeCacheMaxBytes sets the resident range-cache budget per pack reader.
func (s *CdnBlockStore) SetRangeCacheMaxBytes(maxBytes int64) {
	s.pfs.SetRangeCacheMaxBytes(maxBytes)
}

// SnapshotStats returns the store's pack reads from the CDN, among them the
// range reads in flight and the bytes fetched.
func (s *CdnBlockStore) SnapshotStats() packfile_store.PackfileStoreStats {
	return s.pfs.SnapshotStats()
}

// SetStatsChangedCallback sets the one callback invoked after the store's
// stats change, replacing any earlier one.
func (s *CdnBlockStore) SetStatsChangedCallback(fn func()) {
	s.pfs.SetStatsChangedCallback(fn)
}

// GetBlock reads a block by reference, refreshing the pointer if needed. A
// miss is confirmed against a fresh pointer, as withCurrentManifest describes.
func (s *CdnBlockStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Serve a current decoded-cache hit when available.
	if data, ok, err := s.getCurrentCachedBlock(ctx, ref); err != nil || ok {
		return data, ok, err
	}

	// Read the block through the current CDN manifest.
	var data []byte
	var found bool
	err := s.withCurrentManifest(ctx, func() (bool, error) {
		var err error
		data, found, err = s.pfs.GetBlock(ctx, ref)
		return !found, err
	})
	return data, found, err
}

// GetStoredBlock serves the block without refs because this store keeps
// block bytes without their refs.
func (s *CdnBlockStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return block.GetBlockWithoutRefs(ctx, s, ref)
}

// GetBlockExists checks if a block exists, confirming a miss against a fresh
// pointer.
func (s *CdnBlockStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	var found bool
	err := s.withCurrentManifest(ctx, func() (bool, error) {
		var err error
		found, err = s.pfs.GetBlockExists(ctx, ref)
		return !found, err
	})
	return found, err
}

// GetBlockExistsBatch checks whether each block exists, confirming any miss
// against a fresh pointer.
func (s *CdnBlockStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	var found []bool
	err := s.withCurrentManifest(ctx, func() (bool, error) {
		var err error
		found, err = s.pfs.GetBlockExistsBatch(ctx, refs)
		return slices.Contains(found, false), err
	})
	return found, err
}

// StatBlock returns block metadata without reading the data, confirming a
// miss against a fresh pointer.
func (s *CdnBlockStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	var stat *block.BlockStat
	err := s.withCurrentManifest(ctx, func() (bool, error) {
		var err error
		stat, err = s.pfs.StatBlock(ctx, ref)
		return stat == nil, err
	})
	return stat, err
}

// PutBlock is not supported on an anonymous CDN block store.
func (s *CdnBlockStore) PutBlock(_ context.Context, _ []byte, _ *block.PutOpts) (*block.BlockRef, bool, error) {
	return nil, false, block_store.ErrReadOnly
}

// PutBlockBatch is not supported on an anonymous CDN block store.
func (s *CdnBlockStore) PutBlockBatch(_ context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	return nil, block_store.ErrReadOnly
}

// RmBlock is not supported on an anonymous CDN block store.
func (s *CdnBlockStore) RmBlock(_ context.Context, _ *block.BlockRef) error {
	return block_store.ErrReadOnly
}

// Sync reports always-durable: the CDN block store holds no buffered writes.
func (s *CdnBlockStore) Sync(_ context.Context) (bool, error) {
	return true, nil
}

// Pointer returns the currently-cached root pointer without triggering a
// refresh. Returns nil if no pointer has been fetched yet.
func (s *CdnBlockStore) Pointer() *cdn.CdnRootPointer {
	var ptr *cdn.CdnRootPointer
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ptr = s.pointer
	})
	return ptr
}

// Refresh forces a re-fetch of the root pointer and updates the manifest.
// Returns the new pointer (nil if the CDN Space is empty).
func (s *CdnBlockStore) Refresh(ctx context.Context) (*cdn.CdnRootPointer, error) {
	return s.loadPointer(ctx)
}

// WaitPointer blocks until the cached root pointer differs from prev and
// returns it.
func (s *CdnBlockStore) WaitPointer(ctx context.Context, prev *cdn.CdnRootPointer) (*cdn.CdnRootPointer, error) {
	return waitPointerChange(ctx, &s.bcast, prev, func() (*cdn.CdnRootPointer, bool) {
		return s.pointer, s.closed
	})
}

// Invalidate drops the cached pointer so the next read re-fetches.
func (s *CdnBlockStore) Invalidate() {
	s.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
		// Keep a closed CDN block store invalidated.
		if s.closed {
			return
		}

		// Discard cached indexes, decoded blocks, and the current CDN manifest.
		if s.memCache != nil {
			s.memCache.reset()
		}
		s.invalidateDecodedBlocks(context.Background())
		s.pfs.UpdateManifest(nil)

		// Publish the empty pointer state and notify CDN readers.
		s.pointer = nil
		s.pointerTime = time.Time{}
		s.pointerEpoch++
		broadcastFn()
	})
}

// SetPointer replaces the cached pointer without issuing a network request,
// once the store's pointer trust admits it. Callers use it after receiving a
// CDN root-change signal on an external channel.
func (s *CdnBlockStore) SetPointer(ptr *cdn.CdnRootPointer) error {
	// Admit the pointer before it replaces the manifest.
	if err := s.root.Trust().Admit(ptr); err != nil {
		return err
	}

	// Publish the admitted pointer.
	if _, published := s.setPointer(context.Background(), ptr); !published {
		return packfile_store.ErrPackfileStoreClosed
	}
	return nil
}

// Trust returns the store's pointer trust, or nil when it reads every
// pointer unverified.
func (s *CdnBlockStore) Trust() *PointerTrust {
	return s.root.Trust()
}

// EnsureDecodedBlockCacheFresh refreshes pointer state before decoded cache reads.
func (s *CdnBlockStore) EnsureDecodedBlockCacheFresh(ctx context.Context) error {
	// Decoded cache hits can otherwise bypass ensurePointer entirely. Keep CDN
	// pointer TTL freshness in CdnBlockStore, before any decoded object reuse.
	_, _, err := s.ensurePointer(ctx)
	return err
}

func (s *CdnBlockStore) setPointer(ctx context.Context, ptr *cdn.CdnRootPointer) (uint64, bool) {
	// Publish the CDN pointer and capture its resulting epoch.
	var epoch uint64
	var published bool
	s.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
		// Reject root publication after the CDN block store closes.
		if s.closed {
			return
		}

		// Refresh the fetch time without replacing an unchanged CDN manifest.
		if (ptr == nil && s.pointer == nil) ||
			(ptr != nil && s.pointer != nil && ptr.EqualVT(s.pointer)) {
			s.pointer = ptr
			s.pointerTime = time.Now()
			epoch = s.pointerEpoch
			published = true
			return
		}

		// Discard cached pack indexes before replacing the CDN manifest.
		if s.memCache != nil {
			s.memCache.reset()
		}

		// Pointer, manifest, and decoded-cache epoch publish under one bcast lock.
		// Reads take the same lock while snapshotting the manifest so they cannot
		// pair an old pointer decision with a new manifest view.
		s.invalidateDecodedBlocks(ctx)
		if ptr == nil {
			s.pfs.UpdateManifest(nil)
		} else {
			s.pfs.UpdateManifest(ptr.GetPacks())
		}
		s.pointer = ptr
		s.pointerTime = time.Now()
		s.pointerEpoch++
		epoch = s.pointerEpoch
		published = true
		broadcastFn()
	})
	return epoch, published
}

// ensurePointer returns the cached pointer if fresh, otherwise refreshes.
// Returns nil, nil if the CDN Space has no content.
func (s *CdnBlockStore) ensurePointer(ctx context.Context) (*cdn.CdnRootPointer, uint64, error) {
	// Choose the freshness window for the cached CDN pointer.
	ttl := s.opts.PointerTTL
	if ttl == 0 {
		ttl = DefaultPointerTTL
	}

	// Snapshot the cached CDN pointer and its publication epoch.
	var cached *cdn.CdnRootPointer
	var fetchedAt time.Time
	var epoch uint64
	var closed bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		closed = s.closed
		cached = s.pointer
		fetchedAt = s.pointerTime
		epoch = s.pointerEpoch
	})

	// Return a fresh CDN pointer or report store shutdown.
	if closed {
		return nil, 0, packfile_store.ErrPackfileStoreClosed
	}
	if !fetchedAt.IsZero() && (ttl < 0 || time.Since(fetchedAt) < ttl) {
		return cached, epoch, nil
	}

	// Fetch the expired CDN pointer and capture its publication epoch. While
	// the CDN is unreachable, serve the last fetched manifest.
	ptr, err := s.loadPointer(ctx)
	if err != nil {
		ptr, err = s.stalePointer(ctx, cached, err)
		if err != nil {
			return nil, 0, err
		}
	}
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		epoch = s.pointerEpoch
	})
	return ptr, epoch, nil
}

// loadPointer folds concurrent refreshes onto one root-pointer request.
func (s *CdnBlockStore) loadPointer(ctx context.Context) (*cdn.CdnRootPointer, error) {
	for {
		// Join the active CDN pointer request or become its leader.
		var load *rootPointerLoad
		var leader bool
		var storeChanged <-chan struct{}
		s.bcast.HoldLock(func(_ func(), wait func() <-chan struct{}) {
			if s.closed {
				return
			}
			load = s.pointerLoad
			if load == nil {
				s.loadSeq++
				load = &rootPointerLoad{seq: s.loadSeq, done: make(chan struct{})}
				s.pointerLoad = load
				leader = true
			}
			storeChanged = wait()
		})
		if load == nil {
			return nil, packfile_store.ErrPackfileStoreClosed
		}

		// Wait for the shared CDN request, allowing canceled leaders to be replaced.
		if !leader {
		waitForLoad:
			for {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-load.done:
					if errors.Is(load.err, context.Canceled) || errors.Is(load.err, context.DeadlineExceeded) {
						break waitForLoad
					}
					return load.ptr, load.err
				case <-storeChanged:
					var closed bool
					s.bcast.HoldLock(func(_ func(), wait func() <-chan struct{}) {
						closed = s.closed
						storeChanged = wait()
					})
					if closed {
						return nil, packfile_store.ErrPackfileStoreClosed
					}
				}
			}
			continue
		}

		// Before the first fetch, raise the pointer trust's floor to the stored
		// pointer, so a restarted reader refuses a pointer older than one it
		// read before. A stored pointer the trust refuses leaves the floor, and
		// a failed restore fails this request, so the next one retries it.
		prev := s.Pointer()
		var err error
		if prev == nil {
			err = restorePointerFloor(ctx, s.root.Trust(), s.opts.PointerStore)
		}

		// Fetch, publish, and store the CDN pointer for the shared request. The
		// stored pointer only serves later outages, so failing to store it
		// leaves this read unaffected.
		var ptr *cdn.CdnRootPointer
		if err == nil {
			ptr, err = s.root.Fetch(ctx)
		}
		if err == nil {
			if _, published := s.setPointer(ctx, ptr); !published {
				ptr = nil
				err = packfile_store.ErrPackfileStoreClosed
			} else if !ptr.EqualVT(prev) {
				_ = writeStoredPointer(ctx, s.opts.PointerStore, ptr)
			}
		}

		// Complete the shared CDN pointer request and wake its followers.
		s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			// Publish the CDN request result and release its waiting followers.
			load.ptr = ptr
			load.err = err
			if err == nil && load.seq > s.fetchedSeq {
				s.fetchedSeq, s.fetchedAt = load.seq, time.Now()
			}
			if s.pointerLoad == load {
				s.pointerLoad = nil
			}
			close(load.done)
			broadcast()
		})
		return ptr, err
	}
}

// withCurrentManifest runs read, which reports whether it missed, against the
// current manifest. A miss stands only against a root pointer fetched after
// the read began, or within missRefreshInterval: a manifest kept from an
// older pointer, such as the stale one served while fetches fail, can lack
// packs that the reader's own newer root names. So a miss fetches the pointer
// again, shared with every concurrent miss, and repeats the read once; when
// that fetch fails, its error replaces the miss. Hits never wait on a fetch,
// so a stale pointer still serves them while the CDN is unreachable.
func (s *CdnBlockStore) withCurrentManifest(ctx context.Context, read func() (bool, error)) error {
	// Read through the current manifest.
	after, miss, err := s.readCurrentManifest(ctx, read)
	if err != nil || !miss {
		return err
	}

	// Confirm the miss against a fresh pointer, then read again.
	if err := s.refreshAfter(ctx, after); err != nil {
		return err
	}
	_, _, err = s.readCurrentManifest(ctx, read)
	return err
}

// readCurrentManifest runs read until the manifest it read stays current. It
// returns the number of the last pointer fetch started before the read and
// whether the read missed.
func (s *CdnBlockStore) readCurrentManifest(ctx context.Context, read func() (bool, error)) (uint64, bool, error) {
	// Number the read after every pointer fetch already started.
	var after uint64
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		after = s.loadSeq
	})

	// Repeat the read while a new pointer replaces its manifest.
	for {
		_, epoch, err := s.ensurePointer(ctx)
		if err != nil {
			return after, false, err
		}
		miss, err := read()
		stale := false
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			stale = s.pointerEpoch != epoch
		})
		if !stale {
			return after, miss, err
		}
		if err := ctx.Err(); err != nil {
			return after, false, err
		}
	}
}

// refreshAfter returns once a root pointer fetch numbered after after has
// succeeded, or one that ended within missRefreshInterval, and returns the
// failed fetch's error otherwise. A fetch already in flight that began before
// the read is waited out first, since its success also confirms the miss.
func (s *CdnBlockStore) refreshAfter(ctx context.Context, after uint64) error {
	for {
		// A recent or later successful fetch already confirms the manifest.
		var fresh bool
		var earlier *rootPointerLoad
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			fresh = s.fetchedSeq > after || (s.fetchedSeq != 0 && time.Since(s.fetchedAt) < missRefreshInterval)
			if load := s.pointerLoad; load != nil && load.seq <= after {
				earlier = load
			}
		})
		if fresh {
			return nil
		}

		// Wait out a fetch that began before the read, then check again.
		if earlier != nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-earlier.done:
			}
			continue
		}

		// Fetch the pointer, joining a concurrent miss's fetch. Fetches start
		// one at a time in order, so one in flight now began after the read.
		_, err := s.loadPointer(ctx)
		return err
	}
}

func (s *CdnBlockStore) getCurrentCachedBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Read the requested block from the local writeback store.
	data, found, err := s.getCachedBlock(ctx, ref)
	if err != nil || !found {
		return data, found, err
	}

	// Require the cached block to remain in the current CDN manifest. A miss
	// here falls through to GetBlock's own read, which confirms it.
	var exists bool
	_, _, err = s.readCurrentManifest(ctx, func() (bool, error) {
		var err error
		exists, err = s.pfs.GetBlockExists(ctx, ref)
		return false, err
	})
	if err != nil || !exists {
		return nil, false, err
	}
	return data, true, nil
}

func (s *CdnBlockStore) getCachedBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	target := s.getWritebackTarget()
	if target == nil {
		return nil, false, nil
	}
	return target.GetBlock(ctx, ref)
}

func (s *CdnBlockStore) invalidateDecodedBlocks(ctx context.Context) {
	if s.decodedBlocks == nil {
		return
	}

	// A CDN pointer swap replaces the manifest under the store. Decoded hits
	// must be equivalent to reading through the current manifest, not an older
	// CDN root that happened to decode the same ref earlier.
	s.decodedBlocks.InvalidateAll(ctx)
}

func (s *CdnBlockStore) getWritebackTarget() block.StoreOps {
	var target block.StoreOps
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		target = s.writebackTarget
	})
	return target
}

// _ is a type assertion
var _ block.StoreOps = (*CdnBlockStore)(nil)
