package block_gc

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// HeldDowngradeResult reports what HeldDowngrade rewrote to return a stopped
// format 13 store to format 12.
type HeldDowngradeResult struct {
	// DeletedRecords counts kindHeld, kindForeign, kindPeer, and kindHoleNamer
	// records removed.
	DeletedRecords uint64
	// RewrittenLists counts listMarkHeld child lists rewritten to listMark.
	RewrittenLists uint64
	// ConvertedHoles counts recovered holes and absent pending children
	// converted to plain format 12 holes.
	ConvertedHoles uint64
}

// HeldDowngrade returns a stopped format 13 store to format 12 in bounded
// slices: it deletes kindHeld, kindForeign, kindPeer, and kindHoleNamer
// records, converts recovered holes and absent pending children into plain
// holes, rewrites listMarkHeld lists to listMark keeping their union body,
// clears OpenEpoch and HeldUpgrade from LivenessState, and optionally calls
// stampFormat12 in the final transaction.
func HeldDowngrade(ctx context.Context, store Store, stampFormat12 func(ctx context.Context, rec *Records) error) (HeldDowngradeResult, error) {
	// Delete format 13 sidecar and index kinds in bounded slices.
	var res HeldDowngradeResult
	for _, kind := range []byte{kindHeld, kindForeign, kindPeer, kindHoleNamer} {
		if err := downgradeDeleteKind(ctx, store, kind, &res); err != nil {
			return res, err
		}
	}

	// Convert pending entries, recovered holes, and held-marked lists.
	if err := downgradePending(ctx, store, &res); err != nil {
		return res, err
	}
	if err := downgradeRecoveredHoles(ctx, store, &res); err != nil {
		return res, err
	}
	if err := downgradeHeldLists(ctx, store, &res); err != nil {
		return res, err
	}
	if err := downgradeRevokeCounts(ctx, store, &res); err != nil {
		return res, err
	}

	// Clear format 13 state fields and stamp format 12 last.
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Clear OpenEpoch and HeldUpgrade from LivenessState.
		state, err := rec.GetState(ctx)
		if err != nil {
			return err
		}
		state.OpenEpoch = 0
		state.HeldUpgrade = nil
		if err := rec.SetState(ctx, state); err != nil {
			return err
		}
		if stampFormat12 != nil {
			return stampFormat12(ctx, rec)
		}
		return nil
	})
	return res, err
}

// downgradeDeleteKind deletes every key under kind in bounded slices.
func downgradeDeleteKind(ctx context.Context, store Store, kind byte, res *HeldDowngradeResult) error {
	for {
		var deleted int
		err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			// Scan up to sliceRecords keys under kind and delete them.
			prefix := rec.key(kind)
			var keys [][]byte
			err := rec.scan(ctx, prefix, nil, func(rest []byte, _ func() ([]byte, error)) (bool, error) {
				keys = append(keys, bytes.Clone(append(bytes.Clone(prefix), rest...)))
				return len(keys) < sliceRecords, nil
			})
			if err != nil {
				return err
			}
			for _, k := range keys {
				if err := rec.tx.Delete(ctx, k); err != nil {
					return err
				}
				res.DeletedRecords++
			}
			deleted = len(keys)
			return nil
		})
		if err != nil || deleted < sliceRecords {
			return err
		}
	}
}

// downgradeRevokeCounts deletes any format 13 revocation count records and
// their free-queue entries so format 12 decodeHolders never sees them.
func downgradeRevokeCounts(ctx context.Context, store Store, res *HeldDowngradeResult) error {
	// Scan kindCount in bounded slices.
	var after []byte
	for {
		var done bool
		err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			// Scan up to sliceRecords count records past after.
			prefix := rec.key(kindCount)
			var scanned int
			var last []byte
			type revokeEntry struct {
				key  []byte
				ripe uint64
			}
			var toDelete []revokeEntry
			err := rec.scan(ctx, prefix, after, func(rest []byte, value func() ([]byte, error)) (bool, error) {
				// Record any 10-byte revocation count record for deletion.
				scanned++
				last = bytes.Clone(rest)
				val, err := value()
				if err != nil {
					return false, err
				}
				if ripe, ok := decodeRevokeRecord(val); ok {
					toDelete = append(toDelete, revokeEntry{key: bytes.Clone(rest), ripe: ripe})
				}
				return scanned < sliceRecords, nil
			})
			if err != nil {
				return err
			}

			// Delete each revocation count record and its free-queue entry.
			for _, e := range toDelete {
				if err := rec.tx.Delete(ctx, rec.key(kindCount, e.key)); err != nil {
					return err
				}
				if err := rec.tx.Delete(ctx, rec.queueKey(e.ripe, e.key)); err != nil {
					return err
				}
				res.DeletedRecords += 2
			}
			after = last
			done = scanned < sliceRecords
			return nil
		})
		if err != nil || done {
			return err
		}
	}
}

// downgradePending deletes every kindPending entry and records a plain hole
// for any entry whose block is absent.
func downgradePending(ctx context.Context, store Store, res *HeldDowngradeResult) error {
	for {
		var processed int
		err := store.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
			// Scan the next batch of pending keys.
			prefix := rec.key(kindPending)
			var keys [][]byte
			err := rec.scan(ctx, prefix, nil, func(rest []byte, _ func() ([]byte, error)) (bool, error) {
				keys = append(keys, bytes.Clone(rest))
				return len(keys) < sliceRecords, nil
			})
			if err != nil {
				return err
			}

			// Delete each pending key and record a plain hole if absent.
			for _, k := range keys {
				if err := rec.tx.Delete(ctx, rec.key(kindPending, k)); err != nil {
					return err
				}
				listed, err := rec.listed(ctx, k)
				if err != nil {
					return err
				}
				var stored bool
				if !listed && blocks != nil {
					ref, _, err := ParseBlockKey(k)
					if err != nil {
						return err
					}
					stored, err = blocks.GetBlockExists(ctx, ref)
					if err != nil {
						return err
					}
				}
				if !listed && !stored {
					if err := rec.addHole(ctx, k); err != nil {
						return err
					}
					res.ConvertedHoles++
				}
			}
			processed = len(keys)
			return nil
		})
		if err != nil || processed < sliceRecords {
			return err
		}
	}
}

// downgradeRecoveredHoles rewrites recovered holes ('r') as plain format 12
// holes (empty value).
func downgradeRecoveredHoles(ctx context.Context, store Store, res *HeldDowngradeResult) error {
	var holeAfter []byte
	for {
		var moved bool
		err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			// Scan up to sliceRecords holes after the cursor.
			var batch []struct {
				key []byte
				val []byte
			}
			err := rec.scan(ctx, rec.key(kindHole), holeAfter, func(key []byte, value func() ([]byte, error)) (bool, error) {
				v, err := value()
				if err != nil {
					return false, err
				}
				batch = append(batch, struct {
					key []byte
					val []byte
				}{key: bytes.Clone(key), val: bytes.Clone(v)})
				return len(batch) < sliceRecords, nil
			})
			if err != nil || len(batch) == 0 {
				return err
			}
			holeAfter = append(bytes.Clone(batch[len(batch)-1].key), 0)
			moved = len(batch) == sliceRecords

			// Clear holeRecovered values to plain empty hole values.
			for _, item := range batch {
				if bytes.Equal(item.val, holeRecovered) {
					if err := rec.tx.Set(ctx, rec.key(kindHole, item.key), nil); err != nil {
						return err
					}
					res.ConvertedHoles++
				}
			}
			return nil
		})
		if err != nil || !moved {
			return err
		}
	}
}

// downgradeHeldLists rewrites listMarkHeld child lists to plain listMark,
// preserving their sorted union body.
func downgradeHeldLists(ctx context.Context, store Store, res *HeldDowngradeResult) error {
	var listAfter []byte
	for {
		var moved bool
		err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
			// Scan up to sliceRecords child lists after the cursor.
			var batch []struct {
				key []byte
				val []byte
			}
			err := rec.scan(ctx, rec.key(kindChildren), listAfter, func(key []byte, value func() ([]byte, error)) (bool, error) {
				v, err := value()
				if err != nil {
					return false, err
				}
				batch = append(batch, struct {
					key []byte
					val []byte
				}{key: bytes.Clone(key), val: bytes.Clone(v)})
				return len(batch) < sliceRecords, nil
			})
			if err != nil || len(batch) == 0 {
				return err
			}
			listAfter = append(bytes.Clone(batch[len(batch)-1].key), 0)
			moved = len(batch) == sliceRecords

			// Rewrite held-marked lists to plain listMark.
			for _, item := range batch {
				if listHasHeldMark(item.val) {
					plain := markList(listKeys(item.val))
					if err := rec.tx.Set(ctx, rec.key(kindChildren, item.key), plain); err != nil {
						return err
					}
					res.RewrittenLists++
				}
			}
			return nil
		})
		if err != nil || !moved {
			return err
		}
	}
}
