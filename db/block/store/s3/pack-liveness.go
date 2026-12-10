//go:build !tinygo

package block_store_s3

import (
	"context"
	"encoding/binary"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
)

// The liveness index keeps one l/{pack id} row per pack in the pack index: how
// many of the pack's blocks and bytes are live as far as the index knows, when
// the pack was first counted, when it last lost a block, and the recount round
// that last wrote the row. The cleaner chooses which pack to clean from these
// rows. Three things change a row:
//
//   - addWritten seeds it in the pack's first index transaction, every block
//     live.
//   - A write that points a block's h row at another pack decrements the pack
//     the row named, read in a snapshot just before the write's transaction:
//     the pack an h row names holds the block's serving copy.
//   - The cleaner decrements a pack for each block the Volume removed that the
//     pack's h row names and that the collector reports dead.
//
// The recount writes the row from scratch, one pack at a time, and repairs
// what the decrements lost or got wrong.
//
// Invariants:
//   - An l/ row is a hint. Nothing that keeps or deletes data reads it: a
//     choice made from it is checked again against the h rows and the
//     collector before anything acts on it.
//   - A pack's row is written only while its p/ row exists, and removing the
//     pack removes its row.
//   - A decrement through a pack number lands only on the pack the table maps
//     that number to alone. A number older builds gave several packs is
//     ambiguous, so its packs keep their counts until the recount.
//   - A Volume removal decrements a pack only after live reports the block
//     dead, since an eviction removes a block the collector still tracks.
//   - A recount writes an absolute row, counted from the keys the pack holds
//     that live reports live, less those whose h row proves another
//     registered pack serves them. A copy counts dead only on that proof, so a
//     row that is missing or names a removed, held or shared pack never hides
//     the only copy of a live block.
//
// A lost decrement (a crash between the Volume's commit and the index's, a
// full queue, a recount overwriting a decrement it raced) leaves a row that
// overstates its pack. A block freed and then linked again, or freed twice,
// leaves one that understates it. The next recount corrects both.
const (
	// indexLivePrefix precedes the l/ row of each pack.
	indexLivePrefix = "l/"
	// indexRecountKey holds the recount's round and the last pack it counted.
	indexRecountKey = "n/recount"
	// liveRowBytes is the length of an l/ row.
	liveRowBytes = 48
)

// liveRow is the l/ row of a pack.
type liveRow struct {
	// blocks and bytes are the pack's blocks and their value bytes.
	blocks uint32
	bytes  uint64
	// live and liveBytes are the blocks and value bytes the index counts as
	// live, at most blocks and bytes.
	live      uint32
	liveBytes uint64
	// born is the Unix time in seconds the row was first written.
	born int64
	// died is the Unix time in seconds the pack last lost a live block, or 0
	// before its first.
	died int64
	// round is the recount round that last wrote the row, or 0 for the seed
	// written with the pack.
	round uint32
	// spread is the number of distinct other packs holding a child of a
	// structure block in this pack, seeded on upload and corrected on recount.
	spread uint32
}

// marshal encodes the row.
func (r liveRow) marshal() []byte {
	// Write the block and byte counts.
	b := make([]byte, 0, liveRowBytes)
	b = binary.BigEndian.AppendUint32(b, r.blocks)
	b = binary.BigEndian.AppendUint32(b, r.live)
	b = binary.BigEndian.AppendUint64(b, r.bytes)
	b = binary.BigEndian.AppendUint64(b, r.liveBytes)

	// Write timestamps, recount round, and structure spread.
	b = binary.BigEndian.AppendUint64(b, uint64(r.born)) //nolint:gosec // a Unix time round-trips through uint64.
	b = binary.BigEndian.AppendUint64(b, uint64(r.died)) //nolint:gosec // a Unix time round-trips through uint64.
	b = binary.BigEndian.AppendUint32(b, r.round)
	return binary.BigEndian.AppendUint32(b, r.spread)
}

// unmarshalLiveRow decodes an l/ row.
func unmarshalLiveRow(b []byte) (liveRow, error) {
	if len(b) != liveRowBytes {
		return liveRow{}, errors.Errorf("live row of %d bytes", len(b))
	}
	return liveRow{
		blocks:    binary.BigEndian.Uint32(b[0:4]),
		live:      binary.BigEndian.Uint32(b[4:8]),
		bytes:     binary.BigEndian.Uint64(b[8:16]),
		liveBytes: binary.BigEndian.Uint64(b[16:24]),
		born:      int64(binary.BigEndian.Uint64(b[24:32])), //nolint:gosec // a Unix time round-trips through uint64.
		died:      int64(binary.BigEndian.Uint64(b[32:40])), //nolint:gosec // a Unix time round-trips through uint64.
		round:     binary.BigEndian.Uint32(b[40:44]),
		spread:    binary.BigEndian.Uint32(b[44:48]),
	}, nil
}

// readLiveRow reads the l/ row of pack id in tx.
func readLiveRow(ctx context.Context, tx kvtx.Tx, id string) (liveRow, bool, error) {
	value, ok, err := tx.Get(ctx, []byte(indexLivePrefix+id))
	if err != nil || !ok {
		return liveRow{}, false, err
	}
	row, err := unmarshalLiveRow(value)
	return row, err == nil, err
}

// seedLiveRow returns the l/ row of a pack written with keys, every block
// live. Its bytes are the extents' sizes, or the pack's size without them.
func seedLiveRow(entry *packfile.PackfileEntry, keys int, extents [][]byte, now time.Time, spread uint32) liveRow {
	bytes := entry.GetSizeBytes()
	if extents != nil {
		bytes = 0
		for _, value := range extents {
			v, _ := parseHashValue(value)
			bytes += uint64(v.size)
		}
	}
	n := uint32(keys) //nolint:gosec // a pack holds far fewer than 2^32 blocks.
	return liveRow{blocks: n, live: n, bytes: bytes, liveBytes: bytes, born: now.Unix(), spread: spread}
}

// liveDelta is the change one transaction makes to a pack's live counts.
type liveDelta struct {
	// blocks is the live blocks gained, negative for lost.
	blocks int64
	// bytes is the value bytes of the blocks whose h row held an extent.
	bytes int64
	// unsized counts the blocks of blocks whose row held no extent, which
	// change the bytes by the pack's mean block size.
	unsized int64
}

// liveDeltas collects the l/ row changes of one transaction by pack id.
type liveDeltas map[string]*liveDelta

// add records that the block whose h row held old gained (sign 1) or lost
// (sign -1) its live copy in the pack old names, when the table maps that
// number to one pack alone.
func (d liveDeltas) add(x *packIndex, old hashValue, sign int64) {
	// Find the pack the number names alone.
	id, ok := x.soleOwner(old.num)
	if !ok {
		return
	}

	// Add to its delta, by size when the row has an extent.
	delta := d[id]
	if delta == nil {
		delta = &liveDelta{}
		d[id] = delta
	}
	delta.blocks += sign
	if old.extent {
		delta.bytes += sign * int64(old.size)
	} else {
		delta.unsized += sign
	}
}

// apply writes each changed l/ row in tx, clamped to the pack's totals. A pack
// with no row is left for the recount to seed.
func (d liveDeltas) apply(ctx context.Context, tx kvtx.Tx, now time.Time) error {
	for id, delta := range d {
		row, ok, err := readLiveRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		bytes := delta.bytes
		if delta.unsized != 0 && row.blocks != 0 {
			bytes += delta.unsized * int64(row.bytes/uint64(row.blocks)) //nolint:gosec // a mean block size fits int64.
		}
		row.live = uint32(clampAdd(int64(row.live), delta.blocks, int64(row.blocks)))   //nolint:gosec // clamped to blocks.
		row.liveBytes = uint64(clampAdd(int64(row.liveBytes), bytes, int64(row.bytes))) //nolint:gosec // clamped to bytes.
		if delta.blocks < 0 {
			row.died = now.Unix()
		}
		if err := tx.Set(ctx, []byte(indexLivePrefix+id), row.marshal()); err != nil {
			return err
		}
	}
	return nil
}

// clampAdd returns v+d kept within 0 and hi.
func clampAdd(v, d, hi int64) int64 {
	return min(max(v+d, 0), hi)
}

// soleOwner returns the pack the table maps num to, when no other pack shares
// the number.
func (x *packIndex) soleOwner(num uint32) (string, bool) {
	// Refuse a number past the table or shared by several packs.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	if int(num) >= len(x.ids) || x.shared[num] {
		return "", false
	}
	id := x.ids[num]
	return id, id != ""
}

// servedElsewhere reports whether an h row naming rowNum proves that a pack
// other than the one numbered own serves the block: rowNum is another number
// the table maps to one registered pack alone. A removed, held, shared or
// unknown number proves nothing, so the block's copy in own still counts.
func (x *packIndex) servedElsewhere(rowNum, own uint32) bool {
	// Only another number the table maps to one pack alone names a server.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	if rowNum == own || int(rowNum) >= len(x.ids) || x.shared[rowNum] {
		return false
	}

	// That pack serves the block while it is registered and not retiring.
	id := x.ids[rowNum]
	return id != "" && x.held[id] == PackRegistered && !x.retiringLocked(id)
}

// readMoves reads the h rows of keys in one read snapshot, before a write
// points them at pack num, and returns the loss of the live copy in each other
// pack a row named.
func (x *packIndex) readMoves(ctx context.Context, keys [][]byte, num uint32) (liveDeltas, error) {
	// Read every row in one snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Decrement the pack each old row named, when it is another pack.
	deltas := make(liveDeltas)
	for _, key := range keys {
		value, ok, err := tx.Get(ctx, hashRowKey(key))
		if err != nil {
			return nil, err
		}
		if old, parsed := parseHashValue(value); ok && parsed && old.num != num {
			deltas.add(x, old, -1)
		}
	}
	return deltas, nil
}

// packNum returns the number of registered or held pack id.
func (x *packIndex) packNum(id string) (uint32, bool) {
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	row, ok := x.rows[id]
	return row.num, ok
}

// scanLiveRows streams every l/ row to fn in one read transaction, skipping a
// row that does not decode.
func (x *packIndex) scanLiveRows(ctx context.Context, fn func(id string, row liveRow)) error {
	// Read the rows in one snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Pass each decodable row on.
	prefix := []byte(indexLivePrefix)
	return tx.ScanPrefix(ctx, prefix, func(key, value []byte) error {
		if row, err := unmarshalLiveRow(value); err == nil {
			fn(string(key[len(prefix):]), row)
		}
		return nil
	})
}

// putCountedRow writes the l/ row a recount counted for pack id, keeping the
// times of the row it replaces, and the recount cursor at the pack when cursor
// is set. A pack with no row is seeded as born at born, its dead blocks dead
// since then. It writes nothing once the pack's p/ row is gone. Returns the row
// written and whether the pack had no row.
func (x *packIndex) putCountedRow(ctx context.Context, id string, row liveRow, born int64, cursor bool) (liveRow, bool, error) {
	var seeded bool
	now := time.Now().Unix()
	err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return x.store.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		// Skip a pack removed meanwhile, and read the row being replaced.
		if _, ok, err := tx.Get(ctx, []byte(indexPackPrefix+id)); err != nil || !ok {
			return err
		}
		prev, had, err := readLiveRow(ctx, tx, id)
		if err != nil {
			return err
		}

		// Keep the row's times, or seed them for a pack with no row.
		seeded = !had
		row.born, row.died = prev.born, prev.died
		switch {
		case !had:
			// The pack's blocks died at unknown times since it was written.
			row.born = born
			if row.live < row.blocks {
				row.died = born
			}
		case row.live < prev.live:
			row.died = now
		}

		// Write the row, and the cursor when stepping the round.
		if err := tx.Set(ctx, []byte(indexLivePrefix+id), row.marshal()); err != nil {
			return err
		}
		if !cursor {
			return nil
		}
		return putRecount(ctx, tx, row.round, id)
	})
	return row, seeded, err
}

// measureSpread counts the distinct registered non-retiring packs, other than
// excludeID, that hold any block in childKeys. It runs in one read snapshot so
// no write transaction waits on it.
func (x *packIndex) measureSpread(ctx context.Context, childKeys [][]byte, excludeID string) (uint32, error) {
	// Skip the snapshot when there are no external children.
	if len(childKeys) == 0 {
		return 0, nil
	}
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return 0, err
	}
	defer tx.Discard()

	// Resolve each child's h row to its registered sole-owner pack.
	packs := make(map[string]struct{})
	for _, key := range childKeys {
		value, ok, err := tx.Get(ctx, hashRowKey(key))
		if err != nil {
			return 0, err
		}
		v, parsed := parseHashValue(value)
		if !ok || !parsed {
			continue
		}
		id, sole := x.soleOwner(v.num)
		if !sole || id == excludeID {
			continue
		}
		if st, known := x.heldState(id); known && st == PackRegistered {
			packs[id] = struct{}{}
		}
	}
	return uint32(len(packs)), nil //nolint:gosec // pack count fits uint32.
}

// clearLiveSpread resets the spread hint on pack id's l/ row after regrouping
// its structure blocks into a new pack.
func (x *packIndex) clearLiveSpread(ctx context.Context, id string) error {
	return kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
		return x.store.NewTransaction(ctx, true)
	}, func(ctx context.Context, tx kvtx.Tx) error {
		row, ok, err := readLiveRow(ctx, tx, id)
		if err != nil || !ok || row.spread == 0 {
			return err
		}
		row.spread = 0
		return tx.Set(ctx, []byte(indexLivePrefix+id), row.marshal())
	})
}
