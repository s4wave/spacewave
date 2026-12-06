package block_gc

import (
	"bytes"
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// ErrNotHole is returned when a write-off names a block with no hole
// record: one the Volume stores or lists, or one no audit found lost.
var ErrNotHole = errors.New("the block has no recorded hole")

// ErrHoleOwed is returned when a write-off names a hole that the settle
// front holds or a marked list names, which a write-off never gives up, as
// Records.writeOffHole describes.
var ErrHoleOwed = errors.New("the settle front holds the hole or a marked list names it")

// WriteOffResult reports what WriteOffHoles did.
type WriteOffResult struct {
	// WrittenOff counts the holes now written off, those an earlier call
	// wrote off among them.
	WrittenOff uint64
	// Ended counts the named holes whose record left while the call ran,
	// by a put, a list rebuild or an adoption that found no holder, which
	// need no write-off.
	Ended uint64
}

// WriteOffHoles writes off the recorded hole of each block in refs: a block
// the store lost with its child list, which only unmarked lists still name,
// off the settle front, and which the operator accepts no read will
// resolve. A written-off hole no longer holds the flip, as Records.writeOffHole describes with what the
// write-off gives up. It changes no count and no list, and a later put of
// the block from its content still ends the hole and holds its children.
//
// It writes nothing when a ref has no hole record, and returns ErrNotHole
// naming the first such ref, so a mistyped list writes off nothing. Only
// an audit records a hole, so every ref named here is one an audit found
// absent under a live root. It writes nothing either when a marked list
// names a hole not yet written off, or the front holds it, and returns
// ErrHoleOwed naming the first such ref. A list marked after that check
// pushes the hole onto the front, which keeps an absent block until a put
// stores it and so ends the hole, so the write refuses it with ErrHoleOwed
// as well. Any other error returns a zero result and may leave the first
// slices written off; a second call writes off the rest.
//
// Cost: one read snapshot of two point reads per ref and, unless every
// ref is written off already, one scan decoding every marked list; then
// one transaction per sliceRecords refs, each of three point reads and
// two writes per ref. An operator runs it, on a list a person read, and
// the scan runs in a read snapshot, so it holds no writer.
func WriteOffHoles(ctx context.Context, store Store, refs []*block.BlockRef) (WriteOffResult, error) {
	// On format 12 stores, pre-check every ref in a read snapshot before
	// writing off. On format 13 stores, each writeOffHole checks its namer
	// index atomically in its own write transaction; we still validate that
	// every ref has a hole record first when len(refs) > 1.
	var heldFormat bool
	err := store.View(ctx, func(rec *Records) error {
		heldFormat = rec.HeldFormat()
		if heldFormat {
			return checkWriteOffHeld(ctx, rec, refs)
		}
		return checkWriteOff(ctx, rec, refs)
	})
	if err != nil {
		return WriteOffResult{}, err
	}

	// Write them off in slices. On format 13, check all refs in the slice
	// before mutating so a refused ref writes off nothing in its slice.
	type position struct {
		next int
		res  WriteOffResult
	}
	var done position
	_, err = eachSlice(ctx, store.Update, position{}, nil, func(rec *Records, _ block.StoreOps, from position) (position, bool, error) {
		end := min(from.next+sliceRecords, len(refs))
		for _, ref := range refs[from.next:end] {
			hole, err := rec.writeOffHole(ctx, BlockKey(ref))
			if err != nil {
				return from, false, errors.Wrap(err, ref.MarshalString())
			}
			if hole {
				from.res.WrittenOff++
			} else {
				from.res.Ended++
			}
		}
		from.next, done = end, position{next: end, res: from.res}
		return from, end != len(refs), nil
	})
	if err != nil {
		return WriteOffResult{}, err
	}
	return done.res, nil
}

// checkWriteOffHeld pre-checks format 13 hole existence, HeldUpgrade.Done,
// and the kindHoleNamer index for every ref in one snapshot before any slice
// writes, so a multi-slice call refuses before mutating earlier slices.
func checkWriteOffHeld(ctx context.Context, rec *Records, refs []*block.BlockRef) error {
	// Require HeldUpgrade.Done before checking individual holes.
	state, err := rec.GetState(ctx)
	if err != nil {
		return err
	}
	if !state.GetHeldUpgrade().GetDone() {
		return ErrHeldUpgradeIncomplete
	}

	// Check each ref's hole record and kindHoleNamer entries.
	for _, ref := range refs {
		key := BlockKey(ref)
		val, hole, err := rec.tx.Get(ctx, rec.key(kindHole, key))
		if err != nil {
			return err
		}
		if !hole {
			return errors.Wrap(ErrNotHole, ref.MarshalString())
		}
		if bytes.Equal(val, holeWrittenOff) {
			continue
		}
		err = rec.scan(ctx, rec.key(kindHoleNamer, key), nil, func(parentKey []byte, _ func() ([]byte, error)) (bool, error) {
			listVal, exists, err := rec.tx.Get(ctx, rec.key(kindChildren, parentKey))
			if err != nil {
				return false, err
			}
			if exists && listMarked(listVal) && containsChildren(listKeys(listVal), key) {
				return false, errors.Wrap(ErrHoleOwed, ref.MarshalString())
			}
			return true, nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// checkWriteOff returns ErrNotHole for the first ref of refs without a
// hole record, and ErrHoleOwed for the first one not written off yet that
// the front holds or a marked list in rec names, as WriteOffHoles
// describes.
func checkWriteOff(ctx context.Context, rec *Records, refs []*block.BlockRef) error {
	// Read each hole record and its front key.
	pending := make(map[string]*block.BlockRef, len(refs))
	for _, ref := range refs {
		key := BlockKey(ref)
		value, hole, err := rec.tx.Get(ctx, rec.key(kindHole, key))
		if err != nil {
			return err
		}
		if !hole {
			return errors.Wrap(ErrNotHole, ref.MarshalString())
		}
		if bytes.Equal(value, holeWrittenOff) {
			continue
		}
		front, err := rec.tx.Exists(ctx, rec.key(kindFront, key))
		if err != nil {
			return err
		}
		if front {
			return errors.Wrap(ErrHoleOwed, ref.MarshalString())
		}
		pending[string(key)] = ref
	}

	// With no hole left to check, skip the scan of the marked lists.
	if len(pending) == 0 {
		return nil
	}

	// Refuse a hole any marked list names.
	return rec.scan(ctx, rec.key(kindChildren), nil, func(_ []byte, value func() ([]byte, error)) (bool, error) {
		// Skip a list that is not marked.
		v, err := value()
		if err != nil || !listMarked(v) {
			return err == nil, err
		}

		// Stop at the first pending hole the marked list names.
		children, err := DecodeChildren(v)
		if err != nil {
			return false, err
		}
		for _, child := range children {
			if ref, ok := pending[string(BlockKey(child))]; ok {
				return false, errors.Wrap(ErrHoleOwed, ref.MarshalString())
			}
		}
		return true, nil
	})
}

// ScanHoles calls fn with the block of each recorded hole and whether an
// operator wrote it off, in key order, until fn returns an error. An
// operator's command lists the holes with it, to read which blocks a
// write-off may name and which holes still hold the flip.
//
// Cost: one read snapshot holding a prefix scan of the hole records with one
// value read each. It keeps nothing, so the caller streams the holes out.
func ScanHoles(ctx context.Context, store Store, fn func(ref *block.BlockRef, writtenOff bool) error) error {
	return store.View(ctx, func(rec *Records) error {
		return rec.scan(ctx, rec.key(kindHole), nil, func(key []byte, value func() ([]byte, error)) (bool, error) {
			// Parse the hole's block and read whether it is written off.
			ref, _, err := ParseBlockKey(key)
			if err != nil {
				return false, err
			}
			v, err := value()
			if err != nil {
				return false, err
			}
			return true, fn(ref, bytes.Equal(v, holeWrittenOff))
		})
	})
}
