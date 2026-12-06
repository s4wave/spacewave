package block_gc

import (
	"bytes"
	"context"
	"encoding/binary"

	"github.com/s4wave/spacewave/db/block"
)

// RecoverPendingResult reports what RecoverPending recovered from older open
// epochs on a format 13 store.
type RecoverPendingResult struct {
	// Recovered counts older-epoch pending keys turned into recovered holes.
	Recovered uint64
	// Cleared counts older-epoch pending keys whose child had already arrived.
	Cleared uint64
}

// RecoverPending scans kindPending on a format 13 store and, for each key
// whose recorded open epoch is older than state.OpenEpoch, converts an absent
// child into a recovered hole (holeRecovered) and deletes its pending and
// front keys in one transaction. A child that already arrived has its pending
// key deleted.
func RecoverPending(ctx context.Context, store Store) (RecoverPendingResult, error) {
	// Process pending keys in bounded slices until the prefix is exhausted.
	var res RecoverPendingResult
	var after []byte
	for {
		var moved bool
		err := store.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
			// Skip format 12 stores and read the current open epoch.
			if !rec.HeldFormat() {
				return nil
			}
			state, err := rec.GetState(ctx)
			if err != nil {
				return err
			}
			curEpoch := state.GetOpenEpoch()

			// Collect up to sliceRecords pending keys after the cursor.
			type pendingEntry struct {
				key   []byte
				epoch uint64
			}
			var batch []pendingEntry
			prefix := rec.key(kindPending)
			err = rec.scan(ctx, prefix, after, func(key []byte, value func() ([]byte, error)) (bool, error) {
				// Decode the pending entry's 8-byte open epoch.
				v, err := value()
				if err != nil {
					return false, err
				}
				var ep uint64
				if len(v) == 8 {
					ep = binary.BigEndian.Uint64(v)
				}
				batch = append(batch, pendingEntry{key: bytes.Clone(key), epoch: ep})
				return len(batch) < sliceRecords, nil
			})
			if err != nil || len(batch) == 0 {
				return err
			}
			after = append(bytes.Clone(batch[len(batch)-1].key), 0)
			moved = len(batch) == sliceRecords

			// Recover each older-epoch entry.
			for _, item := range batch {
				if item.epoch >= curEpoch {
					continue
				}
				if err := recoverPendingItem(ctx, rec, blocks, item.key, &res); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil || !moved {
			return res, err
		}
	}
}

// recoverPendingItem deletes one older-epoch pending key and either counts it
// cleared (if the block arrived) or records holeRecovered.
func recoverPendingItem(ctx context.Context, rec *Records, blocks block.StoreOps, key []byte, res *RecoverPendingResult) error {
	// Remove the pending key and check whether the block is now stored.
	if err := rec.tx.Delete(ctx, rec.key(kindPending, key)); err != nil {
		return err
	}
	listed, err := rec.listed(ctx, key)
	if err != nil {
		return err
	}
	var stored bool
	if !listed && blocks != nil {
		ref, _, err := ParseBlockKey(key)
		if err != nil {
			return err
		}
		stored, err = blocks.GetBlockExists(ctx, ref)
		if err != nil {
			return err
		}
	}
	if listed || stored {
		res.Cleared++
		return nil
	}

	// Turn the absent pending child into a recovered hole and clear its front key.
	if err := rec.tx.Delete(ctx, rec.key(kindFront, key)); err != nil {
		return err
	}
	if err := rec.tx.Delete(ctx, rec.key(kindHolesClear)); err != nil {
		return err
	}
	if err := rec.raiseAddRev(ctx); err != nil {
		return err
	}
	if err := rec.tx.Set(ctx, rec.key(kindHole, key), holeRecovered); err != nil {
		return err
	}
	res.Recovered++
	return nil
}
