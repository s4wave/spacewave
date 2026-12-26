package packahead

import (
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/packfile/packahead/packtable"
)

// openTable opens the Log's table and its finalized packs, which it returns at
// their places in names. It takes the table an earlier Log closed in
// Options.TableFile when that one covers exactly the finalized packs of the
// directory, and otherwise fills a new table from every pack's index.
func (l *Log) openTable(names []packName) ([]*pack, error) {
	// Adopt the table and open the packs without reading their indexes.
	started := time.Now()
	defer func() { l.opened.Packs, l.opened.Load = len(names), time.Since(started) }()
	var finals []*pack
	switch path, kind := l.opts.TableFile, os.Getenv(TableEnv); {
	case path == "":
		l.table = newLocationTable(len(names))
	case kind == tableMap || kind == tableFill:
		// Free the memory of a table that no Log would adopt.
		l.opened.Filled = packtable.Remove(path)
		l.table = newLocationTable(len(names))
	default:
		// Create the file's directory for this user alone. Without one the
		// table stays on the heap, and Filled says why.
		_ = os.MkdirAll(filepath.Dir(path), 0o700) // #nosec G703 -- the caller chooses the path.
		table, err := packtable.Open(path, len(names)*minPackEntries, func(states []*packtable.PackState) error {
			var err error
			finals, err = adoptStates(names, states)
			return err
		})
		l.table, l.opened.Filled = table, err
		if table.HasFile() {
			l.tableFile = table
		} else {
			l.tableErr = err
		}
		if err == nil {
			l.opened.Adopted = true
			l.takeSlots(names, finals)
			return finals, nil
		}
	}

	// Fill the table from the packs, a later pack having a higher slot.
	for i := range names {
		names[i].slot = uint32(i) //nolint:gosec // bounded by the files of a directory.
	}
	l.packSlots = make([]*pack, len(names))
	return loadPacks(names, l.table)
}

// adoptStates opens the finalized packs among names, which must be exactly the
// ones states describes. It returns them at their places in names.
func adoptStates(names []packName, states []*packtable.PackState) ([]*pack, error) {
	// Match each pack of the directory to its state.
	bySeq := make(map[uint64]*packtable.PackState, len(states))
	for _, state := range states {
		bySeq[state.GetSeq()] = state
	}
	matched := 0
	for _, name := range names {
		if name.ext != packExt {
			continue
		}
		if state := bySeq[name.seq]; state == nil || state.GetId() != name.id {
			return nil, errors.Errorf("the table does not cover pack %s", seqText(name.seq))
		}
		matched++
	}
	if matched != len(states) {
		return nil, errors.Errorf("the table covers %d packs and the directory holds %d", len(states), matched)
	}

	// Open them.
	return openPacks(names, func() func(packName) (*pack, error) {
		return func(name packName) (*pack, error) { return openAdopted(name, bySeq[name.seq]) }
	})
}

// openAdopted opens the finalized pack that state describes.
func openAdopted(name packName, state *packtable.PackState) (*pack, error) {
	// Open the file, and refuse one that changed since.
	f, err := os.Open(name.path) // #nosec G703 -- a pack name listed in the Log's directory.
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && info.Size() != state.GetSize() {
		err = errors.Errorf("the pack holds %d bytes, and the table expects %d", info.Size(), state.GetSize())
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &pack{
		seq: name.seq, slot: state.GetNumber(), path: name.path, f: f, state: packFinal, id: name.id,
		written: state.GetSize(), blocks: int(state.GetBlocks()), bloom: state.GetBloomFilter(),
	}, nil
}

// takeSlots keeps the slots of the adopted packs, which the table's locations
// name, and gives the unfinalized packs of names unused ones, a later pack a
// higher one. A recovered pack may then have a lower slot than an adopted one.
// Where both hold a value, either location serves it.
func (l *Log) takeSlots(names []packName, finals []*pack) {
	// Find the slots the adopted packs use.
	n := 0
	for i, p := range finals {
		if p != nil {
			names[i].slot = p.slot
			n = max(n, int(p.slot)+1)
		}
	}
	used := make([]bool, n)
	for _, p := range finals {
		if p != nil {
			used[p.slot] = true
		}
	}
	for slot, taken := range slices.Backward(used) {
		if !taken {
			l.freeSlots = append(l.freeSlots, uint32(slot)) //nolint:gosec // below n.
		}
	}

	// Give the others the rest, the lowest first.
	for i := range names {
		if names[i].ext == packExt {
			continue
		}
		if k := len(l.freeSlots); k != 0 {
			names[i].slot, l.freeSlots = l.freeSlots[k-1], l.freeSlots[:k-1]
			continue
		}
		names[i].slot = uint32(n) //nolint:gosec // bounded by the files of a directory.
		n++
	}
	l.packSlots = make([]*pack, n)
}

// closeTable leaves the table's file to the next Open. It runs once no writer,
// sync, eviction or maintenance step is left. A reader that comes later gets
// ErrClosed.
func (l *Log) closeTable() {
	// Take the table from the readers.
	if l.tableFile == nil {
		return
	}
	table := l.tableFile
	l.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		l.table, l.tableFile, l.tableClosed = &mapTable{}, nil, true
	})

	// A failed pack can leave an acknowledged value without a location, though
	// a finalized pack holds it. Reading every index finds it again.
	if l.failureVersion.Load() != 0 {
		l.tableErr = errors.New("a pack failed, so the next open reads every index")
		if err := table.Discard(); err != nil {
			l.tableErr = err
		}
		return
	}

	// Drop the values of the packs the next Open recovers, since it locates
	// those it keeps.
	unfinished := []*pack{l.open}
	for _, p := range l.packs {
		if p.state != packFinal {
			unfinished = append(unfinished, p)
		}
	}
	for _, p := range unfinished {
		for _, e := range p.entries {
			if loc, ok := table.Get(tailOf(e.key)); ok && loc.Pack == p.slot {
				table.Delete(tailOf(e.key))
			}
		}
	}

	// Describe the finalized packs. The next Open compares them with the
	// directory, so a pack that an eviction removed only in part is found there.
	// Only an upload sends a pack's filter, and copies never upload.
	states := make([]*packtable.PackState, 0, len(l.packs))
	for _, p := range l.packs {
		if p.state != packFinal {
			continue
		}
		state := &packtable.PackState{Number: p.slot, Seq: p.seq, Id: p.id, Size: p.written, Blocks: uint32(p.blocks)} //nolint:gosec // bounded by MaxPackBlocks.
		if !l.opts.Copies {
			state.BloomFilter = p.bloom
		}
		states = append(states, state)
	}
	l.tableErr = table.Close(states)
}
