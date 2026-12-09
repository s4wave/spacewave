//go:build !tinygo

package block_store_s3

import (
	"context"
	"encoding/binary"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/sirupsen/logrus"
)

// PackState is a pack's sweep state: the path a pack takes from the reads to
// its removal.
//
// Invariants:
//   - A pack with no q/ row, or a row naming PackRegistered, is registered.
//     A held pack, quarantined or trashing, is in no read, locate, confirm or
//     listing of the main manifest: only the fallback of a read that every
//     registered pack misses reads it. An h row of a number any held pack
//     holds places, confirms and extents nothing, whichever pack the number
//     maps to, and sends the main lookup to every filter, so a registered
//     pack sharing the number or shadowed by the row still serves its block.
//   - A failed read of a trashing pack's file records a miss on that pack,
//     whichever pack the key's row names.
//   - Remove never deletes an h row: a row with no listed holder keeps the
//     removed number, which reads as a miss that tests every filter.
//   - Every state change takes holdMtx and commits the pack's q/ row before
//     the manifests move, so a restart finds the state the readers last saw
//     or the one about to replace it, never an older one.
//   - The fallback returns a block from a quarantined pack only after the
//     row recording its lift commits, so no block a reader needed is served
//     from a pack that stays removable.
//   - Only Remove drops a held pack from the index, and only a trashing pack
//     with no recorded miss whose entry and file are under trash/ and gone
//     from the store.
type PackState uint8

// The sweep states of a pack.
const (
	// PackRegistered is a pack every read, locate and listing sees, the state
	// of a pack with no q/ row.
	PackRegistered PackState = iota
	// PackQuarantined is a pack held out of the reads, read only by the
	// fallback, which lifts it.
	PackQuarantined
	// PackTrashing is a quarantined pack the command is moving to the trash:
	// the fallback still reads it, and records the read as a miss.
	PackTrashing
	// PackRetiring is a pack the continuous cleaner chose to clean: reads
	// still hit it in the main manifest, while LocateBlocks and
	// ConfirmDurable skip it during the retire dwell before recheck.
	PackRetiring
)

// held reports whether the state holds the pack out of the reads.
func (s PackState) held() bool {
	return s == PackQuarantined || s == PackTrashing
}

// String names the state.
func (s PackState) String() string {
	switch s {
	case PackRegistered:
		return "registered"
	case PackQuarantined:
		return "quarantined"
	case PackTrashing:
		return "trashing"
	case PackRetiring:
		return "retiring"
	default:
		return "unknown"
	}
}

// packHold is the q/ row of a pack: its state, when it entered it, and the
// last fallback read that lifted it or, while it is trashing, missed it.
type packHold struct {
	// state is the pack's state.
	state PackState
	// since is when the pack entered state, in Unix nanoseconds.
	since int64
	// event is when the last lift or miss read the pack, in Unix nanoseconds,
	// or zero when none did. A lift by the command records no key.
	event int64
	// key is the block key the event read.
	key []byte
}

// holdHeader is the bytes of a q/ row before its key: the state and two
// times.
const holdHeader = 17

// marshal encodes the row: the state, the two times, then the key.
func (h packHold) marshal() []byte {
	// Append the fields after the state byte.
	b := make([]byte, 1, holdHeader+len(h.key))
	b[0] = byte(h.state)
	b = binary.BigEndian.AppendUint64(b, uint64(h.since)) //nolint:gosec // A time, not a size.
	b = binary.BigEndian.AppendUint64(b, uint64(h.event)) //nolint:gosec // A time, not a size.
	return append(b, h.key...)
}

func unmarshalPackHold(b []byte) (packHold, error) {
	if len(b) < holdHeader || PackState(b[0]) > PackRetiring {
		return packHold{}, errors.Errorf("pack hold row of %d bytes", len(b))
	}
	return packHold{
		state: PackState(b[0]),
		since: int64(binary.BigEndian.Uint64(b[1:])), //nolint:gosec // A time, not a size.
		event: int64(binary.BigEndian.Uint64(b[9:])), //nolint:gosec // A time, not a size.
		key:   append([]byte(nil), b[holdHeader:]...),
	}, nil
}

// readHolds reads the state of every non-registered pack from the q/ rows.
func readHolds(ctx context.Context, tx kvtx.Tx) (map[string]PackState, error) {
	held := make(map[string]PackState)
	err := tx.ScanPrefix(ctx, []byte(indexHoldPrefix), func(key, value []byte) error {
		hold, err := unmarshalPackHold(value)
		if err != nil {
			return err
		}
		if hold.state != PackRegistered {
			held[string(key[len(indexHoldPrefix):])] = hold.state
		}
		return nil
	})
	return held, errors.Wrap(err, "read pack holds")
}

// writeHolds writes the q/ rows of ids in one transaction. A read-only index
// writes nothing, and its states live in memory until the store closes.
func (x *packIndex) writeHolds(ctx context.Context, ids []string, holds []packHold) error {
	// Open the write transaction.
	if x.readOnly {
		return nil
	}
	tx, err := x.store.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Set each row and commit them together.
	for i, id := range ids {
		if err := tx.Set(ctx, []byte(indexHoldPrefix+id), holds[i].marshal()); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// readHold reads the q/ row of pack id, and false when it has none.
func (x *packIndex) readHold(ctx context.Context, id string) (packHold, bool, error) {
	// Open a read transaction.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return packHold{}, false, err
	}
	defer tx.Discard()

	// Read and decode the row.
	value, ok, err := tx.Get(ctx, []byte(indexHoldPrefix+id))
	if err != nil || !ok {
		return packHold{}, false, err
	}
	hold, err := unmarshalPackHold(value)
	return hold, err == nil, err
}

// setHeldLocked records the state of pack id, which the table holds, in
// memory with its number's count of held packs. Call with mtx held, and
// before the table drops the pack's row.
func (x *packIndex) setHeldLocked(id string, state PackState) {
	// Only a pack the table holds can be held.
	row, ok := x.rows[id]
	if !ok {
		return
	}

	// Count the pack on its number when it becomes held or retiring, and
	// off when it stops.
	_, wasHeld := x.held[id]
	switch {
	case state.held() && !wasHeld:
		x.heldNums[row.num]++
	case !state.held() && wasHeld:
		if x.heldNums[row.num]--; x.heldNums[row.num] <= 0 {
			delete(x.heldNums, row.num)
		}
	}
	_, wasRetiring := x.retiring[id]
	isRetiring := state == PackRetiring
	switch {
	case isRetiring && !wasRetiring:
		x.retiring[id] = struct{}{}
		x.retiringNums[row.num]++
	case !isRetiring && wasRetiring:
		delete(x.retiring, id)
		if x.retiringNums[row.num]--; x.retiringNums[row.num] <= 0 {
			delete(x.retiringNums, row.num)
		}
	}

	// Record the held state by id.
	if state.held() {
		x.held[id] = state
	} else {
		delete(x.held, id)
	}
	x.heldCount.Store(int64(len(x.held)))
}

// heldNumLocked reports whether a held pack holds number num. Call with mtx
// held.
func (x *packIndex) heldNumLocked(num uint32) bool {
	return len(x.heldNums) != 0 && x.heldNums[num] > 0
}

// retiringNumLocked reports whether a retiring pack holds number num. Call with
// mtx held.
func (x *packIndex) retiringNumLocked(num uint32) bool {
	return len(x.retiringNums) != 0 && x.retiringNums[num] > 0
}

// retiringLocked reports whether pack id is retiring. Call with mtx held.
func (x *packIndex) retiringLocked(id string) bool {
	if len(x.retiring) == 0 || id == "" {
		return false
	}
	_, ok := x.retiring[id]
	return ok
}

// setHeld records state for each of packs ids the table holds.
func (x *packIndex) setHeld(ids []string, state PackState) {
	x.mtx.Lock()
	defer x.mtx.Unlock()
	for _, id := range ids {
		x.setHeldLocked(id, state)
	}
}

// distinct returns ids without repeats, in first-seen order.
func distinct(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

// heldLocked reports whether pack id is held. Call with mtx held.
func (x *packIndex) heldLocked(id string) bool {
	if len(x.held) == 0 || id == "" {
		return false
	}
	_, ok := x.held[id]
	return ok
}

// isHeld reports whether pack id is held.
func (x *packIndex) isHeld(id string) bool {
	if x.heldCount.Load() == 0 {
		return false
	}
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	return x.heldLocked(id)
}

// heldState returns the state of pack id, and false when the table lacks it.
func (x *packIndex) heldState(id string) (PackState, bool) {
	// Return retiring first, then any held state, else registered.
	x.mtx.RLock()
	defer x.mtx.RUnlock()
	if _, ok := x.rows[id]; !ok {
		return PackRegistered, false
	}
	if _, ok := x.retiring[id]; ok {
		return PackRetiring, true
	}
	return x.held[id], true
}

// heldPack returns the held pack the key's h row names, or "" when the row
// names a registered or removed pack or there is no row.
func (x *packIndex) heldPack(ctx context.Context, key []byte) (string, error) {
	id, _, err := x.locateAny(ctx, key)
	if err != nil || !x.isHeld(id) {
		return "", err
	}
	return id, nil
}

// heldLocator is the locator of the held manifest: every row, held or not,
// so a row naming a registered or removed pack sends the held lookup to every
// held filter rather than ending it.
type heldLocator struct {
	x *packIndex
}

// Locate returns the pack that holds a block key.
func (l heldLocator) Locate(ctx context.Context, key []byte) (string, bool, error) {
	return l.x.locateAny(ctx, key)
}

// Indexed reports whether every key of the pack is in h rows.
func (l heldLocator) Indexed(id string) bool {
	return l.x.Indexed(id)
}

// Version changes whenever Indexed may answer differently for some pack.
func (l heldLocator) Version() uint64 {
	return l.x.Version()
}

// errNoSweep refuses a sweep on a store it cannot hold packs in.
var errNoSweep = errors.New("the pack sweep needs a store that keeps its packs and has a writable index")

// sweepable reports errNoSweep unless the store can hold its packs: it has an
// index it writes, keeps its packs and merges no tails, so neither
// compaction, reclaim nor a tail merge rewrites or deletes a pack the sweep
// holds. A tail merge picks its pack outside holdMtx, so it could otherwise
// delete a pack quarantined after the pick.
func (s *PackStore) sweepable() error {
	if s.index == nil || s.index.readOnly || !s.keepPacks || s.mergeTailBytes != 0 {
		return errNoSweep
	}
	return nil
}

// Quarantine holds the registered packs ids out of every read, locate and
// listing: a read that misses every registered pack falls back to them and
// lifts the one that serves it. It writes their q/ rows in one transaction
// before any read stops seeing them. A pack already quarantined stays as it
// is, so a repeated call changes nothing; a trashing pack or one the table
// lacks fails the call before any row is written.
func (s *PackStore) Quarantine(ctx context.Context, ids []string) error {
	// Refuse a store whose own passes may rewrite a held pack.
	if err := s.sweepable(); err != nil {
		return err
	}
	if err := s.loadEntries(ctx); err != nil {
		return err
	}
	release, err := s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Choose the registered or retiring packs, refusing any pack past quarantine.
	var move []string
	for _, id := range distinct(ids) {
		state, ok := s.index.heldState(id)
		switch {
		case !ok:
			return errors.Errorf("quarantine pack %s: the index holds no such pack", id)
		case state == PackTrashing:
			return errors.Errorf("quarantine pack %s: it is trashing", id)
		case state == PackRegistered || state == PackRetiring:
			move = append(move, id)
		}
	}
	if len(move) == 0 {
		return nil
	}

	// Write their rows, then hold them out of the reads.
	now := time.Now().UnixNano()
	holds := make([]packHold, len(move))
	for i := range holds {
		holds[i] = packHold{state: PackQuarantined, since: now}
	}
	if err := s.index.writeHolds(ctx, move, holds); err != nil {
		return err
	}
	s.setHolds(move, PackQuarantined)
	s.le.WithField("packs", len(move)).Info("quarantined packs")
	return nil
}

// Lift returns the quarantined packs ids to the registered state, recording
// the lift without a block, as the command's own lift. A registered pack
// stays as it is; a trashing pack fails the call, since only a restore
// returns it.
func (s *PackStore) Lift(ctx context.Context, ids []string) error {
	// Lift nothing on a store that holds nothing.
	if s.index == nil {
		return errNoSweep
	}
	if err := s.loadEntries(ctx); err != nil {
		return err
	}
	release, err := s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Choose the quarantined or retiring packs.
	var move []string
	for _, id := range distinct(ids) {
		state, ok := s.index.heldState(id)
		switch {
		case !ok:
			return errors.Errorf("lift pack %s: the index holds no such pack", id)
		case state == PackTrashing:
			return errors.Errorf("lift pack %s: it is trashing", id)
		case state == PackQuarantined || state == PackRetiring:
			move = append(move, id)
		}
	}
	if len(move) == 0 {
		return nil
	}

	// Record the lifts, then return the packs to the reads.
	now := time.Now().UnixNano()
	holds := make([]packHold, len(move))
	for i := range holds {
		holds[i] = packHold{state: PackRegistered, since: now, event: now}
	}
	if err := s.index.writeHolds(ctx, move, holds); err != nil {
		return err
	}
	s.setHolds(move, PackRegistered)
	return nil
}

// noteFallback records that a fallback read block ref from pack id: a
// quarantined pack is lifted, and a trashing pack records the miss, each in
// the one transaction that writes its row. The read returns the block only
// after it, so no block a reader needed is served from a pack that stays
// removable. A trashing pack records its first miss only: the command asks
// only whether one was recorded, and a reader retrying a block in the trash
// writes nothing more.
func (s *PackStore) noteFallback(ctx context.Context, id string, ref *block.BlockRef) error {
	// Serialize with the other moves of the pack's state.
	release, err := s.holdMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	state, known := s.index.heldState(id)
	if !known {
		// A Remove ran after the read found the block: the pack's objects
		// sit in the trash until the purge, so leave the operator the
		// evidence to restore it.
		s.le.WithFields(logrus.Fields{"pack": id, "block": ref.MarshalString()}).
			Error("a read needed a pack removed while it read")
		return nil
	}
	if !state.held() {
		return nil
	}

	// Record the read, and lift a quarantined pack.
	now := time.Now().UnixNano()
	key := packfile.BlockKey(ref.GetHash())
	hold := packHold{state: PackRegistered, since: now, event: now, key: key}
	if state == PackTrashing {
		prev, _, err := s.index.readHold(ctx, id)
		if err != nil || prev.event != 0 {
			return err
		}
		hold = packHold{state: PackTrashing, since: prev.since, event: now, key: key}
	}
	if err := s.index.writeHolds(ctx, []string{id}, []packHold{hold}); err != nil {
		return errors.Wrap(err, "record the fallback read of pack "+id)
	}

	// Log the miss, or publish the lift in memory and log it.
	le := s.le.WithFields(logrus.Fields{"pack": id, "block": ref.MarshalString()})
	if state == PackTrashing {
		le.Warn("a read missed a trashing pack")
		return nil
	}
	s.setHolds([]string{id}, PackRegistered)
	if GetReclaimMode() == ReclaimContinuous {
		SetReclaimMode(ReclaimOff)
		le.Error("lifted a quarantined pack on a read; switched continuous reclaim off")
		return nil
	}
	le.Info("lifted a quarantined pack on a read")
	return nil
}

// setHolds moves packs ids to state in memory: under bcast, the published
// entries move between the main and the held manifest with the index's state,
// adding to the destination before dropping from the source, so a concurrent
// read finds each pack in one of them. Call with holdMtx held, after the rows
// are written.
func (s *PackStore) setHolds(ids []string, state PackState) {
	s.holdMoves.Add(1)
	defer s.holdMoves.Add(1)
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		// Choose the source and destination of the move.
		from, to := s.entries, s.heldEntries
		fromStore, toStore := s.packs, s.held
		if !state.held() {
			from, to = to, from
			fromStore, toStore = toStore, fromStore
		}

		// Add the published entries to the destination.
		var moved []*packfile.PackfileEntry
		var movedIDs []string
		for _, id := range ids {
			if entry := from[id]; entry != nil {
				moved = append(moved, entry)
				movedIDs = append(movedIDs, id)
				to[id] = entry
			}
		}
		toStore.ApplyManifestDelta(moved, nil)

		// Flip the index's state, then drop the entries from the source.
		s.index.setHeld(ids, state)
		for _, id := range movedIDs {
			delete(from, id)
		}
		fromStore.ApplyManifestDelta(nil, movedIDs)
	})
}

// movedSince reports whether a manifest move ran at any point since
// holdMoves read moves.
func (s *PackStore) movedSince(moves uint64) bool {
	return moves&1 == 1 || s.holdMoves.Load() != moves
}

// publishHeld publishes the held pack the index places ref in, reading its
// entry from the index, and reports whether any pack is held.
func (s *PackStore) publishHeld(ctx context.Context, ref *block.BlockRef) (bool, error) {
	// Find the held pack the key's row names.
	if s.index == nil || s.index.heldCount.Load() == 0 || ref.GetEmpty() {
		return false, nil
	}
	id, err := s.index.heldPack(ctx, packfile.BlockKey(ref.GetHash()))
	if err != nil || id == "" {
		return true, err
	}

	// Read and publish its entry unless it is published.
	var published bool
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		published = s.heldEntries[id] != nil
	})
	if published {
		return true, nil
	}
	entries, err := s.index.readEntries(ctx, []string{id})
	if err != nil {
		return true, err
	}
	s.updateEntries(entries, nil)
	return true, nil
}

// trashedRead records the read of ref as a miss when err is a read of failed,
// the held pack whose read failed, that found its file gone to the trash
// while it is trashing, and returns err naming the pack. The command then
// restores the pack rather than remove it. The pack is the one the held
// lookup tried, whichever pack the key's row names, since a row of a removed
// or shared number sends the lookup to every held filter.
func (s *PackStore) trashedRead(ctx context.Context, failed string, ref *block.BlockRef, err error) error {
	// Leave any other failure as it is.
	if failed == "" || !errors.Is(err, ErrNotFound) {
		return err
	}
	if state, _ := s.index.heldState(failed); state != PackTrashing {
		return err
	}

	// Record the miss, then fail the read.
	if nerr := s.noteFallback(ctx, failed, ref); nerr != nil {
		return nerr
	}
	return errors.Wrapf(err, "pack %s is in the trash", failed)
}

// readHeld reads a block every registered pack lacks from the held packs,
// lifting the quarantined pack that serves it, or nil when none holds it.
func (s *PackStore) readHeld(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Publish the held pack the index places the block in.
	holding, err := s.publishHeld(ctx, ref)
	if err != nil || !holding {
		return nil, err
	}

	// Read it, and record the read before returning the block.
	stored, id, err := s.held.GetStoredBlockPack(ctx, ref)
	if err != nil {
		return nil, s.trashedRead(ctx, id, ref, err)
	}
	if stored == nil {
		return nil, nil
	}
	if err := s.noteFallback(ctx, id, ref); err != nil {
		return nil, err
	}
	return stored, nil
}

// statHeld is readHeld for StatBlock.
func (s *PackStore) statHeld(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	// Publish the held pack the index places the block in.
	holding, err := s.publishHeld(ctx, ref)
	if err != nil || !holding {
		return nil, err
	}

	// Stat it, and record the read before answering.
	stat, id, err := s.held.StatBlockPack(ctx, ref)
	if err != nil {
		return nil, s.trashedRead(ctx, id, ref, err)
	}
	if stat == nil {
		return nil, nil
	}
	if err := s.noteFallback(ctx, id, ref); err != nil {
		return nil, err
	}
	return stat, nil
}

// PackHold is the sweep state of a pack and its last fallback read or lift.
type PackHold struct {
	// ID is the pack.
	ID string
	// State is the pack's state.
	State PackState
	// Since is when the pack entered its state, in Unix nanoseconds, or zero
	// for a registered pack the sweep never moved.
	Since int64
	// Event is when the last lift or miss read the pack, in Unix nanoseconds,
	// or zero when none did.
	Event int64
	// Key is the block key the event read, empty for a lift by the command.
	Key []byte
	// Absent is set for a pack the store's table lacks: removed, or never
	// registered.
	Absent bool
}

// Holds returns the sweep state of packs ids, in order, or of every pack the
// sweep moved when ids is empty, sorted by id, as the q/ rows record them. A
// pack the sweep never moved is registered with no record, and one the table
// lacks is absent. A read-only index records nothing, so its view omits the
// lifts it kept in memory.
func (s *PackStore) Holds(ctx context.Context, ids []string) ([]PackHold, error) {
	// Read the q/ rows in one snapshot, after the table loads.
	if s.index == nil {
		return nil, errNoSweep
	}
	if err := s.loadEntries(ctx); err != nil {
		return nil, err
	}
	return s.index.holds(ctx, ids)
}

// holds reads the q/ rows of packs ids in one snapshot, as Holds returns them.
func (x *packIndex) holds(ctx context.Context, ids []string) ([]PackHold, error) {
	// Open one read snapshot.
	tx, err := x.store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()

	// Read every row when no pack is named.
	decode := func(id string, value []byte) (PackHold, error) {
		hold, err := unmarshalPackHold(value)
		_, known := x.heldState(id)
		return PackHold{ID: id, State: hold.state, Since: hold.since, Event: hold.event, Key: hold.key, Absent: !known}, err
	}
	var out []PackHold
	if len(ids) == 0 {
		err := tx.ScanPrefix(ctx, []byte(indexHoldPrefix), func(key, value []byte) error {
			hold, err := decode(string(key[len(indexHoldPrefix):]), value)
			out = append(out, hold)
			return err
		})
		return out, errors.Wrap(err, "read pack holds")
	}

	// Read the named packs' rows.
	out = make([]PackHold, len(ids))
	for i, id := range ids {
		value, ok, err := tx.Get(ctx, []byte(indexHoldPrefix+id))
		if err != nil {
			return nil, err
		}
		_, known := x.heldState(id)
		out[i] = PackHold{ID: id, Absent: !known}
		if ok {
			if out[i], err = decode(id, value); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// Packs returns every pack the store has registered, held ones included,
// sorted by id. With an index it reads the index's entries, and lists the
// bucket only when the index holds no pack.
func (s *PackStore) Packs(ctx context.Context) ([]*packfile.PackfileEntry, error) {
	// Publish every registered entry.
	if err := s.loadAll(ctx); err != nil {
		return nil, err
	}

	// Copy them out in id order.
	var out []*packfile.PackfileEntry
	s.bcast.HoldLock(func(func(), func() <-chan struct{}) {
		out = slices.AppendSeq(slices.Collect(maps.Values(s.entries)), maps.Values(s.heldEntries))
	})
	slices.SortFunc(out, func(a, b *packfile.PackfileEntry) int { return strings.Compare(a.GetId(), b.GetId()) })
	return out, nil
}
