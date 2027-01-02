//go:build !tinygo

package block_store_s3

import (
	"bytes"
	"cmp"
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/bloom"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/identity"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/db/packfile/writer"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// batchConcurrency bounds the concurrent requests of one batch call.
const batchConcurrency = 16

const (
	// packDir holds the packfiles under the object prefix.
	packDir = "packs/"
	// entryDir holds one PackfileEntry per complete packfile.
	entryDir = "entries/"
)

const (
	// packPayloadBytes bounds the block bytes of a pack an upload builds at the
	// default ceiling. It is half the packfile ceiling, which leaves room for the refs, the index and
	// the encoding around the block data.
	packPayloadBytes = writer.DefaultMaxPackBytes / 2
	// packMaxBlocks bounds the blocks of a pack an upload builds. A pack of
	// packPayloadBytes holds it at blocks averaging 2 KiB, so the bytes bound
	// first. The packfile policy's smaller count is the wire limit of
	// Spacewave Cloud, which a bucket pack never crosses.
	packMaxBlocks = 16384
	// packUploads bounds the packs an upload writes at once. Each holds about
	// three copies of its blocks in memory while it writes.
	packUploads = 3
	// packLinger is how long a short pack of settled blocks waits for more.
	packLinger = 30 * time.Second
)

// ErrPackImmutable is returned when removing a block from a PackStore.
var ErrPackImmutable = errors.New("bucket packfiles do not remove blocks")

// PackStore is a block store on an S3-compatible bucket that writes each batch
// of blocks as one packfile, so small blocks cost one request per batch
// instead of one each.
//
// A packfile is the object {prefix}packs/{id}: a kvfile of block objects, the
// bytes and refs of each block, keyed by block hash. The object
// {prefix}entries/{id} holds its PackfileEntry with the bloom filter readers
// use to find the pack of a block. The entry is written after the packfile, so
// a listed entry identifies a complete packfile.
//
// Reads use the entries this store wrote or listed. The first read lists the
// entries, and a background routine lists them again every refresh interval,
// which finds the packfiles other writers added or merged since. A read that
// finds no block does not list: a block missing from every known packfile is
// missing, or in a packfile the next refresh finds. A read that finds a
// packfile deleted lists the entries at once.
//
// After each write a background routine merges small packfiles, as
// compact describes. Reclaim drops dead blocks when that saves money on the
// service's price list. A store that keeps its packs does neither, so no
// packfile it lists is ever rewritten or deleted, except by a tail merge.
//
// With a tail merge size set, a short upload batch merges into the newest
// packfile below that size, as mergeTail describes, so a store that keeps its
// packs does not gather one small packfile per trickle of writes.
type PackStore struct {
	// le is the logger.
	le *logrus.Entry
	// extentReads shares one range read among concurrent reads of a block
	// whose h row holds its extent.
	extentReads fetchGroup[*block.StoredBlock]
	// spans holds the bytes of subtree walks' reach reads for their next
	// reads.
	spans *spanBuffer
	// client stores the objects.
	client ObjectStore
	// bucket is the bucket holding the objects.
	bucket string
	// prefix precedes every object key.
	prefix string
	// pricing is the price list of the service holding the bucket.
	pricing *Pricing
	// batchGap is the widest gap a batch read spans, from the options or
	// pricing.
	batchGap int64
	// keepPacks stops compaction and reclaim.
	keepPacks bool
	// packs reads blocks from the known registered packfiles.
	packs *packfile_store.PackfileStore
	// held reads blocks from the known held packfiles, quarantined or
	// trashing, as the fallback of a read every registered pack misses. Nil
	// without an index.
	held *packfile_store.PackfileStore
	// holdMtx serializes the moves of the packs' sweep states, each a q/ row
	// write followed by the manifest move.
	holdMtx csync.Mutex
	// holdMoves counts the halves of the manifest moves setHolds made: odd
	// while one runs. A read that misses both manifests while it changed
	// reads again, since the pack may have moved between the two lookups.
	holdMoves atomic.Uint64
	// refresher lists the entries every refreshInterval once a read started it.
	refresher *routine.RoutineContainer
	// refreshInterval is the time between two listings of the refresher.
	refreshInterval time.Duration
	// soleWriter stops the refresher: no other writer adds packfiles.
	soleWriter bool
	// indexOnly keeps the store to the packs its index holds. See
	// PackStoreOptions.IndexOnly.
	indexOnly bool
	// exactReads makes the pack readers fetch only the bytes a miss needs.
	exactReads bool
	// readCache serves block extents before the bucket, or is nil.
	readCache RangeCache
	// reads counts the blocks read by where their bytes came from.
	reads readCounters
	// linger is how long a short upload batch waits for more blocks.
	linger time.Duration
	// maxPackBytes bounds one packfile a batch writes.
	maxPackBytes int64
	// mergeTailBytes is the packfile size below which a short batch merges
	// into the newest packfile, or zero to never merge.
	mergeTailBytes int64
	// index is the entry cache and block location index in the local KV, or
	// nil without one.
	index *packIndex
	// indexer indexes the listed packs in the background.
	indexer *routine.RoutineContainer
	// cleaner keeps the liveness index and chooses packs to clean, nil
	// without a writable index. RunCleaner runs it.
	cleaner *packCleaner
	// refreshOnce starts the refresher at the first read.
	refreshOnce sync.Once
	// loaded is set once the first load completed: the index's pack table, or
	// a listing without an index or with an empty one. From then on a miss
	// the index places nowhere is final.
	loaded atomic.Bool
	// loadedCh is closed once loaded is set.
	loadedCh chan struct{}
	// full is set once entries holds every known packfile. Until then, with an
	// index, entries holds the unindexed packs and the packs lookups located,
	// and the rest are read from the index on demand.
	full atomic.Bool

	// bcast guards entries, heldEntries and writes.
	bcast broadcast.Broadcast
	// entries are the known registered packfiles by id, packs' manifest.
	entries map[string]*packfile.PackfileEntry
	// heldEntries are the known held packfiles by id, held's manifest.
	heldEntries map[string]*packfile.PackfileEntry
	// writes counts the packfiles this store wrote.
	writes uint64

	// listMtx serializes entry listings.
	listMtx csync.Mutex
	// listings counts the entry listings started.
	listings atomic.Uint64
	// dropped counts the packfile entries listings dropped.
	dropped atomic.Uint64
	// compactMtx serializes tail merges and pack scans.
	compactMtx csync.Mutex
}

// DefaultRefreshInterval is the time between two listings of a PackStore's
// packfile entries. Each listing costs one request per thousand entries, so a
// minute bounds the cost of an idle reader while it finds another device's
// packfiles within the minute.
const DefaultRefreshInterval = time.Minute

// compactBackoff spaces the retries of a failed compaction pass.
var compactBackoff = &backoff.Backoff{
	BackoffKind: backoff.BackoffKind_BackoffKind_EXPONENTIAL,
	Exponential: &backoff.Exponential{
		InitialInterval: 1000,
		MaxInterval:     60000,
		Multiplier:      2,
	},
}

// NewPackStore builds a packfile block store on the bucket. opts may be nil.
// Close stops its compaction routine.
func NewPackStore(le *logrus.Entry, client ObjectStore, bucket, prefix string, opts *PackStoreOptions) *PackStore {
	// Price the bucket's service from its endpoint unless overridden.
	if opts == nil {
		opts = &PackStoreOptions{}
	}
	pricing := opts.Pricing
	if c, ok := client.(*Client); ok && pricing == nil {
		pricing = PricingForEndpoint(c.endpoint)
	}
	refresh := opts.RefreshInterval
	if refresh <= 0 {
		refresh = DefaultRefreshInterval
	}
	pricing = cmp.Or(pricing, awsPricing)
	s := &PackStore{
		le:        le,
		client:    client,
		bucket:    bucket,
		prefix:    prefix,
		pricing:   pricing,
		batchGap:  cmp.Or(opts.BatchGap, batchGap(pricing)),
		keepPacks: opts.KeepPacks,
		entries:   make(map[string]*packfile.PackfileEntry),
		loadedCh:  make(chan struct{}),

		heldEntries: make(map[string]*packfile.PackfileEntry),
		refresher: routine.NewRoutineContainerWithLogger(
			le.WithField("routine", "pack-refresh"),
			routine.WithRetry(compactBackoff),
		),
		refreshInterval: refresh,
		soleWriter:      opts.SoleWriter || (opts.IndexOnly && opts.Index != nil),
		indexOnly:       opts.IndexOnly && opts.Index != nil,
		exactReads:      opts.ExactReads,
		readCache:       opts.ReadCache,
		spans:           newSpanBuffer(readBatchBytes),
		linger:          cmp.Or(max(opts.Linger, 0), packLinger),
		mergeTailBytes:  max(opts.MergeTailBytes, 0),
		maxPackBytes:    cmp.Or(max(opts.MaxPackBytes, 0), writer.DefaultMaxPackBytes),
	}

	// Open the local index, which also keeps the index tail of each pack a
	// reader loaded, so a restart does not read those tails again.
	var tails packfile_store.IndexCache
	conf := &packfile_store.Config{ReadCacheBudget: block.SharedReadCacheBudget()}
	if opts.Index != nil {
		s.index = newPackIndex(opts.Index, opts.ReadOnlyIndex)
		tails = s.index
		conf.Locator = s.index
	}

	// Read blocks from the known packfiles within the shared cache budget,
	// and the held ones as the fallback, through every row held or not, so a
	// row identifying a registered or removed pack sends the held lookup to
	// every held filter rather than ending it.
	s.packs = packfile_store.NewPackfileStore(s.openPack, tails, conf)
	if s.index != nil {
		s.held = packfile_store.NewPackfileStore(s.openPack, tails, &packfile_store.Config{
			ReadCacheBudget: conf.ReadCacheBudget,
			Locator:         heldLocator{x: s.index},
		})
	}

	// The refresher starts at the first read.
	s.refresher.SetRoutine(s.runRefresh)

	// Locate blocks through the index and index the listed packs.
	if s.index != nil && !opts.ReadOnlyIndex {
		s.indexer = routine.NewRoutineContainerWithLogger(
			le.WithField("routine", "pack-index"),
			routine.WithRetry(compactBackoff),
		)
		s.indexer.SetRoutine(s.runIndexer)
		s.cleaner = newPackCleaner()
	}
	return s
}

// Close stops the refresh and the index's background writes, and releases the
// open packfile readers. The index's KV store is not touched once Close
// returns, so the caller may close it.
func (s *PackStore) Close() {
	// Stop the background routines, then release the readers.
	s.refresher.ClearContext()
	if s.indexer != nil {
		s.indexer.ClearContext()
	}
	if s.index != nil {
		s.index.closeTails()
	}
	s.packs.Close()
	if s.held != nil {
		s.held.Close()
	}
}

// GetHashType returns 0 to use the default hash type.
func (s *PackStore) GetHashType() hash.HashType {
	return 0
}

// GetSupportedFeatures returns the native feature bitmask for the store.
func (s *PackStore) GetSupportedFeatures() block.StoreFeature {
	return block.StoreFeature_STORE_FEATURE_UNKNOWN
}

// BeginReadOperation returns the store as the scoped read handle.
func (s *PackStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// PutBlock writes one block as its own packfile.
func (s *PackStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	// Build the block reference before writing its packfile.
	ref, err := block.BuildBlockRef(data, opts)
	if err != nil {
		return nil, false, err
	}

	// Write the block and its references through the batch packfile path.
	entry := &block.PutBatchEntry{Ref: ref, Data: data, Refs: opts.GetRefs(), RefsKnown: opts.GetRefsKnown()}
	if _, err := s.PutBlockBatch(ctx, []*block.PutBatchEntry{entry}); err != nil {
		return nil, false, err
	}
	return ref, false, nil
}

// GetBatchLimits returns the batch that fills a pack, so an upload writes few
// large packs instead of many small ones.
func (s *PackStore) GetBatchLimits() block.BatchLimits {
	blocks := max(int(int64(packMaxBlocks)*s.maxPackBytes/writer.DefaultMaxPackBytes), 1)
	return block.BatchLimits{Bytes: s.maxPackBytes / 2, Blocks: blocks, Workers: packUploads, Linger: s.linger}
}

// PutBlockBatch writes the batch as one packfile and its entry, or merges it
// into the newest small packfile, as mergeTail describes.
//
// A caller streaming a walk, such as packcopy, writes each batch in walk
// order, and a pack in graph order keeps the batch's trees in that order.
//
// The batch must fit one packfile: at most the store's MaxPackBytes.
// Tombstones are rejected. Every block is written again, so none is reported
// as existing.
func (s *PackStore) PutBlockBatch(ctx context.Context, batch []*block.PutBatchEntry) ([]bool, error) {
	// Reject tombstones before writing anything.
	for _, entry := range batch {
		if entry.Tombstone {
			return nil, ErrPackImmutable
		}
	}

	// Load the index's pack table first: a pack numbered before it loads
	// would take a number an indexed pack holds.
	if s.index != nil {
		if err := s.loadEntries(ctx); err != nil {
			return nil, err
		}
	}

	// Merge a short batch into the newest small packfile when one fits.
	if s.mergeTailBytes > 0 {
		merged, err := s.mergeTail(ctx, batch)
		if err != nil {
			return nil, err
		}
		if merged {
			return make([]bool, len(batch)), nil
		}
	}

	// Write the batch as one immutable packfile.
	i := 0
	entry, err := s.writePack(ctx, func() (*hash.Hash, *block.StoredBlock, error) {
		// Yield each batch block and reject tombstones.
		if i == len(batch) {
			return nil, nil, nil
		}
		entry := batch[i]
		i++
		return entry.Ref.GetHash(), &block.StoredBlock{Data: entry.Data, Refs: entry.Refs, RefsSource: block.ListedIf(entry.RefsKnown)}, nil
	})
	if err != nil || entry == nil {
		return nil, err
	}

	// List the written pack and wake its watchers.
	s.published(entry)
	return make([]bool, len(batch)), nil
}

// published lists a packfile this store wrote and wakes compaction watchers.
func (s *PackStore) published(entry *packfile.PackfileEntry) {
	s.updateEntries([]*packfile.PackfileEntry{entry}, nil)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.writes++
		broadcast()
	})
}

// writePack writes the blocks next yields as one packfile, laid out as
// SetPackGraphOrder chooses, then its entry. Returns nil when next yields no
// blocks.
//
// Invariant: the packfile holds exactly the blocks next yields, each once,
// whichever layout writes the packfile. A duplicate fails the write.
func (s *PackStore) writePack(ctx context.Context, next writer.BlockIterator) (*packfile.PackfileEntry, error) {
	// Choose the pack layout and prepare key/child accumulators.
	pack := writer.PackBlocks
	if packGraphOrder.Load() {
		pack = writer.PackGraph
	}
	var buf bytes.Buffer
	var keys, childKeys [][]byte
	ownKeys := make(map[string]struct{})
	seenChildren := make(map[string]struct{})

	// Pack the blocks in memory within the size limit.
	result, err := pack(&buf, func() (*hash.Hash, *block.StoredBlock, error) {
		h, b, err := next()
		if h != nil && s.index != nil {
			k := packfile.BlockKey(h)
			keys = append(keys, k)
			ownKeys[string(k)] = struct{}{}
			if b != nil {
				for _, ref := range b.Refs {
					if ref.GetEmpty() {
						continue
					}
					ck := packfile.BlockKey(ref.GetHash())
					cs := string(ck)
					if _, dup := seenChildren[cs]; !dup {
						seenChildren[cs] = struct{}{}
						childKeys = append(childKeys, ck)
					}
				}
			}
		}
		return h, b, err
	})
	if err != nil {
		return nil, err
	}
	if result.BlockCount == 0 {
		return nil, nil
	}
	if int64(buf.Len()) > s.maxPackBytes {
		return nil, errors.Errorf("packfile of %d bytes exceeds the %d byte limit", buf.Len(), s.maxPackBytes)
	}

	// Measure the new pack's external structure spread in one read snapshot.
	var spread uint32
	if s.index != nil && len(childKeys) > 0 {
		ext := childKeys[:0]
		for _, ck := range childKeys {
			if _, internal := ownKeys[string(ck)]; !internal {
				ext = append(ext, ck)
			}
		}
		if sp, err := s.index.measureSpread(ctx, ext, ""); err == nil {
			spread = sp
		}
	}

	// Name the packfile randomly: compaction and reclaim delete packfiles by id,
	// so an id derived from the blocks would let a rewrite of the same blocks
	// land on a packfile being deleted and leave its entry without a packfile.
	entry := &packfile.PackfileEntry{
		Id:                 identity.NewPackID(),
		BloomFilter:        result.BloomFilter,
		BloomFormatVersion: packfile.BloomFormatVersionV1,
		BlockCount:         result.BlockCount,
		SizeBytes:          result.BytesWritten,
		CreatedAt:          timestamppb.New(time.Now().UTC()),
	}
	if err := s.publishPackWithSpread(ctx, entry, buf.Bytes(), keys, spread); err != nil {
		return nil, err
	}
	return entry, nil
}

// PutPackFile uploads data, a finalized packfile another writer built, such
// as a local packahead pack, as it is under id, then its entry, then indexes
// its keys, and lists it as a packfile this store wrote. The keys and the
// bloom filter come from the pack's own index, so the entry describes the
// bytes uploaded. A retry after a failure writes the same objects again.
func (s *PackStore) PutPackFile(ctx context.Context, id string, data []byte) (*packfile.PackfileEntry, error) {
	// Check the pack's name and size, then read its keys from its index.
	if err := identity.ValidatePackID(id); err != nil {
		return nil, err
	}
	if int64(len(data)) > s.maxPackBytes {
		return nil, errors.Errorf("packfile of %d bytes exceeds the %d byte limit", len(data), s.maxPackBytes)
	}
	index, err := packfile.ReadIndex(bytes.NewReader(data), uint64(len(data)))
	if err != nil {
		return nil, errors.Wrap(err, "read packfile index")
	}
	if len(index) == 0 {
		return nil, errors.New("packfile holds no blocks")
	}

	// Build the entry's bloom filter from the keys.
	keys := make([][]byte, len(index))
	bf := writer.DefaultPolicy().NewBloomFilter(uint64(len(index)))
	for i, e := range index {
		keys[i] = e.GetKey()
		bf.Add(e.GetKey())
	}
	bloomBytes, err := bloom.NewBloom(bf).MarshalVT()
	if err != nil {
		return nil, err
	}

	// Load the pack table before numbering the pack, as PutBlockBatch does.
	if s.index != nil {
		if err := s.loadEntries(ctx); err != nil {
			return nil, err
		}
	}

	// Upload and index the pack, then list it.
	entry := &packfile.PackfileEntry{
		Id:                 id,
		BloomFilter:        bloomBytes,
		BloomFormatVersion: packfile.BloomFormatVersionV1,
		BlockCount:         uint64(len(index)),
		SizeBytes:          uint64(len(data)),
		CreatedAt:          timestamppb.New(time.Now().UTC()),
	}
	if err := s.publishPack(ctx, entry, data, keys); err != nil {
		return nil, err
	}
	s.published(entry)
	return entry, nil
}

// HasPackfile reports whether the store holds pack id registered: its entry
// listed and, with an index, every key indexed. A pack whose upload stopped
// before its keys were indexed reports false, so its writer uploads it again.
// A caller that hears true may drop its own copy, so a quarantined pack is
// lifted before the answer, and a trashing one fails the call, which keeps
// the caller's copy until the pack is restored.
func (s *PackStore) HasPackfile(ctx context.Context, id string) (bool, error) {
	// Load the entries, then check the index or the listing.
	if err := s.loadEntries(ctx); err != nil {
		return false, err
	}
	if s.index != nil {
		if !s.index.Indexed(id) {
			return false, nil
		}
		if state, ok := s.index.heldState(id); ok && state == PackRetiring {
			return false, nil
		}
		if s.index.isHeld(id) {
			if err := s.Lift(ctx, []string{id}); err != nil {
				return false, errors.Wrap(err, "claim a held pack")
			}
		}
		return true, nil
	}
	var listed bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		_, listed = s.entries[id]
	})
	return listed, nil
}

// publishPack uploads the packfile data, then its entry, so a listed entry
// identifies a complete packfile, then indexes keys with the entry, so the pack
// is found at once, and keeps its index tail, so its first read from the remote
// reads no tail.
func (s *PackStore) publishPack(ctx context.Context, entry *packfile.PackfileEntry, data []byte, keys [][]byte) error {
	return s.publishPackWithSpread(ctx, entry, data, keys, 0)
}

// publishPackWithSpread is publishPack with a precomputed spread hint for the
// pack's seeded l/ row.
func (s *PackStore) publishPackWithSpread(ctx context.Context, entry *packfile.PackfileEntry, data []byte, keys [][]byte, spread uint32) error {
	// Upload the packfile before the entry that lists it.
	entryData, err := entry.MarshalVT()
	if err != nil {
		return err
	}
	id := entry.GetId()
	if err := s.client.PutObject(ctx, s.bucket, s.prefix+packDir+id, data, "application/octet-stream"); err != nil {
		return errors.Wrap(err, "write packfile")
	}
	if err := s.client.PutObject(ctx, s.bucket, s.prefix+entryDir+id, entryData, "application/octet-stream"); err != nil {
		return errors.Wrap(err, "write packfile entry")
	}

	// Index the keys with the entry and the extents the pack's index tail
	// lists. A tail that does not read leaves rows of the pack alone.
	if s.index == nil {
		return nil
	}
	size := uint64(len(data))
	tail, err := packfile.ReadIndexTail(ctx, size, size, func(_ context.Context, off int64, length int) ([]byte, error) {
		return data[off : off+int64(length)], nil
	})
	if err != nil {
		tail = nil
	}
	if err := s.index.addWrittenSpread(ctx, entry, keys, tail, spread); err != nil {
		return errors.Wrap(err, "index packfile")
	}
	return nil
}

// GetBlock looks up a block in the store.
func (s *PackStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	stored, err := s.GetStoredBlock(ctx, ref)
	return stored.GetData(), stored != nil, err
}

// GetStoredBlock returns the block with its refs. Returns nil if the block is
// not found. A block only a held pack holds is read by the fallback, which
// lifts a quarantined pack.
func (s *PackStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	if ref.GetEmpty() {
		return nil, block.ErrEmptyBlockRef
	}
	for {
		// Try the block's extent, which takes one range read.
		moves := s.holdMoves.Load()
		stored, err := s.readExtent(ctx, ref)
		if stored != nil || err != nil {
			return stored, err
		}

		// Otherwise read it through the pack readers.
		err = s.lookup(ctx, []*block.BlockRef{ref}, func(placed []bool) (bool, error) {
			var err error
			stored, err = s.packs.GetStoredBlock(ctx, ref)
			return stored == nil && placed[0], err
		})
		if stored != nil {
			s.reads.packs.Add(1)
		}
		if err != nil || stored != nil {
			return stored, err
		}

		// A block every registered pack lacks may be in a held one. A miss
		// while a pack moved between the two reads again.
		stored, err = s.readHeld(ctx, ref)
		if err != nil || stored != nil || !s.movedSince(moves) {
			return stored, err
		}
	}
}

// readCounters are the running counts of ReadCounts.
type readCounters struct {
	// cached counts the read cache's verified answers.
	cached atomic.Uint64
	// cacheRejected counts its answers that failed the hash.
	cacheRejected atomic.Uint64
	// bucket counts the extent reads of the bucket.
	bucket atomic.Uint64
	// packs counts the reads through the pack readers.
	packs atomic.Uint64
	// batchBlocks counts the blocks ReadBatch read, and batchReads the range
	// reads it made for them.
	batchBlocks, batchReads atomic.Uint64
	// spanned counts the blocks cut from the span buffer's reach reads.
	spanned atomic.Uint64
	// bytes counts the bytes downloaded from the bucket by read mode.
	bytes [readModes]atomic.Uint64
	// fetches counts the pack readers' range reads by read mode.
	fetches [readModes]atomic.Uint64
	// latency times the range reads of the window, tail and extent modes.
	latency [readModes]rangeLatency
}

// downloaded counts n bytes downloaded from the bucket for mode.
func (r *readCounters) downloaded(mode readMode, n int) {
	if n > 0 {
		r.bytes[mode].Add(uint64(n)) //nolint:gosec // n is positive.
	}
}

// ReadCounts returns the store's block reads by where their bytes came from.
func (s *PackStore) ReadCounts() ReadCounts {
	return ReadCounts{
		Cached:        s.reads.cached.Load(),
		CacheRejected: s.reads.cacheRejected.Load(),
		Bucket:        s.reads.bucket.Load(),
		Packs:         s.reads.packs.Load(),
		BatchBlocks:   s.reads.batchBlocks.Load(),
		BatchReads:    s.reads.batchReads.Load(),
		Spanned:       s.reads.spanned.Load(),
		BatchBytes:    s.reads.bytes[readBatch].Load(),
		WindowBytes:   s.reads.bytes[readWindow].Load(),
		TailBytes:     s.reads.bytes[readTail].Load(),
		WindowFetches: s.reads.fetches[readWindow].Load(),
		TailFetches:   s.reads.fetches[readTail].Load(),
		WindowLatency: s.reads.latency[readWindow].snapshot(),
		TailLatency:   s.reads.latency[readTail].snapshot(),
		ExtentLatency: s.reads.latency[readExtent].snapshot(),
		ExtentBytes:   s.reads.bytes[readExtent].Load(),
		IndexBytes:    s.reads.bytes[readIndex].Load(),
		WholeBytes:    s.reads.bytes[readWhole].Load(),
		OtherBytes:    s.reads.bytes[readOther].Load(),
	}
}

// RangeCache holds copies of packs near this store. Only a block's bytes are
// read from it, never a pack's index or an answer about what the bucket holds: a
// copy can outlive or differ from the bucket, and the store's callers drop local
// blocks on what the bucket holds. The store checks the block's data against its
// hash, as it does for bytes from the bucket.
type RangeCache interface {
	// ReadCached reads the whole range of pack id, or reports false.
	ReadCached(ctx context.Context, id string, off int64, length int) ([]byte, bool)
}

// verifiedBlock decodes data and checks it holds the block.
func verifiedBlock(ref *block.BlockRef, data []byte) (*block.StoredBlock, error) {
	stored, err := block.DecodeBlockObject(data)
	if err != nil {
		return nil, err
	}
	if err := block.VerifyRead(ref, stored.Data, ""); err != nil {
		return nil, err
	}
	return stored, nil
}

// extentReadsOn turns on the extent read path of every PackStore. See
// SetIndexExtentReads.
var extentReadsOn atomic.Bool

func init() {
	extentReadsOn.Store(true)
	packGraphOrder.Store(os.Getenv("SPACEWAVE_PACK_GRAPH_ORDER") != "0")
}

// SetIndexExtentReads turns the extent read path of every PackStore on or
// off. On, a block whose index row holds its offset and size in its pack
// reads with one range read of the pack, without the pack's entry or index
// tail. Off, every read goes through the pack readers, as before the rows
// held extents.
func SetIndexExtentReads(on bool) {
	extentReadsOn.Store(on)
}

// packGraphOrder makes every PackStore write its packs in graph order while
// packGraphOrder is true. See SetPackGraphOrder.
var packGraphOrder atomic.Bool

// SetPackGraphOrder chooses how every PackStore lays out the packs it writes:
// uploads, compaction merges and tail merges. On, a pack holds its trees'
// structure blocks depth first and then their leaves, with each structure
// block's reach in its index entry, as writer.PackGraph describes, which is
// the default; off, a pack holds its blocks in the order its writer yields
// them, which for merges is key order. Either layout holds the same blocks,
// and a reader reads both. A process started with SPACEWAVE_PACK_GRAPH_ORDER=0
// starts with graph order off.
func SetPackGraphOrder(on bool) {
	packGraphOrder.Store(on)
}

// packExactReads makes the pack readers of every PackStore without
// ExactReads read exactly while packExactReads is true. See SetPackExactReads.
var packExactReads atomic.Bool

// SetPackExactReads turns exact reads on or off for the pack readers of every
// PackStore that does not set ExactReads, including the readers already open.
// On, a block the pack readers read fetches only its own bytes, which suits a
// bucket that bills each byte read over packs whose neighboring blocks are
// seldom read together. Off, the default mode, a read fetches a window of at
// least 1 MiB around the block. A pack's index tail reads the same either way.
func SetPackExactReads(on bool) {
	packExactReads.Store(on)
}

// readExtent reads the block with one range read of its pack when its h row
// holds its extent. It returns nil and no error when the row holds no extent,
// when the pack is missing, or when the bytes read do not hold the block: a row
// of a pack sharing its number may identify the wrong pack, and the lookup
// through the pack readers finds the right one. Any other failure of the read,
// such as a throttled or failed request, returns its error, because the pack
// readers would send the same bucket more and larger reads that fail the same
// way. Concurrent reads of one block share the range read, which runs until its
// last reader leaves, in the most urgent class of its readers.
func (s *PackStore) readExtent(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Find the extent.
	if s.index == nil || !extentReadsOn.Load() || ref.GetEmpty() {
		return nil, nil
	}
	key := packfile.BlockKey(ref.GetHash())
	id, off, size, ok, err := s.index.locateExtent(ctx, key)
	if err != nil || !ok {
		return nil, err
	}

	// Read and verify the block's bytes, once for every concurrent reader.
	return s.extentReads.do(ctx, string(key), func(ctx context.Context) (*block.StoredBlock, error) {
		// A cached copy saves the read. A faulty copy costs only that
		// read.
		if stored := s.cachedBlock(ctx, ref, id, off, size); stored != nil {
			return stored, nil
		}

		// Read the extent. A missing pack means the row identified the
		// wrong pack.
		start := time.Now()
		data, err := s.client.GetObjectRange(ctx, s.bucket, s.prefix+packDir+id, off, size)
		s.reads.latency[readExtent].observe(start)
		s.reads.downloaded(readExtent, len(data))
		if errors.Is(err, ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}

		// Bytes that do not hold the block also mean the wrong pack.
		stored, err := verifiedBlock(ref, data)
		if err != nil {
			return nil, nil
		}
		s.reads.bucket.Add(1)
		return stored, nil
	})
}

// cachedBlock returns the block from the read cache's copy of its extent, or
// nil when the cache holds no copy or a copy that does not hold the block.
func (s *PackStore) cachedBlock(ctx context.Context, ref *block.BlockRef, id string, off int64, size int) *block.StoredBlock {
	// Cut the block from a held span of a subtree walk's reach read.
	if data, ok := s.spans.read(id, off, size); ok {
		if stored, err := verifiedBlock(ref, bytes.Clone(data)); err == nil {
			s.reads.spanned.Add(1)
			return stored
		}
	}

	// Read the copy, if the cache holds one, and check it holds the block.
	if s.readCache == nil {
		return nil
	}
	data, ok := s.readCache.ReadCached(ctx, id, off, size)
	if !ok {
		return nil
	}
	stored, err := verifiedBlock(ref, data)
	if err != nil {
		s.reads.cacheRejected.Add(1)
		return nil
	}
	s.reads.cached.Add(1)
	return stored
}

// GetBlockExists checks the packfiles for the block.
func (s *PackStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	var exists bool
	err := s.lookup(ctx, []*block.BlockRef{ref}, func(placed []bool) (bool, error) {
		var err error
		exists, err = s.packs.GetBlockExists(ctx, ref)
		return !exists && placed[0], err
	})
	return exists, err
}

// GetBlockExistsBatch checks the packfiles for each block.
func (s *PackStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	var exists []bool
	err := s.lookup(ctx, refs, func(placed []bool) (bool, error) {
		// Probe the packs, then retry once a placed block is not found.
		var err error
		exists, err = s.packs.GetBlockExistsBatch(ctx, refs)
		if err != nil {
			return false, err
		}
		for i := range exists {
			if !exists[i] && placed[i] {
				return true, nil
			}
		}
		return false, nil
	})
	return exists, err
}

// StatBlock returns the block's metadata, or nil if the block is not found.
// A block only a held pack holds is found, and lifts the pack, as a read
// does.
func (s *PackStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	for {
		// Stat it in the registered packs.
		moves := s.holdMoves.Load()
		var stat *block.BlockStat
		err := s.lookup(ctx, []*block.BlockRef{ref}, func(placed []bool) (bool, error) {
			var err error
			stat, err = s.packs.StatBlock(ctx, ref)
			return stat == nil && placed[0], err
		})
		if err != nil || stat != nil {
			return stat, err
		}

		// Then in the held ones, again when a pack moved meanwhile.
		stat, err = s.statHeld(ctx, ref)
		if err != nil || stat != nil || !s.movedSince(moves) {
			return stat, err
		}
	}
}

// RmBlock returns ErrPackImmutable: packfiles are written once.
func (s *PackStore) RmBlock(context.Context, *block.BlockRef) error {
	return ErrPackImmutable
}

// Sync reports always-durable: each batch is written before PutBlockBatch
// returns.
func (s *PackStore) Sync(context.Context) (bool, error) {
	return true, nil
}

// lookup runs find against the known packfiles for refs, which the first lookup
// loads, and keeps them fresh.
//
// With an index, entries holds the unindexed packs, and lookup first publishes
// the packs the index places refs in, reading their entries from the index.
// find reports whether it missed a block the index placed: the placing row
// identifies a pack that is gone or lacks the block, which may sit in an older
// pack the row shadowed, so lookup publishes every entry and runs find again. A
// block the index places nowhere is in no indexed pack, and every unindexed
// pack is published, so that miss is final.
//
// When find reports a deleted packfile, lookup lists the entries, which drops
// the packfiles merged away and finds their merged packfile, and runs find
// again. It repeats while each listing drops a packfile, so a reader crosses
// any number of tail merges that replace its packfile while it lists, and stops
// when a listing drops none.
func (s *PackStore) lookup(ctx context.Context, refs []*block.BlockRef, find func(placed []bool) (bool, error)) error {
	if err := s.Preload(ctx); err != nil {
		return err
	}
	for {
		listed, dropped := s.listings.Load(), s.dropped.Load()
		placed, err := s.publishPlaced(ctx, refs)
		if err != nil {
			return err
		}
		missed, err := find(placed)
		if err == nil {
			if !missed || s.full.Load() {
				return nil
			}
			if err := s.loadAll(ctx); err != nil {
				return err
			}
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := s.listEntries(ctx, listed); err != nil {
			return err
		}
		if s.dropped.Load() == dropped {
			return err
		}
	}
}

// publishPlaced publishes the packs the index places refs in that entries
// lacks, reading their entries from the index, and reports which refs the
// index placed. It places none once entries is full or without an index.
func (s *PackStore) publishPlaced(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	// Locate the blocks.
	placed := make([]bool, len(refs))
	if s.index == nil || s.full.Load() {
		return placed, nil
	}
	keys := make([][]byte, len(refs))
	for i, ref := range refs {
		if h := ref.GetHash(); h.SizeVT() != 0 {
			keys[i] = packfile.BlockKey(h)
		}
	}
	ids, err := s.index.locate(ctx, keys, placed)
	if err != nil {
		return nil, err
	}

	// Read and publish the located packs entries lacks.
	var missing []string
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		seen := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			if _, dup := seen[id]; id == "" || dup || s.entries[id] != nil {
				continue
			}
			seen[id] = struct{}{}
			missing = append(missing, id)
		}
	})
	if len(missing) == 0 {
		return placed, nil
	}
	entries, err := s.index.readEntries(ctx, missing)
	if err != nil {
		return nil, err
	}
	s.updateEntries(entries, nil)
	return placed, nil
}

// loadAll publishes the entry of every pack the index's table holds, so
// entries is full: a lookup the index cannot answer, and the passes that
// choose among every pack, need them all. A store without an index is full
// once loaded.
func (s *PackStore) loadAll(ctx context.Context) error {
	// Load the table, then serialize with the listings.
	if err := s.loadEntries(ctx); err != nil || s.full.Load() || s.index == nil {
		return err
	}
	release, err := s.listMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if s.full.Load() {
		return nil
	}

	// Note the entries already published.
	start := time.Now()
	var known map[string]bool
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		known = make(map[string]bool, len(s.entries)+len(s.heldEntries))
		for id := range s.entries {
			known[id] = true
		}
		for id := range s.heldEntries {
			known[id] = true
		}
	})

	// Publish the others, a chunk at a time.
	var read int
	err = s.index.readAll(ctx, func(id string) bool { return known[id] }, func(entries []*packfile.PackfileEntry) {
		read += len(entries)
		s.updateEntries(entries, nil)
	})
	if err != nil {
		return err
	}

	// Mark the store full and log the load.
	s.full.Store(true)
	s.le.WithFields(logrus.Fields{
		"entries": read,
		"elapsed": time.Since(start).Round(time.Millisecond).String(),
	}).Info("loaded every packfile entry from the index")
	return nil
}

// Preload reads the index's pack table, or lists the entries when there is no
// index or its table is empty, and starts the refresher, as the first lookup
// would. A mount calls it in the background so the first read after a start,
// often a commit holding the writer, does not wait behind it. A lookup that
// arrives during the load waits for it rather than starting another. A failed
// load leaves nothing loaded, so the next caller loads again.
func (s *PackStore) Preload(ctx context.Context) error {
	if err := s.loadEntries(ctx); err != nil {
		return err
	}
	s.refreshOnce.Do(func() {
		if !s.soleWriter {
			s.refresher.SetContext(context.Background(), false)
		}
		if s.indexer != nil {
			s.indexer.SetContext(context.Background(), false)
		}
	})
	return nil
}

// loadEntries runs the first load unless one completed. A load waiting for
// the listing lock stops waiting once another load completes, so a lookup
// after a start does not wait behind the refresher's first listing, which
// takes the lock as soon as the pack table is read.
func (s *PackStore) loadEntries(ctx context.Context) error {
	for !s.loaded.Load() {
		listed := s.listings.Load()
		lockCtx, cancel := context.WithCancel(ctx)
		go func() {
			select {
			case <-s.loadedCh:
				cancel()
			case <-lockCtx.Done():
			}
		}()
		release, err := s.listMtx.Lock(lockCtx)
		cancel()
		if err != nil {
			if s.loaded.Load() {
				return nil
			}
			return err
		}
		if !s.loaded.Load() && s.listings.Load() == listed {
			err = s.listEntriesLocked(ctx)
		}
		release()
		if err != nil {
			return err
		}
	}
	return nil
}

// runRefresh lists the packfile entries every refreshInterval until ctx ends.
// The routine's backoff retries a failed listing.
func (s *PackStore) runRefresh(ctx context.Context) error {
	timer := time.NewTimer(s.refreshInterval)
	defer timer.Stop()
	for first := true; ; first = false {
		// A start from the cached entries lists at once.
		if !first || s.listings.Load() != 0 {
			select {
			case <-ctx.Done():
				return context.Canceled
			case <-timer.C:
			}
		}
		if err := s.listEntries(ctx, s.listings.Load()); err != nil {
			return err
		}
		timer.Reset(s.refreshInterval)
	}
}

// listEntries lists the packfile entries, reads the new ones, and drops the
// known ones the listing no longer holds, unless a listing started after the
// caller's count of listed already completed. Entries added while the listing
// runs are kept.
func (s *PackStore) listEntries(ctx context.Context, listed uint64) error {
	// Serialize packfile listings and skip a listing already completed.
	release, err := s.listMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if s.listings.Load() != listed {
		return nil
	}
	return s.listEntriesLocked(ctx)
}

// listEntriesLocked runs listEntries' listing. Call with listMtx held.
func (s *PackStore) listEntriesLocked(ctx context.Context) error {
	// Start from the index's pack table when it holds any pack, or always
	// when index-only, and list in the background: the table holds the packs
	// the last run knew. A table marked as missing packs, by
	// RequestPackListing or by a first listing that stopped partway, is
	// completed by a listing within this first load, so a lookup waits for
	// the packs the table lacks rather than miss them.
	first := !s.loaded.Load()
	var restored bool
	if s.index != nil && first {
		start := time.Now()
		packs, unindexed, err := s.index.load(ctx)
		if err != nil {
			return err
		}
		if packs != 0 || s.indexOnly {
			s.updateEntries(unindexed, nil)
			s.le.WithFields(logrus.Fields{
				"packs":     packs,
				"unindexed": len(unindexed),
				"elapsed":   time.Since(start).Round(time.Millisecond).String(),
			}).Info("loaded the pack index table")
			if restored, err = s.index.listRequested(ctx); err != nil {
				return err
			}
			if !restored {
				s.setLoaded()
				return nil
			}
		}
	}
	if s.indexOnly && !restored {
		return nil
	}
	s.listings.Add(1)

	// Snapshot the packs known before the listing starts: the published
	// entries, and with an index every pack its table holds, so the listing
	// reads only the entries of packs neither contains.
	var known map[string]bool
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		known = make(map[string]bool, len(s.entries)+len(s.heldEntries))
		for id := range s.entries {
			known[id] = true
		}
		for id := range s.heldEntries {
			known[id] = true
		}
	})
	if s.index != nil {
		s.index.eachPack(func(id string) { known[id] = true })
	}

	// List until a listing reads every new entry it contains. A tail merge
	// writes the merged entry before it deletes the replaced one, so an
	// entry that vanished after the listing means the listing predates the
	// merged entry and may miss it.
	read := make(map[string]*packfile.PackfileEntry)
	var ids map[string]bool
	for {
		var vanished bool
		var err error
		ids, vanished, err = s.listOnce(ctx, known, read)
		if err != nil {
			return err
		}
		if !vanished {
			break
		}
	}

	// Index the new entries the last listing holds.
	var entries []*packfile.PackfileEntry
	for id, entry := range read {
		if ids[id] {
			entries = append(entries, entry)
		}
	}
	filling := first && !restored && len(entries) != 0
	if s.index != nil {
		if err := s.indexListed(ctx, entries, filling); err != nil {
			return err
		}
	}

	// Publish them and drop the known entries the listing no longer holds.
	// The listing of a restored index drops none: its table is the record an
	// index-only store keeps, and a pack missing from one listing stays. Nor
	// does any listing drop a held pack: a trashed pack's objects leave the
	// listing before Remove checks them, and only Remove drops it.
	var removed []string
	for id := range known {
		if !ids[id] && !restored && (s.index == nil || !s.index.isHeld(id)) {
			removed = append(removed, id)
		}
	}
	s.updateEntries(entries, removed)

	// Clear the listing mark now that the listed packs are recorded.
	if s.index != nil && (restored || filling) {
		if err := s.index.clearListRequest(ctx); err != nil {
			return err
		}
	}
	if restored {
		s.le.WithField("added", len(entries)).Info("listed the packs a marked pack index lacked")
	}

	// Mark the entries loaded, and full after the first listing of every
	// entry: a restored index's listing read only the packs its table lacks.
	if first && !restored {
		s.full.Store(true)
	}
	s.setLoaded()
	return nil
}

// indexListed records the packs of entries in the index, in small batches. With
// filling set, entries are the first listing of an empty table, and the index
// is marked before the first batch: a start that finds packs in the table does
// not list, so a process stopped between batches would lose the rest of them.
//
// On an error it publishes the packs the index did record. The next listing
// reads only the entries the index lacks, so nothing else would publish them.
func (s *PackStore) indexListed(ctx context.Context, entries []*packfile.PackfileEntry, filling bool) error {
	// Mark the table as missing packs until all of them are recorded.
	if filling {
		if err := s.index.markListing(ctx); err != nil {
			return err
		}
	}

	// Record the packs.
	var err error
	for _, entry := range entries {
		if err = s.index.addListed(ctx, entry); err != nil {
			break
		}
	}
	if err == nil {
		err = s.index.flush(ctx)
	}
	if err == nil {
		return nil
	}

	// Publish the recorded packs beside the error.
	var recorded []*packfile.PackfileEntry
	for _, entry := range entries {
		if _, ok := s.index.packNum(entry.GetId()); ok {
			recorded = append(recorded, entry)
		}
	}
	s.updateEntries(recorded, nil)
	return err
}

// setLoaded marks the entries loaded and wakes the loads waiting for it.
// Call with listMtx held.
func (s *PackStore) setLoaded() {
	if s.loaded.CompareAndSwap(false, true) {
		close(s.loadedCh)
	}
}

// listOnce lists the packfile entries and reads each one neither known nor in
// read into read. It returns the listed ids, and whether a listed entry was
// deleted before it could be read.
func (s *PackStore) listOnce(ctx context.Context, known map[string]bool, read map[string]*packfile.PackfileEntry) (map[string]bool, bool, error) {
	// List packfile entries and identify the new ones.
	listed := make(map[string]bool, len(known))
	var ids []string
	dir := s.prefix + entryDir
	err := s.client.ListObjects(ctx, s.bucket, dir, func(key string, _ int64) error {
		id := strings.TrimPrefix(key, dir)
		listed[id] = true
		if _, ok := read[id]; !known[id] && !ok {
			ids = append(ids, id)
		}
		return nil
	})
	if err != nil {
		return nil, false, errors.Wrap(err, "list packfile entries")
	}

	// Read new packfile entries with bounded concurrent requests.
	entries := make([]*packfile.PackfileEntry, len(ids))
	var vanished atomic.Bool
	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(s.readConcurrency())
	for i, id := range ids {
		eg.Go(func() error {
			entry, err := s.readEntry(egCtx, id)
			if errors.Is(err, ErrNotFound) {
				vanished.Store(true)
				return nil
			}
			entries[i] = entry
			return err
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, false, err
	}
	for _, entry := range entries {
		if entry != nil {
			read[entry.GetId()] = entry
		}
	}
	return listed, vanished.Load(), nil
}

// readConcurrency returns the concurrent requests that read the packfile
// entries: batchConcurrency, or the width of the object store when it is wider,
// as each entry is one request on one of its connections.
func (s *PackStore) readConcurrency() int {
	if w, ok := s.client.(interface{ Conns() int }); ok {
		return max(batchConcurrency, w.Conns())
	}
	return batchConcurrency
}

// readEntry reads the entry object of packfile id.
func (s *PackStore) readEntry(ctx context.Context, id string) (*packfile.PackfileEntry, error) {
	// Read and close the packfile entry object body.
	body, err := s.client.GetObject(ctx, s.bucket, s.prefix+entryDir+id)
	if err != nil {
		return nil, errors.Wrap(err, "read packfile entry")
	}
	data, err := io.ReadAll(body)
	_ = body.Close()
	s.reads.downloaded(readIndex, len(data))
	if err != nil {
		return nil, errors.Wrap(err, "read packfile entry")
	}

	// Decode the packfile entry and verify it identifies the requested
	// packfile.
	entry := &packfile.PackfileEntry{}
	if err := entry.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "decode packfile entry "+id)
	}
	if entry.GetId() != id {
		return nil, errors.Errorf("packfile entry %s names packfile %s", id, entry.GetId())
	}
	return entry, nil
}

// updateEntries adds and removes known packfiles and publishes the change to
// the reader as a delta, so an upload costs the packs it changes rather than
// the whole catalog. Every catalog change passes through here, so the reader's
// manifest stays equal to entries, and the held reader's to heldEntries: an
// added pack the index holds goes to the held one. Publishing under the lock
// keeps concurrent updates in order, and orders them with setHolds. The index
// forgets a removed pack only after the readers' manifests drop it, since a
// reader trusts an indexed pack to stay indexed while its manifest holds it.
func (s *PackStore) updateEntries(add []*packfile.PackfileEntry, remove []string) {
	if s.index != nil {
		defer func() {
			if err := s.index.remove(context.Background(), remove); err != nil {
				s.le.WithError(err).Warn("drop packs from the index")
			}
		}()
	}
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		// Drop the removed packs from both manifests.
		var heldRemove []string
		for _, id := range remove {
			delete(s.entries, id)
			if s.heldEntries[id] != nil {
				delete(s.heldEntries, id)
				heldRemove = append(heldRemove, id)
			}
		}
		s.dropped.Add(uint64(len(remove)))

		// Add each pack to the manifest of its state.
		var heldAdd []*packfile.PackfileEntry
		if s.index != nil && s.index.heldCount.Load() != 0 {
			heldAdd = slices.DeleteFunc(slices.Clone(add), func(entry *packfile.PackfileEntry) bool {
				return !s.index.isHeld(entry.GetId())
			})
			if len(heldAdd) != 0 {
				add = slices.DeleteFunc(slices.Clone(add), func(entry *packfile.PackfileEntry) bool {
					return s.index.isHeld(entry.GetId())
				})
			}
		}
		for _, entry := range add {
			s.entries[entry.GetId()] = entry
		}
		s.packs.ApplyManifestDelta(add, remove)
		if len(heldAdd) != 0 || len(heldRemove) != 0 {
			for _, entry := range heldAdd {
				s.heldEntries[entry.GetId()] = entry
			}
			s.held.ApplyManifestDelta(heldAdd, heldRemove)
		}
	})
}

// openPack opens a reader over the ranges of packfile id.
func (s *PackStore) openPack(id string, size int64) (*packfile_store.PackReader, error) {
	transport := &rangeTransport{client: s.client, bucket: s.bucket, key: s.prefix + packDir + id, reads: &s.reads}
	eng := packfile_store.NewPackReader(id, size, transport)
	if s.exactReads {
		eng.SetExactReads()
	} else {
		eng.SetExactReadsSwitch(&packExactReads)
	}
	return eng, nil
}

// rangeTransport reads byte ranges of one packfile object.
type rangeTransport struct {
	client ObjectStore
	bucket string
	key    string
	// reads counts the fetches and their bytes, when set.
	reads *readCounters
}

// Fetch reads bytes [off, off+length) of the object's block payloads.
func (t *rangeTransport) Fetch(ctx context.Context, off int64, length int) ([]byte, error) {
	return t.fetch(ctx, readWindow, off, length)
}

// FetchIndex reads bytes [off, off+length) of the object's index tail.
func (t *rangeTransport) FetchIndex(ctx context.Context, off int64, length int) ([]byte, error) {
	return t.fetch(ctx, readTail, off, length)
}

// fetch reads bytes [off, off+length) of the object, counted as mode.
func (t *rangeTransport) fetch(ctx context.Context, mode readMode, off int64, length int) ([]byte, error) {
	// Skip an empty range.
	if length <= 0 {
		return nil, nil
	}

	// Read the range, counting and timing it.
	start := time.Now()
	data, err := t.client.GetObjectRange(ctx, t.bucket, t.key, off, length)
	if t.reads != nil {
		t.reads.latency[mode].observe(start)
		t.reads.fetches[mode].Add(1)
		t.reads.downloaded(mode, len(data))
	}
	return data, err
}

// WatchPause reports whether the object store's requests are paused, and
// returns a channel closed at the next change. An object store that never
// pauses reports no pause and no change.
func (s *PackStore) WatchPause() (bool, <-chan struct{}) {
	if w, ok := s.client.(block_store.PauseWatcher); ok {
		return w.WatchPause()
	}
	return false, nil
}

// _ is a type assertion
var (
	_ block.StoreOps                = (*PackStore)(nil)
	_ block.BatchSizer              = (*PackStore)(nil)
	_ block_store.PauseWatcher      = (*PackStore)(nil)
	_ packfile_store.IndexTransport = (*rangeTransport)(nil)
)
