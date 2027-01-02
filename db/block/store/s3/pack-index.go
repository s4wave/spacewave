//go:build !tinygo

package block_store_s3

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/go-kvfile"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	"golang.org/x/sync/errgroup"
)

// The local KV a PackStore keeps its pack index in holds these rows:
//
//	e/{pack id}   the PackfileEntry of the pack, as the entries/ object holds it
//	p/{pack id}   the pack's number and whether its keys are all in h rows
//	h{digest tail} the number of a pack that holds the block, 4 bytes
//	t/{pack id}   the raw kvfile index tail of the pack, as its reader read it
//	q/{pack id}   the pack's sweep state and its last lift or miss, as packHold
//	l/{pack id}   the pack's live blocks and bytes as far as the index knows, as liveRow
//	n/next        the lowest pack number not yet given, 4 bytes
//	n/list        present when the index may lack packs the bucket holds
//	n/recount     the liveness recount's round and the last pack it counted
//
// Pack numbers grow by one for each pack the index learns and are never reused,
// so an h row of a removed pack records a number no pack holds and reads as a
// miss. A remove records the next number, since the removed packs may have held
// the highest ones and the p/ rows alone would give them out again after a
// restart, pointing their stale h rows at packs that lack the blocks. The
// number table is the only place the id strings live: a block costs its key and
// 4 bytes, not a 20 byte id.
//
// Invariants:
//   - A pack with an indexed p/ row has every block key in h rows, written in a
//     transaction that committed no later than the row.
//   - An e/ row is written in one transaction with a p/ row of its pack, so
//     neither is written without the other. Marking the pack indexed later
//     rewrites its p/ row alone.
//   - The h row key is the last indexKeyBytes bytes of the block key, the end
//     of its hash digest: 128 bits, so two blocks share a row only by a
//     collision no one will find. It halves the bytes the index costs.
//   - An h row records the number of the last pack that wrote it, so a block
//     written twice is found in one pack, and the lookups fall back to the
//     filters when that pack has left the manifest. The background indexer
//     never replaces a row that identifies a pack the table holds, so a listed
//     pack indexed while a tail merge replaces it cannot shadow the merged
//     pack.
//   - A t/ row holds the tail bytes of a pack id, which never change, so a
//     reader loads it instead of reading the tail again. Removing the pack
//     removes its row.
//   - A pack with no q/ row is registered. A q/ row naming a quarantined or
//     trashing pack holds the pack out of every read, locate, confirm and
//     listing of the main manifest until a lift, a restore or a remove: only
//     the fallback reads it. Removing the pack removes its row.
//   - An l/ row is a hint for the cleaner, as pack-liveness.go describes.
//     Removing the pack removes its row.
const (
	indexEntryPrefix = "e/"
	indexPackPrefix  = "p/"
	indexHashPrefix  = "h"
	indexTailPrefix  = "t/"
	indexHoldPrefix  = "q/"
	indexNextKey     = "n/next"
	indexListKey     = "n/list"
	// indexKeyBytes is the bytes of a block key an h row key keeps.
	indexKeyBytes = 16

	// indexBatchKeys bounds the keys inspected by one background write transaction.
	indexBatchKeys = 2048
	// indexScanBatchKeys bounds the rows a background step point-reads while
	// it holds the index's writer turn. Each read can miss the page cache, so
	// a foreground writer queued behind the step waits for up to this many
	// disk reads.
	indexScanBatchKeys = 256
	// indexFlushEntries bounds the entries read from the listing that wait for
	// their write transaction.
	indexFlushEntries = 32
)

// PackIndexPrefix returns the key prefix of the pack index of a block store in
// the account volume. The backend and the offline index build use the same one.
//
// The prefix is "pi" and 8 bytes of the store id's hash, as every row key
// repeats it.
func PackIndexPrefix(blockStoreID string) []byte {
	sum := sha256.Sum256([]byte(blockStoreID))
	return append([]byte("pi"), sum[:8]...)
}

// packRow is the p/ row of a pack.
type packRow struct {
	num     uint32
	indexed bool
}

func (r packRow) marshal() []byte {
	b := binary.BigEndian.AppendUint32(nil, r.num)
	if r.indexed {
		return append(b, 1)
	}
	return append(b, 0)
}

func unmarshalPackRow(b []byte) (packRow, error) {
	if len(b) != 5 {
		return packRow{}, errors.Errorf("pack row of %d bytes", len(b))
	}
	return packRow{num: binary.BigEndian.Uint32(b), indexed: b[4] == 1}, nil
}

// packIndex is the entry cache and block location index of a PackStore in a
// local KV store. The KV store is the durable copy. The pack table is kept in
// memory too, as a read needs it for every lookup.
type packIndex struct {
	store kvtx.Store
	// readOnly keeps every change in memory and writes nothing to store, as
	// PackStoreOptions.ReadOnlyIndex describes.
	readOnly bool

	// mtx guards the fields below. It is held for map operations only, never
	// across a KV transaction.
	mtx sync.RWMutex
	// rows is the pack table by pack id.
	rows map[string]packRow
	// ids is the pack table by pack number. "" is a removed pack.
	ids []string
	// pending holds the persisted packs whose keys are not all indexed.
	pending map[string]*packfile.PackfileEntry
	// buffered holds the registered entries waiting for their transaction.
	buffered []*packfile.PackfileEntry
	// work wakes the background indexer when pending grows.
	work chan struct{}
	// version counts the changes to rows, so Indexed answers stay valid
	// while version is unchanged. Changed with mtx held.
	version atomic.Uint64
	// tails holds the index tails awaiting their write.
	tails tailQueue
	// drainCtx is the context of the tail drain, canceled by closeTails.
	drainCtx context.Context
	// drainCancel cancels drainCtx.
	drainCancel context.CancelFunc
	// drains counts the running tail drains, at most one.
	drains sync.WaitGroup
	// held is the state of each quarantined or trashing pack by id; a pack
	// it lacks is registered. Changed with mtx held, and by the PackStore
	// under its hold lock and bcast, so the manifests move with it.
	held map[string]PackState
	// heldNums counts the held packs of each pack number, kept with held. A
	// number older builds gave to several packs is held while any of them
	// is, so an h row of that number neither places nor confirms its key:
	// the row may name the held pack whatever pack ids maps the number to.
	heldNums map[uint32]int
	// retiring holds the ids of retiring packs, which remain in the main
	// read manifest while LocateBlocks and ConfirmDurable skip them.
	retiring map[string]struct{}
	// retiringNums counts the retiring packs of each pack number, kept with
	// retiring.
	retiringNums map[uint32]int
	// heldCount is len(held), read without mtx by the reads, which skip
	// every held check while it is zero.
	heldCount atomic.Int64
	// shared holds the numbers the table gave more than one pack, which
	// older builds did. An h row of such a number names no one pack, so no
	// liveness decrement goes through it.
	shared map[uint32]bool
}

// newPackIndex constructs an index with the requested persistence policy.
func newPackIndex(store kvtx.Store, readOnly bool) *packIndex {
	drainCtx, drainCancel := context.WithCancel(context.Background())
	return &packIndex{
		store:        store,
		readOnly:     readOnly,
		rows:         make(map[string]packRow),
		pending:      make(map[string]*packfile.PackfileEntry),
		work:         make(chan struct{}, 1),
		drainCtx:     drainCtx,
		drainCancel:  drainCancel,
		held:         make(map[string]PackState),
		heldNums:     make(map[uint32]int),
		retiring:     make(map[string]struct{}),
		retiringNums: make(map[uint32]int),
		shared:       make(map[uint32]bool),
	}
}

// waitWork waits for pending work or cancellation without holding mtx.
func (x *packIndex) waitWork(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return context.Canceled
	case <-x.work:
		return nil
	}
}

// loadReaders is the number of read transactions that read cached entries at
// once. Each entry is a value of its own in the KV store, one random read,
// so reading many one at a time waits on the disk once per pack.
const loadReaders = 16

// readChunk is the number of entries one read transaction reads in readAll,
// so no snapshot stays open across the whole table.
const readChunk = 1024

// load registers the pack table and reads the entries a lookup cannot place,
// and returns the number of packs the table holds with those entries. Those
// are the unindexed packs, and the indexed packs that share a number with
// another pack: an index written before the table loaded gave out numbers
// that indexed packs held, so an h row of a shared number may identify a pack
// that lacks the block. Publishing every pack of a shared number lets the
// filters find the block in whichever pack holds it. The other indexed packs'
// entries stay in the KV store until a lookup places a key in one. A failed
// load registers nothing that a retry would not register again, so the caller
// may call it until it succeeds.
func (x *packIndex) load(ctx context.Context) (int, []*packfile.PackfileEntry, error) {
	// Read the pack table, which lists every pack that may have a cached
	// entry, and register it.
	rows, ids, nextNum, holds, err := x.loadTable(ctx)
	if err != nil {
		return 0, nil, err
	}
	x.mtx.Lock()
	for _, id := range ids {
		x.registerRowLocked(id, rows[id])
	}
	for uint32(len(x.ids)) < nextNum { //nolint:gosec // 2^32 packs cannot exist.
		x.ids = append(x.ids, "")
	}
	for id, state := range holds {
		if _, ok := rows[id]; ok {
			x.setHeldLocked(id, state)
		}
	}
	x.mtx.Unlock()

	// Count the packs holding each number.
	holders := make(map[uint32]int, len(ids))
	for _, id := range ids {
		holders[rows[id].num]++
	}

	// Choose the packs a lookup cannot place: the unindexed packs and the
	// packs sharing a number.
	var unplaced []string
	for _, id := range ids {
		if row := rows[id]; !row.indexed || holders[row.num] > 1 {
			unplaced = append(unplaced, id)
		}
	}

	// Read their entries. A pack removed since the table read has no entry.
	// Forget its row.
	read, err := x.readEntries(ctx, unplaced)
	if err != nil {
		return 0, nil, err
	}
	x.forgetMissing(unplaced, read)

	// Register them, queueing the unindexed ones for the indexer.
	for _, entry := range read {
		x.register(entry.GetId(), rows[entry.GetId()], entry)
	}
	return len(ids), read, nil
}

// readEntries reads the cached entries of ids in parallel, each reader in its
// own read transaction, skipping a pack with no entry. The entries keep the
// order of ids.
func (x *packIndex) readEntries(ctx context.Context, ids []string) ([]*packfile.PackfileEntry, error) {
	// Hand out ids to at most loadReaders workers through a shared cursor.
	read := make([]*packfile.PackfileEntry, len(ids))
	var next atomic.Int64
	eg, egCtx := errgroup.WithContext(ctx)
	for range min(loadReaders, len(ids)) {
		eg.Go(func() error {
			// Read this worker's share through one snapshot.
			tx, err := x.store.NewTransaction(egCtx, false)
			if err != nil {
				return err
			}
			defer tx.Discard()
			for i := int(next.Add(1) - 1); i < len(ids); i = int(next.Add(1) - 1) {
				entry, err := getEntry(egCtx, tx, ids[i])
				if err != nil {
					return err
				}
				read[i] = entry
			}
			return nil
		})
	}

	// Drop the packs with no cached entry, keeping the order of ids.
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(read, func(entry *packfile.PackfileEntry) bool { return entry == nil }), nil
}

// getEntry reads the cached entry of pack id, or nil when it has none or it
// does not decode to that pack.
func getEntry(ctx context.Context, tx kvtx.Tx, id string) (*packfile.PackfileEntry, error) {
	// Read the e/ row, treating a missing row as no entry.
	value, found, err := tx.Get(ctx, []byte(indexEntryPrefix+id))
	if err != nil || !found {
		return nil, errors.Wrap(err, "read cached entry")
	}

	// Decode it, treating a row for another pack as no entry.
	entry := &packfile.PackfileEntry{}
	if entry.UnmarshalVT(value) != nil || entry.GetId() != id {
		return nil, nil
	}
	return entry, nil
}

// forgetMissing forgets the rows of the packs in ids that read has no entry
// for. The table listed those packs before their removal.
func (x *packIndex) forgetMissing(ids []string, read []*packfile.PackfileEntry) {
	if len(read) == len(ids) {
		return
	}
	found := make(map[string]bool, len(read))
	for _, entry := range read {
		found[entry.GetId()] = true
	}
	for _, id := range ids {
		if found[id] {
			continue
		}
		x.mtx.RLock()
		row, ok := x.rows[id]
		x.mtx.RUnlock()
		if ok {
			x.forgetRow(id, row)
		}
	}
}

// readAll reads the entry of every pack the table holds that skip does not
// skip, a chunk at a time, and passes each chunk to publish. It forgets the
// rows of the packs with no entry.
func (x *packIndex) readAll(ctx context.Context, skip func(id string) bool, publish func([]*packfile.PackfileEntry)) error {
	var ids []string
	x.eachPack(func(id string) {
		if !skip(id) {
			ids = append(ids, id)
		}
	})
	for chunk := range slices.Chunk(ids, readChunk*loadReaders) {
		read, err := x.readEntries(ctx, chunk)
		if err != nil {
			return err
		}
		x.forgetMissing(chunk, read)
		publish(read)
	}
	return nil
}

// eachPack calls fn with the id of every pack the table holds. fn must not
// call back into the index.
func (x *packIndex) eachPack(fn func(id string)) {
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	for id := range x.rows {
		fn(id)
	}
}

// loadTable reads the pack table, the ids of its packs in key order, the
// next pack number the index recorded, 0 when it recorded none, and the state
// of each held pack. It reads only the table, whose rows are a few bytes each, and no entry: listing
// the entries' keys would read every entry's pages, bloom filter included,
// once here and again in load, and load already skips a pack with no entry.
func (x *packIndex) loadTable(ctx context.Context) (map[string]packRow, []string, uint32, map[string]PackState, error) {
	// Hold one read snapshot while listing the cached pack table.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	defer tx.Discard()

	// Read the next number the removes recorded, and the held packs.
	next, err := readNext(ctx, tx)
	if err != nil {
		return nil, nil, 0, nil, err
	}
	holds, err := readHolds(ctx, tx)
	if err != nil {
		return nil, nil, 0, nil, err
	}

	// Read the pack table in key order.
	rows := make(map[string]packRow)
	var ids []string
	err = tx.ScanPrefix(ctx, []byte(indexPackPrefix), func(key, value []byte) error {
		// Decode the pack row and retain its stable identity.
		row, err := unmarshalPackRow(value)
		if err != nil {
			return err
		}
		id := string(key[len(indexPackPrefix):])
		rows[id] = row
		ids = append(ids, id)
		return nil
	})
	if err != nil {
		return nil, nil, 0, nil, errors.Wrap(err, "read pack table")
	}
	return rows, ids, next, holds, nil
}

// readNext reads the recorded next pack number, 0 when none is recorded.
func readNext(ctx context.Context, tx kvtx.Tx) (uint32, error) {
	value, ok, err := tx.Get(ctx, []byte(indexNextKey))
	if err != nil || !ok || len(value) != 4 {
		return 0, err
	}
	return binary.BigEndian.Uint32(value), nil
}

// RequestPackListing marks the pack index in index, a view with the prefix a
// PackStore uses, as possibly missing packs the bucket holds, such as a copy
// restored from a backup taken before the last packs were written. The next
// start of a PackStore on it then lists the bucket once before it serves a
// lookup, adding the packs its table lacks and removing none, and clears the
// mark once those packs are recorded. A PackStore marks its own index the same
// way while its first listing fills the table.
func RequestPackListing(ctx context.Context, index kvtx.Store) error {
	return writeListMark(ctx, index, true)
}

// listRequested reports whether RequestPackListing marked the index.
func (x *packIndex) listRequested(ctx context.Context) (bool, error) {
	// Read the mark in its own snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	defer tx.Discard()
	_, ok, err := tx.Get(ctx, []byte(indexListKey))
	return ok, err
}

// markListing sets the RequestPackListing mark before a first listing writes
// its packs to an empty table.
func (x *packIndex) markListing(ctx context.Context) error {
	if x.readOnly {
		return nil
	}
	return writeListMark(ctx, x.store, true)
}

// clearListRequest removes the RequestPackListing mark. Call it only once the
// listed packs are recorded, so a crash before it lists again. A read-only
// index keeps the mark.
func (x *packIndex) clearListRequest(ctx context.Context) error {
	if x.readOnly {
		return nil
	}
	return writeListMark(ctx, x.store, false)
}

// writeListMark sets or removes the RequestPackListing mark in store.
func writeListMark(ctx context.Context, store kvtx.Store, set bool) error {
	// Change the mark in one write transaction.
	tx, err := store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	key := []byte(indexListKey)
	if set {
		err = tx.Set(ctx, key, []byte{1})
	} else {
		err = tx.Delete(ctx, key)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// register adds a persisted pack to the table.
func (x *packIndex) register(id string, row packRow, entry *packfile.PackfileEntry) {
	x.mtx.Lock()
	defer x.mtx.Unlock()
	x.registerRowLocked(id, row)
	if !row.indexed {
		x.pending[id] = entry
	}
}

// registerRowLocked adds a pack's row to the table. Call with mtx held.
func (x *packIndex) registerRowLocked(id string, row packRow) {
	// Record the row and map its number to the pack.
	x.rows[id] = row
	x.version.Add(1)
	for int(row.num) >= len(x.ids) {
		x.ids = append(x.ids, "")
	}

	// Mark a number another pack already holds as shared, so no decrement
	// lands on it.
	if prev := x.ids[row.num]; prev != "" && prev != id {
		x.shared[row.num] = true
	}
	x.ids[row.num] = id
}

// forgetRow drops a pack's row from the in-memory table, keeping its number
// taken.
func (x *packIndex) forgetRow(id string, row packRow) {
	// Forget only the exact row this load observed.
	x.mtx.Lock()
	defer x.mtx.Unlock()
	if x.rows[id] != row {
		return
	}
	x.setHeldLocked(id, PackRegistered)
	delete(x.rows, id)
	x.version.Add(1)
	if int(row.num) < len(x.ids) && x.ids[row.num] == id {
		x.ids[row.num] = ""
	}
}

// nextRow numbers a new pack. Call with mtx held.
func (x *packIndex) nextRow(id string, indexed bool) packRow {
	// Give the pack the next row number and announce the change.
	row := packRow{num: uint32(len(x.ids)), indexed: indexed} //nolint:gosec // 2^32 packs cannot exist.
	x.ids = append(x.ids, id)
	x.rows[id] = row
	x.version.Add(1)
	return row
}

// addListed buffers an entry read from the listing, and persists the buffer
// once it holds indexFlushEntries entries. The pack is indexed in the
// background.
func (x *packIndex) addListed(ctx context.Context, entry *packfile.PackfileEntry) error {
	// Buffer the entry and flush once the buffer is full.
	x.mtx.Lock()
	x.buffered = append(x.buffered, entry)
	full := len(x.buffered) >= indexFlushEntries
	x.mtx.Unlock()
	if !full {
		return nil
	}
	return x.flush(ctx)
}

// listedPack is a listed pack and the row that numbers it.
type listedPack struct {
	entry *packfile.PackfileEntry
	row   packRow
}

// flush persists the buffered entries as unindexed packs.
func (x *packIndex) flush(ctx context.Context) error {
	// Take the buffer.
	x.mtx.Lock()
	buffered := x.buffered
	x.buffered = nil
	x.mtx.Unlock()
	if len(buffered) == 0 {
		return nil
	}

	// Number the packs the table does not hold yet.
	rows := make([]listedPack, 0, len(buffered))
	x.mtx.Lock()
	for _, entry := range buffered {
		id := entry.GetId()
		if _, ok := x.rows[id]; ok {
			continue
		}
		rows = append(rows, listedPack{entry: entry, row: x.nextRow(id, false)})
	}
	x.mtx.Unlock()

	// Write their rows, unless the index is read-only. A pack whose row was
	// not written leaves the table, so the next listing reads it again.
	if x.readOnly {
		return nil
	}
	if err := x.writeListed(ctx, rows); err != nil {
		for _, a := range rows {
			x.forgetRow(a.entry.GetId(), a.row)
		}
		return err
	}

	// Queue the packs for the indexer.
	x.mtx.Lock()
	for _, a := range rows {
		x.pending[a.entry.GetId()] = a.entry
	}
	x.mtx.Unlock()
	x.wake()
	return nil
}

// writeListed writes the rows of listed packs in one transaction.
func (x *packIndex) writeListed(ctx context.Context, packs []listedPack) error {
	// Open the transaction.
	tx, err := x.store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Write and commit the rows.
	for _, p := range packs {
		if err := putPackRows(ctx, tx, p.entry, p.row); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// putPackRows writes the e/ and p/ rows of a pack.
func putPackRows(ctx context.Context, tx kvtx.Tx, entry *packfile.PackfileEntry, row packRow) error {
	// Write the entry, then the row that numbers the pack.
	data, err := entry.MarshalVT()
	if err != nil {
		return err
	}
	id := entry.GetId()
	if err := tx.Set(ctx, []byte(indexEntryPrefix+id), data); err != nil {
		return err
	}
	return tx.Set(ctx, []byte(indexPackPrefix+id), row.marshal())
}

// addWritten indexes a pack this store wrote, with its entry and every block
// key, in transactions of at most indexBatchKeys keys. Each transaction holds
// the store's writer, so a large pack lets the writers that queued behind one
// slice go before the next, rather than holding them for every key.
//
// The first transaction writes the e/ row and an unindexed p/ row with the
// first slice, so the pack's number is durable before any h row identifies it:
// a number taken only in memory would be given out again after a restart, and h
// rows left by an interrupted index would place their blocks in a pack that
// lacks them. The last slice marks the row indexed. A pack interrupted between
// them loads as unindexed and the background indexer finishes it. The pack is
// not in the manifest until addWritten returns, so no lookup trusts its row
// early. A pack of at most indexBatchKeys keys takes one transaction.
//
// tail is the pack's index tail, or nil when the caller holds none. With extent
// writes on (SetIndexExtentWrites) and a tail that gives every key an extent a
// row can hold, each h row is written once with its block's extent, and the
// tail is not queued: the rows already hold what its drain would write.
// Otherwise the rows identify only the pack, and a tail is queued for the
// drain, as before rows were written with extents.
//
// Invariant: an h row written with an extent holds exactly the offset and size
// the tail lists for its key in this pack of entry's size, the values
// planTailUpgrades would plan. An extent read verifies the block's hash, so a
// row that is wrong anyway costs one range read and the lookup through the pack
// readers, never a wrong block.
func (x *packIndex) addWritten(ctx context.Context, entry *packfile.PackfileEntry, keys [][]byte, tail []byte) error {
	return x.addWrittenSpread(ctx, entry, keys, tail, 0)
}

// addWrittenSpread is addWritten with a precomputed spread hint for the pack's
// seeded l/ row.
func (x *packIndex) addWrittenSpread(ctx context.Context, entry *packfile.PackfileEntry, keys [][]byte, tail []byte, spread uint32) error {
	// Number the pack, or keep the number of an earlier attempt that failed,
	// so its durable rows stay right.
	x.mtx.Lock()
	row, numbered := x.rows[entry.GetId()]
	if !numbered {
		row = x.nextRow(entry.GetId(), false)
	}
	x.mtx.Unlock()

	// Take each key's extent from the tail, or write rows of the number alone.
	value := binary.BigEndian.AppendUint32(nil, row.num)
	var extents [][]byte
	if tail != nil && extentWritesOn.Load() {
		extents = extentValues(tail, entry.GetSizeBytes(), row.num, keys)
	}

	// Write the slices, the rows and the seeded l/ row with the first and the
	// marker with the last.
	seed := seedLiveRow(entry, len(keys), extents, time.Now(), spread)
	for start := 0; start == 0 || start < len(keys); start += indexBatchKeys {
		end := min(start+indexBatchKeys, len(keys))
		stored := row
		stored.indexed = end == len(keys)
		var slice [][]byte
		if extents != nil {
			slice = extents[start:end]
		}
		var sliceSeed *liveRow
		if start == 0 {
			sliceSeed = &seed
		}
		if err := x.writeSliceRetry(ctx, entry, stored, sliceSeed, keys[start:end], value, slice); err != nil {
			return err
		}
	}

	// Only now is every key in the index: Indexed tells a drain or an adopter
	// that the pack is registered, and that caller then stops retrying.
	x.mtx.Lock()
	row.indexed = true
	x.rows[entry.GetId()] = row
	x.mtx.Unlock()
	x.version.Add(1)

	// Queue the tail for the drain unless the rows hold their extents.
	if tail != nil && extents == nil {
		x.cacheTail(ctx, entry.GetId(), tail)
	}
	return nil
}

// extentWritesOn turns on the extent writes of addWritten. See
// SetIndexExtentWrites.
var extentWritesOn atomic.Bool

func init() {
	extentWritesOn.Store(true)
}

// SetIndexExtentWrites turns the extent writes of every pack index on or off.
// On, a pack written or adopted with its index tail writes each block's h row
// once, with the block's extent. Off, the rows identify only the pack and the
// tail's drain rewrites each row with its extent afterwards, as before. The
// rows are the same either way. On saves the second write of every row.
func SetIndexExtentWrites(on bool) {
	extentWritesOn.Store(on)
}

// extentValues returns the h row value of each of keys, identifying the pack
// num with the key's extent from the index tail of the pack of size bytes, or
// nil when the tail does not open or does not give every key an extent a row
// can hold.
func extentValues(tail []byte, size uint64, num uint32, keys [][]byte) [][]byte {
	// Collect the tail's extents by h row key.
	found := make(map[string]hashValue, len(keys))
	err := packfile.ScanIndexTail(tail, size, func(ie *kvfile.IndexEntry) error {
		if ie.GetSize() > math.MaxUint32 {
			return nil
		}
		found[string(hashRowKey(ie.GetKey()))] = hashValue{
			num:    num,
			off:    ie.GetOffset(),
			size:   uint32(ie.GetSize()), //nolint:gosec // checked against MaxUint32 above.
			extent: true,
			reach:  entryReach(ie),
		}
		return nil
	})
	if err != nil {
		return nil
	}

	// Give each key its extent, or none at all when any key lacks one.
	values := make([][]byte, len(keys))
	for i, key := range keys {
		v, ok := found[string(hashRowKey(key))]
		if !ok {
			return nil
		}
		values[i] = v.marshal()
	}
	return values
}

// sliceBusyRetries bounds how often writeSliceRetry writes a slice the store
// reported busy, and sliceBusyWait is its first wait, doubling to
// sliceBusyMaxWait.
const (
	sliceBusyRetries = 20
	sliceBusyWait    = 250 * time.Millisecond
	sliceBusyMaxWait = 5 * time.Second
)

// writeSliceRetry writes one slice as writeSlice does, writing it again after
// a wait when the store reports itself busy. The rows of a slice are written
// whole or not at all and say the same each time, so a busy slice is retried
// in place: returning the error would fail the pack's publish, and the upload
// would write the pack to the bucket again.
func (x *packIndex) writeSliceRetry(ctx context.Context, entry *packfile.PackfileEntry, row packRow, seed *liveRow, keys [][]byte, value []byte, extents [][]byte) error {
	wait := sliceBusyWait
	for attempt := 0; ; attempt++ {
		err := x.writeSlice(ctx, entry, row, seed, keys, value, extents)
		if err == nil || attempt >= sliceBusyRetries || !kvtx.IsBusy(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		//gostyle:timer backoff
		case <-time.After(wait):
		}
		wait = min(2*wait, sliceBusyMaxWait)
	}
}

// writeSlice writes the h rows of keys, each naming value or, when extents is
// not nil, holding extents[i], and the pack's row, with its entry and its
// seeded l/ row when seed is set (the first slice), in one transaction. Each
// h row it points away from another pack decrements that pack's l/ row in the
// same transaction.
//
// The old rows are read in a snapshot before the write transaction opens, so
// the store's writer, which a Volume commit on the same store waits for, is
// held only for the writes and the few l/ rows the moves touch. A row another
// writer changes between the snapshot and the write leaves an l/ row off by
// that block until the recount; the rows are hints, as pack-liveness.go
// describes.
func (x *packIndex) writeSlice(ctx context.Context, entry *packfile.PackfileEntry, row packRow, seed *liveRow, keys [][]byte, value []byte, extents [][]byte) error {
	// Collect the moves from the rows the slice replaces.
	deltas, err := x.readMoves(ctx, keys, row.num)
	if err != nil {
		return err
	}

	// Open the transaction, which queues behind waiting writers.
	tx, err := x.store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Write the pack's rows: all of them first, the indexed marker last.
	switch {
	case seed != nil:
		err = putPackRows(ctx, tx, entry, row)
		if err == nil {
			err = tx.Set(ctx, []byte(indexLivePrefix+entry.GetId()), seed.marshal())
		}
	case row.indexed:
		err = tx.Set(ctx, []byte(indexPackPrefix+entry.GetId()), row.marshal())
	}
	if err != nil {
		return err
	}

	// Write the slice's h rows, decrement the packs they named, and commit.
	for i, key := range keys {
		v := value
		if extents != nil {
			v = extents[i]
		}
		if err := tx.Set(ctx, hashRowKey(key), v); err != nil {
			return err
		}
	}
	if err := deltas.apply(ctx, tx, time.Now()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// hashValueExtentBytes is the length of an h row value that holds its
// block's extent: the pack number, then the block's offset and size in that
// pack. A row of only the pack number is four bytes. hashValueReachBytes is
// the length of one that also holds its block's reach, as the span's length
// from the block's offset.
const (
	hashValueExtentBytes = 16
	hashValueReachBytes  = 20
)

// hashValue is a decoded h row value.
type hashValue struct {
	// num is the number of the pack the row identifies.
	num uint32
	// off and size are the block's bytes in the pack, when extent is set.
	off  uint64
	size uint32
	// extent reports that off and size hold the block's extent.
	extent bool
	// reach is the length from off to the block's reach in a pack written in
	// graph order, the bytes holding its subtree's structure, or 0 for none.
	// Only a row with an extent holds one.
	reach uint32
}

// parseHashValue decodes an h row value. ok is false for a malformed one.
func parseHashValue(value []byte) (v hashValue, ok bool) {
	// Read the pack number, then the extent and the reach a longer row holds.
	if len(value) < 4 {
		return hashValue{}, false
	}
	v.num = binary.BigEndian.Uint32(value)
	if len(value) >= hashValueExtentBytes {
		v.off = binary.BigEndian.Uint64(value[4:12])
		v.size = binary.BigEndian.Uint32(value[12:16])
		v.extent = true
	}
	if len(value) >= hashValueReachBytes {
		v.reach = binary.BigEndian.Uint32(value[16:20])
	}
	return v, true
}

// marshal encodes the value, with its extent when it has one.
func (v hashValue) marshal() []byte {
	b := binary.BigEndian.AppendUint32(make([]byte, 0, hashValueReachBytes), v.num)
	if v.extent {
		b = binary.BigEndian.AppendUint64(b, v.off)
		b = binary.BigEndian.AppendUint32(b, v.size)
		if v.reach != 0 {
			b = binary.BigEndian.AppendUint32(b, v.reach)
		}
	}
	return b
}

// entryReach returns the reach of index entry ie as an h row holds it: its
// length from the entry's offset, or 0 when the entry has none, ends before
// the block does, or spans more than a row holds.
func entryReach(ie *kvfile.IndexEntry) uint32 {
	reach, off := ie.GetReach(), ie.GetOffset()
	if reach < off+ie.GetSize() || reach-off > math.MaxUint32 {
		return 0
	}
	return uint32(reach - off) //nolint:gosec // checked against MaxUint32 above.
}

// hashRowKey returns the h row key of a block key.
func hashRowKey(key []byte) []byte {
	return append([]byte(indexHashPrefix), key[max(len(key)-indexKeyBytes, 0):]...)
}

// namesLivePack reports whether the h row at rowKey identifies a pack other
// than num that the table still holds.
func (x *packIndex) namesLivePack(ctx context.Context, tx kvtx.Tx, rowKey []byte, num uint32) (bool, error) {
	// Read the row. A missing row or one of this pack is free to write.
	value, ok, err := tx.Get(ctx, rowKey)
	if err != nil || !ok {
		return false, err
	}
	row, ok := parseHashValue(value)
	if !ok {
		return false, nil
	}
	at := row.num
	if at == num {
		return false, nil
	}

	// Check the row's pack number against the table.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	return int(at) < len(x.ids) && x.ids[at] != "", nil
}

// remove drops packs from the table and the cache, with their sweep states.
// Their h rows stay: no pack holds their number again.
func (x *packIndex) remove(ctx context.Context, ids []string) error {
	// Nothing to remove.
	if len(ids) == 0 {
		return nil
	}

	// Forget the packs in memory and note the next number, which no removed
	// pack can reach.
	x.mtx.Lock()
	for _, id := range ids {
		x.setHeldLocked(id, PackRegistered)
		if row, ok := x.rows[id]; ok && x.ids[row.num] == id {
			x.ids[row.num] = ""
		}
		delete(x.rows, id)
		delete(x.pending, id)
	}
	x.forgetQueuedTailsLocked(ids)
	next := uint32(len(x.ids)) //nolint:gosec // 2^32 packs cannot exist.
	x.version.Add(1)
	x.mtx.Unlock()
	if x.readOnly {
		return nil
	}

	// Record the next number, keeping a higher one a concurrent remove wrote.
	tx, err := x.store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	stored, err := readNext(ctx, tx)
	if err != nil {
		return err
	}
	if next > stored {
		if err := tx.Set(ctx, []byte(indexNextKey), binary.BigEndian.AppendUint32(nil, next)); err != nil {
			return err
		}
	}

	// Delete the packs' rows.
	for _, id := range ids {
		if err := tx.Delete(ctx, []byte(indexEntryPrefix+id)); err != nil {
			return err
		}
		if err := tx.Delete(ctx, []byte(indexPackPrefix+id)); err != nil {
			return err
		}
		if err := tx.Delete(ctx, []byte(indexTailPrefix+id)); err != nil {
			return err
		}
		if err := tx.Delete(ctx, []byte(indexHoldPrefix+id)); err != nil {
			return err
		}
		if err := tx.Delete(ctx, []byte(indexLivePrefix+id)); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// Get returns the stored index tail of a pack, as the packfile store's index
// cache.
func (x *packIndex) Get(ctx context.Context, packID string) ([]byte, bool, error) {
	// Serve a tail still awaiting its write.
	if data, ok := x.queuedTailData(packID); ok {
		return data, true, nil
	}

	// Read the row, copying it out of the transaction.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, false, err
	}
	defer tx.Discard()
	data, found, err := tx.Get(ctx, []byte(indexTailPrefix+packID))
	if err != nil || !found {
		return nil, false, err
	}
	return bytes.Clone(data), true, nil
}

// Set takes the index tail a pack reader read from the bucket, as the
// packfile store's index cache, and returns at once. A background drain
// stores it in the pack's t/ row while tail rows are on (SetIndexTailRows),
// so the pack's later loads read the row, and writes each listed block's
// extent into its h row, so the block's next read needs neither the tail nor
// the pack's entry. Until the row is written, Get serves the queued tail.
func (x *packIndex) Set(ctx context.Context, packID string, data []byte) error {
	if x.readOnly {
		return nil
	}
	x.queueTail(packID, bytes.Clone(data), true)
	return nil
}

// cacheTail queues the index tail of a pack that its writer or the indexer
// already holds for the h row upgrade, so the pack's blocks read by extent
// without the tail. The tail is not stored: most such packs are never read
// through their readers, and storing each doubled the index. A failed or
// dropped upgrade only leaves the remote tail read in place.
func (x *packIndex) cacheTail(ctx context.Context, packID string, tail []byte) {
	if x.readOnly {
		return
	}
	x.queueTail(packID, bytes.Clone(tail), false)
}

// Locate returns the registered pack that holds a block key, as the locator
// of the main manifest. A row that names a removed pack, or a number a held
// pack holds, reports found with an empty id: the block may sit in a
// registered pack the row shadowed or that shares the number, so the lookup
// must test every filter rather than end. A block only held packs hold is read
// by the fallback.
func (x *packIndex) Locate(ctx context.Context, key []byte) (string, bool, error) {
	// Read the key's row number.
	num, found, err := x.rowNum(ctx, key)
	if err != nil || !found {
		return "", false, err
	}

	// Name its registered pack, or none for a removed or held number.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	if int(num) >= len(x.ids) || x.heldNumLocked(num) {
		return "", true, nil
	}
	return x.ids[num], true, nil
}

// locateAny returns the pack the h row of a block key names, held or not, and
// "" with found set when the row names a removed pack.
func (x *packIndex) locateAny(ctx context.Context, key []byte) (string, bool, error) {
	// Read the key's row number.
	num, found, err := x.rowNum(ctx, key)
	if err != nil || !found {
		return "", false, err
	}

	// Name its pack, or none when the pack was removed.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	if int(num) >= len(x.ids) {
		return "", true, nil
	}
	return x.ids[num], true, nil
}

// rowNum returns the pack number the h row of a block key names, and false
// when the key has no valid row.
func (x *packIndex) rowNum(ctx context.Context, key []byte) (uint32, bool, error) {
	// Read and parse the row in one snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return 0, false, err
	}
	defer tx.Discard()
	value, ok, err := tx.Get(ctx, hashRowKey(key))
	if err != nil || !ok {
		return 0, false, err
	}
	row, ok := parseHashValue(value)
	return row.num, ok, nil
}

// locateExtent returns the pack and byte range of a block key when its h row
// holds the block's extent and identifies a pack the table holds. A pack that
// shares its number with another may be the wrong one. The caller checks the
// bytes against the block's hash.
func (x *packIndex) locateExtent(ctx context.Context, key []byte) (id string, off int64, size int, ok bool, err error) {
	// Read the key's h row.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return "", 0, 0, false, err
	}
	defer tx.Discard()
	value, found, err := tx.Get(ctx, hashRowKey(key))
	if err != nil || !found {
		return "", 0, 0, false, err
	}
	row, valid := parseHashValue(value)
	if !valid || !row.extent || row.off > math.MaxInt64 {
		return "", 0, 0, false, nil
	}

	// Name its pack, which must still be in the table, of a number no held
	// pack holds.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	if int(row.num) >= len(x.ids) || x.ids[row.num] == "" || x.heldNumLocked(row.num) {
		return "", 0, 0, false, nil
	}
	return x.ids[row.num], int64(row.off), int(row.size), true, nil
}

// locate reads the rows of keys in one snapshot, sets placed for each key that
// has one, and returns the id of the pack each row identifies: "" for a key
// with no row, a nil key, or a row identifying a removed pack. A row of a
// number a held pack holds places its key as a removed pack's row does, so a
// miss tests every pack, and names no pack, so no lookup publishes the held
// pack and no locate reports its blocks held.
func (x *packIndex) locate(ctx context.Context, keys [][]byte, placed []bool) ([]string, error) {
	return x.locateRows(ctx, keys, placed, false)
}

// locateRows reads the rows of keys in one snapshot, optionally skipping
// retiring pack numbers when skipRetiring is set (used by LocateBlocks).
func (x *packIndex) locateRows(ctx context.Context, keys [][]byte, placed []bool, skipRetiring bool) ([]string, error) {
	// Read every row in one snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Identify the pack of each key the index places.
	ids := make([]string, len(keys))
	for i, key := range keys {
		if key == nil {
			continue
		}
		value, ok, err := tx.Get(ctx, hashRowKey(key))
		if err != nil {
			return nil, err
		}
		row, valid := parseHashValue(value)
		if !ok || !valid {
			continue
		}
		num := row.num
		x.mtx.RLock()
		if int(num) < len(x.ids) && !x.heldNumLocked(num) && (!skipRetiring || !x.retiringNumLocked(num)) {
			ids[i] = x.ids[num]
		}
		x.mtx.RUnlock()
		placed[i] = true
	}
	return ids, nil
}

// locateAll reports for each key whether its row identifies a registered,
// non-retiring pack the table holds.
func (x *packIndex) locateAll(ctx context.Context, keys [][]byte) ([]bool, error) {
	// Locate every key, skipping held and retiring packs, then report which found a pack.
	ids, err := x.locateRows(ctx, keys, make([]bool, len(keys)), true)
	if err != nil {
		return nil, err
	}
	out := make([]bool, len(keys))
	for i, id := range ids {
		out[i] = id != ""
	}
	return out, nil
}

// confirmAll reports for each key whether its h row proves a pack the bucket
// durably holds lists the key: the row holds an extent and identifies a pack
// the table holds. It reads the rows in one snapshot and reads nothing else.
//
// An extent row is proof because only a pack's own index tail writes one:
// addWritten takes it from the tail of the pack it just uploaded or verified,
// and the tail drain upgrades only rows that identify the pack whose tail it
// read. A pack enters the table only once the bucket holds it: publishPack
// uploads it before its rows, a listing reads it from the bucket, and adopt
// verifies it there. The caller checks ConfirmsDurable, so nothing deletes a
// pack the bucket holds, and the pack whose tail listed the block stays there.
// A pack number that older builds gave to two packs does not break this
// durability proof, since the tail that wrote the extent listed the block in a
// held pack either way. A bare row, which records only a number, may come from
// such a shared number without any tail behind it, so it proves nothing here,
// and neither does a missing row. A row of a number a held pack holds proves
// nothing either: the row may name the held pack, which may leave the bucket
// once it is trashed, whichever pack the number maps to.
func (x *packIndex) confirmAll(ctx context.Context, keys [][]byte) ([]bool, error) {
	// Read every row in one snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Confirm each key whose row holds an extent in a pack the table holds.
	out := make([]bool, len(keys))
	for i, key := range keys {
		if key == nil {
			continue
		}
		value, found, err := tx.Get(ctx, hashRowKey(key))
		if err != nil {
			return nil, err
		}
		row, valid := parseHashValue(value)
		if !found || !valid || !row.extent {
			continue
		}
		x.mtx.RLock()
		out[i] = int(row.num) < len(x.ids) && x.ids[row.num] != "" && !x.heldNumLocked(row.num) && !x.retiringNumLocked(row.num)
		x.mtx.RUnlock()
	}
	return out, nil
}

// Indexed reports whether every key of the pack is in h rows.
func (x *packIndex) Indexed(id string) bool {
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	return x.rows[id].indexed
}

// Version changes whenever Indexed may answer differently for some pack.
func (x *packIndex) Version() uint64 {
	return x.version.Load()
}

// wake signals the background indexer.
func (x *packIndex) wake() {
	select {
	case x.work <- struct{}{}:
	default:
	}
}

// pendingIDs returns the packs to index.
func (x *packIndex) pendingIDs() []string {
	// Copy the pending set in a stable order.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	ids := make([]string, 0, len(x.pending))
	for id := range x.pending {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// pendingEntry returns the entry of a pack to index, or nil once it is done or
// removed.
func (x *packIndex) pendingEntry(id string) *packfile.PackfileEntry {
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	return x.pending[id]
}

// writeKeys writes h rows of the pack for the keys scan yields, in
// transactions of indexScanBatchKeys inspected keys with pause after each, then marks
// the pack indexed. Preserved rows count toward the bound: checking a row still
// holds the transaction. scan may reuse the key slice it passes. It returns the
// keys written, excluding preserved rows.
func (x *packIndex) writeKeys(ctx context.Context, id string, scan func(func(key []byte) error) error, pause func(context.Context) error) (uint64, error) {
	// Snapshot the pack's stable number before opening any KV transaction.
	x.mtx.RLock()
	row, ok := x.rows[id]
	x.mtx.RUnlock()
	if !ok {
		return 0, nil
	}
	value := binary.BigEndian.AppendUint32(nil, row.num)

	// Keep at most one bounded batch open and discard it on every exit.
	var tx kvtx.Tx
	var inTx int
	var total uint64
	defer func() {
		if tx != nil {
			tx.Discard()
		}
	}()
	commit := func() error {
		// Release the completed batch before giving foreground work its turn.
		if tx == nil {
			return nil
		}
		err := tx.Commit(ctx)
		tx.Discard()
		tx, inTx = nil, 0
		if err != nil {
			return err
		}
		return pause(ctx)
	}
	err := scan(func(key []byte) error {
		// Open the batch's transaction.
		if tx == nil {
			var err error
			tx, err = x.store.NewTransaction(ctx, true)
			if err != nil {
				return err
			}
		}

		// Keep a row that identifies another live pack, which wrote the
		// block later or replaced this one.
		rowKey := hashRowKey(key)
		live, err := x.namesLivePack(ctx, tx, rowKey, row.num)
		if err != nil {
			return err
		}

		// Write only replaceable rows, but yield after every inspected batch.
		if !live {
			if err := tx.Set(ctx, rowKey, value); err != nil {
				return err
			}
			total++
		}
		inTx++
		if inTx >= indexScanBatchKeys {
			return commit()
		}
		return nil
	})
	if err != nil {
		return total, err
	}
	if err := commit(); err != nil {
		return total, err
	}

	// Open the final marker transaction after every inspected batch is durable.
	tx, err = x.store.NewTransaction(ctx, true)
	if err != nil {
		return total, err
	}
	row.indexed = true

	// A pack removed during the scan needs no indexed marker.
	x.mtx.RLock()
	entry := x.pending[id]
	x.mtx.RUnlock()
	if entry == nil {
		return total, nil
	}

	// Record the completed index and its entry in one durable transaction.
	if err := putPackRows(ctx, tx, entry, row); err != nil {
		return total, err
	}
	if err := tx.Commit(ctx); err != nil {
		return total, err
	}

	// Publish only a pack still in the table and retire its pending work.
	x.mtx.Lock()
	if _, ok := x.rows[id]; ok {
		x.rows[id] = row
		x.version.Add(1)
	}
	delete(x.pending, id)
	x.mtx.Unlock()
	return total, nil
}
