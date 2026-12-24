package packcopy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"maps"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
)

// Row kinds of a fetch queue, each the first byte of its keys.
const (
	// kindFetchSeen marks a block some run reached: block key. Every seen
	// block is read with its children seen, or queued in a lane, or dropped.
	kindFetchSeen = 's'
	// kindFetchLocal queues a block to look up locally: block key.
	kindFetchLocal = 'l'
	// kindFetchRemote queues a block to fetch: pack id, 0, offset in 8
	// bytes, block key. Key order is the order of the blocks in the packs.
	kindFetchRemote = 'r'
	// kindFetchWaiting queues a block the cache holds whose decoding reads
	// other blocks: block key.
	kindFetchWaiting = 'w'
	// kindFetchType holds a saved type: type number in 4 bytes.
	kindFetchType = 't'
	// kindFetchUndecoded marks a block read by its recorded refs alone: block
	// key, with its row. It goes once a type arrives.
	kindFetchUndecoded = 'u'
	// kindFetchHeld keeps a ref the pass did not follow whose target the
	// placed store holds: the target's block key.
	kindFetchHeld = 'h'
)

// fetchLane selects one of the queue's lanes.
type fetchLane int

const (
	// laneLocal holds the blocks no local source was asked for.
	laneLocal fetchLane = iota
	// laneRemote holds the blocks no local source has.
	laneRemote
	// laneWaiting holds the blocks to decode once the others are read.
	laneWaiting
	// laneCount is the number of lanes.
	laneCount
)

// Values of a seen row.
var (
	// seenUntyped marks a block reached without a type so far.
	seenUntyped = []byte{1}
	// seenTyped marks a block queued with a type.
	seenTyped = []byte{2}
)

// lanePrefixes are the key prefixes of the lanes.
var lanePrefixes = [laneCount][]byte{{kindFetchLocal}, {kindFetchRemote}, {kindFetchWaiting}}

// fetchRow is one queued block.
type fetchRow struct {
	// key is the row's key.
	key []byte
	// ref is the block.
	ref *block.BlockRef
	// typ is the block's type, nil when unknown.
	typ any
	// typeID is the number of typ, zero for none.
	typeID uint32
	// tries counts the block's failed reads.
	tries uint32
	// leaf marks an undecoded block whose source recorded no refs.
	leaf bool
}

// marshal returns the row's value.
func (r *fetchRow) marshal() ([]byte, error) {
	return (&FetchRow{Ref: r.ref, Type: r.typeID, Tries: r.tries, Leaf: r.leaf}).MarshalVT()
}

// fetchChange is what one batch does to the queue.
type fetchChange struct {
	// finished leave the queue.
	finished []*fetchRow
	// missed move from the local lane to places in the remote lane.
	missed []*fetchRow
	// places holds the place of each missed block.
	places []block_store_s3.BlockPlace
	// waiting move to the waiting lane.
	waiting []*fetchRow
	// retried stay in the queue with their new count of tries.
	retried []*fetchRow
	// undecoded were read by their recorded refs alone.
	undecoded []*fetchRow
	// held are refs not followed whose targets the placed store holds.
	held []HeldRef
	// reached join the local lane, unless some run reached them before. One
	// reached without a type joins it again with the first type that arrives,
	// since only its bytes show whether its recorded refs lack a child.
	reached []TypedRef
}

// fetchQueue is the saved position of a fetch pass. It is not safe for
// concurrent use.
type fetchQueue struct {
	// store holds the rows.
	store kvtx.Store
	// typer saves and loads types, nil for an untyped pass.
	typer SavingTyper
	// cursors are the last key taken from each lane, nil at its start.
	cursors [laneCount][]byte
	// packs counts the rows of the remote lane by pack. A row queued again
	// under its key counts twice until takeRemote reads its pack, so a count
	// can be high and never low.
	packs map[string]int
	// types are the types by number, less one.
	types []any
	// typeIDs numbers the types by their saved form.
	typeIDs map[string]uint32
}

// open binds the queue to store and loads its types, and reports whether it
// emptied the queue. A block read without its type can lose everything below
// it, so a queue with a type that does not load starts again from the roots.
// The walk then finds each block an earlier run read in the cache.
func (q *fetchQueue) open(ctx context.Context, store kvtx.Store, typer SavingTyper) (bool, error) {
	// Load the types.
	q.store, q.typer = store, typer
	q.packs = make(map[string]int)
	loaded, err := q.loadTypes(ctx)
	if err != nil {
		return false, err
	}
	if loaded {
		return false, errors.Wrap(q.countPacks(ctx), "count the queued blocks of each pack")
	}

	// Start again.
	if err := q.reset(ctx); err != nil {
		return false, errors.Wrap(err, "empty the queue")
	}
	return true, nil
}

// countPacks counts the saved rows of the remote lane by pack.
func (q *fetchQueue) countPacks(ctx context.Context) error {
	// Scan the keys in one snapshot.
	tx, err := q.store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return tx.ScanPrefixKeys(ctx, lanePrefixes[laneRemote], func(key []byte) error {
		q.packs[string(remoteRowPack(key))]++
		return nil
	})
}

// fetchResetSlice is the number of rows one transaction of a reset deletes.
const fetchResetSlice = 16384

// reset empties the queue in slices. The types go last: a reset that stops
// partway leaves the type that did not load, so the next open resets again and
// never resumes half a queue.
func (q *fetchQueue) reset(ctx context.Context) error {
	for _, kind := range []byte{
		kindFetchSeen, kindFetchLocal, kindFetchRemote, kindFetchWaiting, kindFetchUndecoded, kindFetchHeld, kindFetchType,
	} {
		var last []byte
		for {
			n, key, err := q.deleteSlice(ctx, kind, last)
			if err != nil {
				return err
			}
			if n < fetchResetSlice {
				break
			}
			last = key
		}
	}
	q.types, q.typeIDs = nil, make(map[string]uint32)
	return nil
}

// deleteSlice deletes up to fetchResetSlice rows of kind after the key last,
// nil for the first slice, and returns how many and the last key it deleted.
// Starting there keeps a slice from passing the rows deleted before it, which
// a store can hold until it compacts.
func (q *fetchQueue) deleteSlice(ctx context.Context, kind byte, last []byte) (int, []byte, error) {
	// Open the transaction.
	tx, err := q.store.NewTransaction(ctx, true)
	if err != nil {
		return 0, nil, err
	}
	defer tx.Discard()

	// Collect the keys.
	it := tx.Iterate(ctx, []byte{kind}, true, false)
	defer it.Close()
	start := []byte{kind}
	if last != nil {
		start = append(bytes.Clone(last), 0)
	}
	if err := it.Seek(start); err != nil {
		return 0, nil, err
	}
	var keys [][]byte
	for ok := it.Valid(); ok && len(keys) < fetchResetSlice; ok = it.Next() {
		keys = append(keys, bytes.Clone(it.Key()))
	}
	if err := it.Err(); err != nil {
		return 0, nil, err
	}

	// Delete them once the iterator is closed.
	it.Close()
	for _, key := range keys {
		if err := tx.Delete(ctx, key); err != nil {
			return 0, nil, err
		}
	}
	if len(keys) != 0 {
		last = keys[len(keys)-1]
	}
	return len(keys), last, tx.Commit(ctx)
}

// loadTypes reads the saved types, and reports whether every one loaded.
func (q *fetchQueue) loadTypes(ctx context.Context) (bool, error) {
	// Read the types in the order of their numbers.
	q.types, q.typeIDs = nil, make(map[string]uint32)
	tx, err := q.store.NewTransaction(ctx, false)
	if err != nil {
		return false, err
	}
	defer tx.Discard()
	it := tx.Iterate(ctx, []byte{kindFetchType}, true, false)
	defer it.Close()
	for it.Next() {
		data, err := it.ValueCopy(nil)
		if err != nil {
			return false, err
		}

		// Load the type. A pass without a typer uses none.
		var typ any
		if q.typer != nil {
			var ok bool
			if typ, ok, err = q.typer.LoadType(data); err != nil {
				return false, errors.Wrap(err, "load a saved type")
			}
			if !ok {
				return false, nil
			}
		}
		q.types = append(q.types, typ)
		q.typeIDs[string(data)] = uint32(len(q.types)) //nolint:gosec // few types.
	}
	return true, it.Err()
}

// take returns the next rows of lane in key order, at most limit, without
// removing them. After the last row it starts again from the first, and it
// returns none only when the lane is empty.
func (q *fetchQueue) take(ctx context.Context, lane fetchLane, limit int) ([]*fetchRow, error) {
	// Open the lane.
	tx, err := q.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	it := tx.Iterate(ctx, lanePrefixes[lane], true, false)
	defer it.Close()

	// Move past the last row taken, or back to the start.
	valid := false
	if cursor := q.cursors[lane]; cursor != nil {
		if err := it.Seek(append(bytes.Clone(cursor), 0)); err != nil {
			return nil, err
		}
		valid = it.Valid()
	}
	if !valid && it.Err() == nil {
		if err := it.Seek(lanePrefixes[lane]); err != nil {
			return nil, err
		}
		valid = it.Valid()
	}

	// Decode the rows.
	var rows []*fetchRow
	for ; valid && len(rows) < limit; valid = it.Next() {
		row, err := q.decodeRow(it)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if err := it.Err(); err != nil {
		return nil, err
	}

	// Remember the last row.
	if len(rows) != 0 {
		q.cursors[lane] = rows[len(rows)-1].key
	}
	return rows, nil
}

// takeRemote returns the next rows of the remote lane, at most limit, without
// removing them: those of the pack with the most rows, then of the next, each
// in the order of their places. A pack with few rows waits while others have
// more, so what the walk reaches later joins its rows and shares their
// requests. It returns none only when the lane is empty.
//
// It sorts the packs with rows and opens one iterator for each pack it reads.
func (q *fetchQueue) takeRemote(ctx context.Context, limit int) ([]*fetchRow, error) {
	// Order the packs by their rows, and equal ones by id.
	packs := slices.SortedFunc(maps.Keys(q.packs), func(a, b string) int {
		return cmp.Or(cmp.Compare(q.packs[b], q.packs[a]), cmp.Compare(a, b))
	})

	// Read the packs in turn.
	tx, err := q.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	var rows []*fetchRow
	for _, pack := range packs {
		if len(rows) >= limit {
			break
		}
		if rows, err = q.takePack(ctx, tx, pack, rows, limit); err != nil {
			return nil, err
		}
	}
	return rows, nil
}

// takePack appends the rows of pack to rows, up to limit in all, and corrects
// the pack's count when it read every row.
func (q *fetchQueue) takePack(ctx context.Context, tx kvtx.Tx, pack string, rows []*fetchRow, limit int) ([]*fetchRow, error) {
	// Decode the rows.
	it := tx.Iterate(ctx, remotePackPrefix(pack), true, false)
	defer it.Close()
	start := len(rows)
	for it.Next() {
		if len(rows) == limit {
			return rows, nil
		}
		row, err := q.decodeRow(it)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	if err := it.Err(); err != nil {
		return nil, err
	}

	// Correct the count.
	if n := len(rows) - start; n != 0 {
		q.packs[pack] = n
	} else {
		delete(q.packs, pack)
	}
	return rows, nil
}

// decodeRow decodes the row it is at.
func (q *fetchQueue) decodeRow(it kvtx.Iterator) (*fetchRow, error) {
	// Decode the value.
	value, err := it.Value()
	if err != nil {
		return nil, err
	}
	msg := &FetchRow{}
	if err := msg.UnmarshalVT(value); err != nil {
		return nil, errors.Wrap(err, "decode a queued block")
	}

	// Look its type up by number.
	row := &fetchRow{key: bytes.Clone(it.Key()), ref: msg.GetRef(), typeID: msg.GetType(), tries: msg.GetTries()}
	if id := int(row.typeID); id > len(q.types) {
		return nil, errors.Errorf("queued block has type %d of %d", id, len(q.types))
	} else if id != 0 {
		row.typ = q.types[id-1]
	}
	return row, nil
}

// countChange follows a committed change in the counts of the packs.
func (q *fetchQueue) countChange(change *fetchChange) {
	// Count the rows that joined the lane.
	for _, place := range change.places {
		q.packs[place.Pack]++
	}

	// Take off those that left it.
	for _, rows := range [][]*fetchRow{change.finished, change.waiting} {
		for _, row := range rows {
			if row.key[0] != kindFetchRemote {
				continue
			}
			pack := string(remoteRowPack(row.key))
			if q.packs[pack]--; q.packs[pack] <= 0 {
				delete(q.packs, pack)
			}
		}
	}
}

// apply commits change in one transaction and returns how many blocks joined
// the queue.
func (q *fetchQueue) apply(ctx context.Context, change *fetchChange) (int, error) {
	// Open the transaction.
	tx, err := q.store.NewTransaction(ctx, true)
	if err != nil {
		return 0, err
	}
	defer tx.Discard()

	// Remove the finished rows, and count the failed reads of the retried.
	for _, row := range change.finished {
		if err := tx.Delete(ctx, row.key); err != nil {
			return 0, err
		}
	}
	for _, row := range change.retried {
		if err := q.set(ctx, tx, row.key, row); err != nil {
			return 0, err
		}
	}

	// Move the missed rows to their places.
	for i, row := range change.missed {
		if err := tx.Delete(ctx, row.key); err != nil {
			return 0, err
		}
		if err := q.set(ctx, tx, remoteRowKey(row.ref, change.places[i]), row); err != nil {
			return 0, err
		}
	}

	// Move the waiting rows to their lane.
	for _, row := range change.waiting {
		if err := tx.Delete(ctx, row.key); err != nil {
			return 0, err
		}
		key := append([]byte{kindFetchWaiting}, packfile.BlockKey(row.ref.GetHash())...)
		if err := q.set(ctx, tx, key, row); err != nil {
			return 0, err
		}
	}

	// Mark the undecoded blocks, save one read untyped whose type arrived
	// while it was queued: its typed row decides.
	for _, row := range change.undecoded {
		key := packfile.BlockKey(row.ref.GetHash())
		if row.typeID == 0 {
			seen, _, err := tx.Get(ctx, append([]byte{kindFetchSeen}, key...))
			if err != nil {
				return 0, err
			}
			if bytes.Equal(seen, seenTyped) {
				continue
			}
		}
		if err := q.set(ctx, tx, append([]byte{kindFetchUndecoded}, key...), row); err != nil {
			return 0, err
		}
	}

	// Keep the refs not followed. Another ref may reach their targets yet.
	for _, h := range change.held {
		value, err := (&FetchHeld{Block: h.Block, Target: h.Target}).MarshalVT()
		if err != nil {
			return 0, err
		}
		if err := tx.Set(ctx, append([]byte{kindFetchHeld}, packfile.BlockKey(h.Target.GetHash())...), value); err != nil {
			return 0, err
		}
	}

	// Queue the blocks no run reached before, or none reached with a type.
	added := 0
	for _, t := range change.reached {
		if t.Ref.GetEmpty() {
			continue
		}
		key := packfile.BlockKey(t.Ref.GetHash())
		seenKey := append([]byte{kindFetchSeen}, key...)
		seen, found, err := tx.Get(ctx, seenKey)
		if err != nil {
			return 0, err
		}
		mark := seenUntyped
		if t.Type != nil && q.typer != nil {
			mark = seenTyped
		}
		if found && (bytes.Equal(seen, seenTyped) || bytes.Equal(mark, seenUntyped)) {
			continue
		}
		if err := tx.Set(ctx, seenKey, mark); err != nil {
			return 0, err
		}
		if found {
			if err := tx.Delete(ctx, append([]byte{kindFetchUndecoded}, key...)); err != nil {
				return 0, err
			}
		}
		row := &fetchRow{ref: t.Ref}
		if row.typeID, err = q.typeID(ctx, tx, t.Type); err != nil {
			return 0, err
		}
		if err := q.set(ctx, tx, append([]byte{kindFetchLocal}, key...), row); err != nil {
			return 0, err
		}
		added++
	}

	// Commit, then count what changed.
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	q.countChange(change)
	return added, nil
}

// set writes row under key.
func (q *fetchQueue) set(ctx context.Context, tx kvtx.Tx, key []byte, row *fetchRow) error {
	value, err := row.marshal()
	if err != nil {
		return err
	}
	return tx.Set(ctx, key, value)
}

// typeID returns the number of typ, saving a new type through tx. A failed
// commit of tx ends the pass, so the numbers in memory never outlive it.
func (q *fetchQueue) typeID(ctx context.Context, tx kvtx.Tx, typ any) (uint32, error) {
	// Look the type up by its saved form.
	if typ == nil || q.typer == nil {
		return 0, nil
	}
	data, err := q.typer.SaveType(typ)
	if err != nil {
		return 0, errors.Wrap(err, "save a type")
	}
	if id, ok := q.typeIDs[string(data)]; ok {
		return id, nil
	}

	// Number a new type.
	q.types = append(q.types, typ)
	id := uint32(len(q.types)) //nolint:gosec // few types.
	q.typeIDs[string(data)] = id
	return id, tx.Set(ctx, binary.BigEndian.AppendUint32([]byte{kindFetchType}, id), data)
}

// remoteRowKey returns the key of a block at place in the remote lane.
func remoteRowKey(ref *block.BlockRef, place block_store_s3.BlockPlace) []byte {
	key := binary.BigEndian.AppendUint64(remotePackPrefix(place.Pack), uint64(place.Off)) //nolint:gosec // an offset is not negative.
	return append(key, packfile.BlockKey(ref.GetHash())...)
}

// remotePackPrefix returns the prefix of the keys of pack's rows in the remote
// lane. A pack id holds no zero byte.
func remotePackPrefix(pack string) []byte {
	return append(append([]byte{kindFetchRemote}, pack...), 0)
}

// remoteRowPack returns the pack id in key, a key of the remote lane.
func remoteRowPack(key []byte) []byte {
	pack, _, _ := bytes.Cut(key[1:], []byte{0})
	return pack
}

// eachStranded calls fn with each ref not followed whose target no run reached.
func (q *fetchQueue) eachStranded(ctx context.Context, fn func(HeldRef) error) error {
	// Scan the refs in one snapshot.
	tx, err := q.store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return tx.ScanPrefix(ctx, []byte{kindFetchHeld}, func(key, value []byte) error {
		// Skip a target the walk reached.
		seen, err := tx.Exists(ctx, append([]byte{kindFetchSeen}, key[1:]...))
		if err != nil || seen {
			return err
		}
		msg := &FetchHeld{}
		if err := msg.UnmarshalVT(value); err != nil {
			return errors.Wrap(err, "decode a held ref's row")
		}
		return fn(HeldRef{Block: msg.GetBlock(), Target: msg.GetTarget()})
	})
}

// eachUndecoded calls fn with each block read by its recorded refs alone.
func (q *fetchQueue) eachUndecoded(ctx context.Context, fn func(UndecodedBlock) error) error {
	// Scan the marks in one snapshot.
	tx, err := q.store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	return tx.ScanPrefix(ctx, []byte{kindFetchUndecoded}, func(_, value []byte) error {
		msg := &FetchRow{}
		if err := msg.UnmarshalVT(value); err != nil {
			return errors.Wrap(err, "decode an undecoded block's row")
		}
		return fn(UndecodedBlock{Ref: msg.GetRef(), Typed: msg.GetType() != 0, Leaf: msg.GetLeaf()})
	})
}
