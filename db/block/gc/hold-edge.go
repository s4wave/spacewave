package block_gc

import (
	"bytes"
	"context"
	"encoding/binary"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// ErrHeldUpgradeIncomplete is returned when an operation that requires the
// format 13 owe pass to have finished (such as single-transaction write-off)
// runs while HeldUpgrade.Done is false.
var ErrHeldUpgradeIncomplete = errors.New("format 13 held upgrade owe pass is not done")

// AbsentPolicy declares what a writer knows about absent walk children of a
// put batch entry on a format 13 store.
type AbsentPolicy uint8

const (
	// AbsentMissing is the strict default: an absent walk child returns
	// MissingChildrenError and commits nothing.
	AbsentMissing AbsentPolicy = iota
	// AbsentPending declares that the writer will put the absent walk child
	// after the parent (e.g., a BufferedStore capacity drain).
	AbsentPending
	// AbsentPeer declares that the absent walk child is held by peers or a
	// read-through remote store (e.g., a cache fill).
	AbsentPeer
)

// EdgeIntent describes one outgoing edge from a parent list entering holdEdges.
type EdgeIntent struct {
	// Key is the child's BlockKey.
	Key []byte
	// HeldOnly reports that every edge from the parent to this child is Held
	// rather than Walk.
	HeldOnly bool
	// Absent declares how an absent walk child should be classified.
	Absent AbsentPolicy
}

// childState classifies a gained child from the Volume's records.
type childState uint8

const (
	childBatch childState = iota
	childMarked
	childUnverified
	childParked
	childUnmarked
	childSwept
	childStoredUnlisted
	childAbsent
	childHole
	childWrittenOff
	childRecovered
	childForeign
	childPeerHeld
	childPeerMissing
	childPending
)

// childStateInfo holds the batched record snapshot for one distinct child key.
type childStateInfo struct {
	state      childState
	countVal   []byte
	hasCount   bool
	hasFront   bool
	hasForeign bool
	hasPeer    bool
	hasPending bool
	hasHole    bool
}

// putHoleNamer records that marked list parentKey names hole or pending child
// holeKey on a format 13 store.
func (r *Records) putHoleNamer(ctx context.Context, holeKey, parentKey []byte) error {
	if !r.heldFormat || len(holeKey) == 0 || len(parentKey) == 0 {
		return nil
	}
	return r.tx.Set(ctx, r.key(kindHoleNamer, holeKey, parentKey), nil)
}

// deleteHoleNamers deletes every namer entry recorded under holeKey on a
// format 13 store.
func (r *Records) deleteHoleNamers(ctx context.Context, holeKey []byte) error {
	// Skip on format 12 stores or empty keys.
	if !r.heldFormat || len(holeKey) == 0 {
		return nil
	}

	// Collect all namer keys under holeKey, then delete them.
	var toDelete [][]byte
	prefix := r.key(kindHoleNamer, holeKey)
	err := r.scan(ctx, prefix, nil, func(rest []byte, _ func() ([]byte, error)) (bool, error) {
		toDelete = append(toDelete, bytes.Clone(append(bytes.Clone(prefix), rest...)))
		return true, nil
	})
	if err != nil {
		return err
	}
	for _, k := range toDelete {
		if err := r.tx.Delete(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

// revokeUnowedAtBirth clears any format 13 unowed, pending, revocation-count,
// or hole-namer records for key when key is born or refilled.
func (r *Records) revokeUnowedAtBirth(ctx context.Context, key []byte) error {
	// Skip on format 12 stores.
	if !r.heldFormat {
		return nil
	}

	// Clear any queued revocation count record and its queue entry.
	countKey := r.key(kindCount, key)
	countVal, found, err := r.tx.Get(ctx, countKey)
	if err != nil {
		return err
	}
	if found {
		if revRipe, ok := decodeRevokeRecord(countVal); ok {
			if err := r.tx.Delete(ctx, r.queueKey(revRipe, key)); err != nil {
				return err
			}
			if err := r.tx.Delete(ctx, countKey); err != nil {
				return err
			}
		}
	}

	// Delete Foreign, peer, pending, and hole-namer records.
	for _, kind := range []byte{kindForeign, kindPeer, kindPending} {
		if err := r.tx.Delete(ctx, r.key(kind, key)); err != nil {
			return err
		}
	}
	return r.deleteHoleNamers(ctx, key)
}

// revokeRipeUnowed deletes format 13 Foreign, peer-held, pending, and hole-
// namer records for an unlisted ripe queue entry when its count record still
// holds the matching revocation marker at ripe, no bytes exist, and no hole
// record exists.
func (r *Records) revokeRipeUnowed(ctx context.Context, blocks block.StoreOps, ref *block.BlockRef, key []byte, ripe uint64) error {
	// Require a matching revocation count record so a concurrent namer that
	// cleared or superseded the revocation is never revoked.
	countKey := r.key(kindCount, key)
	countVal, found, err := r.tx.Get(ctx, countKey)
	if err != nil || !found {
		return err
	}
	revRipe, ok := decodeRevokeRecord(countVal)
	if !ok || revRipe != ripe {
		return nil
	}

	// Re-check hole record and block bytes in this transaction.
	hasHole, err := r.tx.Exists(ctx, r.key(kindHole, key))
	if err != nil || hasHole {
		return err
	}
	if blocks != nil {
		stored, err := blocks.GetBlockExists(ctx, ref)
		if err != nil || stored {
			return err
		}
	}

	// Delete the revocation count record, unowed/pending records, and hole namers.
	if err := r.tx.Delete(ctx, countKey); err != nil {
		return err
	}
	for _, kind := range []byte{kindForeign, kindPeer, kindPending} {
		if err := r.tx.Delete(ctx, r.key(kind, key)); err != nil {
			return err
		}
	}
	return r.deleteHoleNamers(ctx, key)
}

// PromotePeerMissing promotes a peer-missing child (kindPeer == 'm') to a
// recorded hole in one transaction, deleting kindPeer and raising addRev.
func (r *Records) PromotePeerMissing(ctx context.Context, ref *block.BlockRef) error {
	// Require an existing peer-missing record.
	key := BlockKey(ref)
	val, found, err := r.tx.Get(ctx, r.key(kindPeer, key))
	if err != nil {
		return err
	}
	if !found || !bytes.Equal(val, peerMissing) {
		return ErrNotHole
	}

	// Clear any in-progress unrefScan mark on kindFront if present, delete
	// the peer-missing record, and record the hole atomically.
	fronted, err := r.tx.Exists(ctx, r.key(kindFront, key))
	if err != nil {
		return err
	}
	if fronted {
		if err := r.tx.Set(ctx, r.key(kindFront, key), nil); err != nil {
			return err
		}
	}
	if err := r.tx.Delete(ctx, r.key(kindPeer, key)); err != nil {
		return err
	}
	return r.addHole(ctx, key)
}

// readChildStates reads the liveness records for every distinct key in keys in
// batches and classifies each into its childState.
func (r *Records) readChildStates(
	ctx context.Context,
	blocks block.StoreOps,
	gen Generation,
	batch map[string]struct{},
	keys [][]byte,
) (map[string]childStateInfo, error) {
	// Separate batch-born keys from keys that must be read from storage.
	out := make(map[string]childStateInfo, len(keys))
	var external [][]byte
	for _, k := range keys {
		sk := string(k)
		if _, seen := out[sk]; seen {
			continue
		}
		if _, inBatch := batch[sk]; inBatch {
			out[sk] = childStateInfo{state: childBatch}
			continue
		}
		out[sk] = childStateInfo{}
		external = append(external, k)
	}
	if len(external) == 0 {
		return out, nil
	}

	// Read child lists, counts, holes, front, foreign, peer, pending, and
	// (while Sweeping) unmarked run entries in one batch.
	sweeping := gen == Generation_GENERATION_SWEEPING
	stride := 7
	if sweeping {
		stride = 8
	}
	req := make([][]byte, len(external)*stride)
	for i, k := range external {
		base := i * stride
		req[base+0] = r.key(kindChildren, k)
		req[base+1] = r.key(kindCount, k)
		req[base+2] = r.key(kindHole, k)
		req[base+3] = r.key(kindFront, k)
		req[base+4] = r.key(kindForeign, k)
		req[base+5] = r.key(kindPeer, k)
		req[base+6] = r.key(kindPending, k)
		if sweeping {
			req[base+7] = r.key(kindUnmarked, k)
		}
	}
	vals, found, err := kvtx.GetBatch(ctx, r.tx, req)
	if err != nil {
		return nil, err
	}

	// Classify each external key; collect unlisted keys that need a bytes check.
	var needBytes []int
	for i, k := range external {
		base := i * stride
		hasList, listVal := found[base+0], vals[base+0]
		hasCount, countVal := found[base+1], vals[base+1]
		hasHole, holeVal := found[base+2], vals[base+2]
		hasFront := found[base+3]
		hasForeign := found[base+4]
		hasPeer, peerVal := found[base+5], vals[base+5]
		hasPending := found[base+6]

		info := childStateInfo{
			countVal:   countVal,
			hasCount:   hasCount,
			hasFront:   hasFront,
			hasForeign: hasForeign,
			hasPeer:    hasPeer,
			hasPending: hasPending,
			hasHole:    hasHole,
		}

		// While Sweeping, an unmarked or swept run entry overrides the list.
		if sweeping && found[base+7] {
			runVal := vals[base+7]
			switch {
			case bytes.Equal(runVal, runSwept):
				info.state = childSwept
				out[string(k)] = info
				continue
			case !bytes.Equal(runVal, runReborn):
				info.state = childUnmarked
				out[string(k)] = info
				continue
			}
		}

		// While Open, a parked or released-parked listed block is hidden.
		if hasList && gen == Generation_GENERATION_OPEN {
			parked, err := r.isParked(ctx, k, countVal, hasCount)
			if err != nil {
				return nil, err
			}
			if parked {
				info.state = childParked
				out[string(k)] = info
				continue
			}
		}

		// Classify listed blocks directly.
		if hasList {
			if listMarked(listVal) {
				info.state = childMarked
			} else {
				info.state = childUnverified
			}
			out[string(k)] = info
			continue
		}

		// Classify unlisted blocks: hole > pending > foreign > peer > bytes/absent.
		switch {
		case hasHole:
			switch {
			case bytes.Equal(holeVal, holeWrittenOff):
				info.state = childWrittenOff
			case bytes.Equal(holeVal, holeRecovered):
				info.state = childRecovered
			default:
				info.state = childHole
			}
			out[string(k)] = info
		case hasPending:
			info.state = childPending
			out[string(k)] = info
		case hasForeign:
			info.state = childForeign
			out[string(k)] = info
		case hasPeer:
			if bytes.Equal(peerVal, peerMissing) {
				info.state = childPeerMissing
			} else {
				info.state = childPeerHeld
			}
			out[string(k)] = info
		default:
			out[string(k)] = info
			needBytes = append(needBytes, i)
		}
	}

	// Check block bytes for unlisted keys with no hole/foreign/peer/pending record.
	for _, idx := range needBytes {
		k := external[idx]
		info := out[string(k)]
		var stored bool
		if blocks != nil {
			ref, _, err := ParseBlockKey(k)
			if err != nil {
				return nil, err
			}
			stored, err = blocks.GetBlockExists(ctx, ref)
			if err != nil {
				return nil, err
			}
		}
		if stored {
			info.state = childStoredUnlisted
		} else {
			info.state = childAbsent
		}
		out[string(k)] = info
	}
	return out, nil
}

// isParked reports whether the listed block at key is parked or released-parked
// while Open.
func (r *Records) isParked(ctx context.Context, key, countVal []byte, hasCount bool) (bool, error) {
	// Only blocks at zero holders can be parked.
	if !hasCount {
		return false, nil
	}
	holders, ripe, err := decodeHolders(countVal)
	if err != nil || holders != 0 {
		return false, err
	}

	// Check both kindParked and kindReleased at the block's ripe sequence.
	if ok, err := r.tx.Exists(ctx, r.parkedKey(ripe, key)); err != nil || ok {
		return ok, err
	}
	return r.tx.Exists(ctx, r.releasedKey(ripe, key))
}

// holdEdges applies the format 13 holdEdge state table to every edge in edges
// for parentKey. State transitions run once per distinct child; ups are
// appended once per edge (excluding batch-born children). When any edge
// resolves to Missing, nothing is written and missing holds the distinct
// missing keys.
func (r *Records) holdEdges(
	ctx context.Context,
	blocks block.StoreOps,
	state *LivenessState,
	parentKey []byte,
	batch map[string]struct{},
	edges []EdgeIntent,
) (ups [][]byte, missing [][]byte, err error) {
	// Skip empty edge sets.
	if len(edges) == 0 {
		return nil, nil, nil
	}

	// Merge intents per distinct child key: Walk overrides HeldOnly, and
	// strict (AbsentMissing) overrides AbsentPending which overrides AbsentPeer.
	type mergedIntent struct {
		key      []byte
		heldOnly bool
		absent   AbsentPolicy
		count    int
	}
	order := make([]string, 0, len(edges))
	merged := make(map[string]*mergedIntent, len(edges))
	keys := make([][]byte, 0, len(edges))
	for _, e := range edges {
		sk := string(e.Key)
		m, ok := merged[sk]
		if !ok {
			m = &mergedIntent{key: e.Key, heldOnly: e.HeldOnly, absent: e.Absent, count: 1}
			merged[sk] = m
			order = append(order, sk)
			keys = append(keys, e.Key)
			continue
		}
		m.count++
		if !e.HeldOnly {
			m.heldOnly = false
		}
		if e.Absent < m.absent {
			m.absent = e.Absent
		}
	}

	// Read all distinct child states in batches.
	gen := state.GetGeneration()
	states, err := r.readChildStates(ctx, blocks, gen, batch, keys)
	if err != nil {
		return nil, nil, err
	}

	// First pass: detect any Missing child before writing anything.
	for _, sk := range order {
		m := merged[sk]
		st := states[sk].state
		if isMissingEdge(gen, st, m.heldOnly, m.absent) {
			missing = append(missing, m.key)
		}
	}
	if len(missing) != 0 {
		return nil, missing, nil
	}

	// Check whether any edge while Settled requires reopening to Open.
	if gen == Generation_GENERATION_SETTLED {
		for _, sk := range order {
			m := merged[sk]
			st := states[sk].state
			needsReopen := st == childStoredUnlisted ||
				((st == childAbsent || st == childForeign) && !m.heldOnly && m.absent == AbsentPending)
			if needsReopen {
				if err := r.reopen(ctx, state); err != nil {
					return nil, nil, err
				}
				if err := r.SetState(ctx, state); err != nil {
					return nil, nil, err
				}
				gen = Generation_GENERATION_OPEN
				break
			}
		}
	}

	// Second pass: apply each child's transition once and emit ups per edge.
	for _, sk := range order {
		m := merged[sk]
		info := states[sk]
		if info.state == childBatch {
			continue
		}

		// Emit one up per edge naming this external child.
		for range m.count {
			ups = append(ups, m.key)
		}

		// Dequeue a listed child at zero holders or a queued revocation.
		if info.hasCount {
			if revRipe, ok := decodeRevokeRecord(info.countVal); ok {
				if err := r.tx.Delete(ctx, r.queueKey(revRipe, m.key)); err != nil {
					return nil, nil, err
				}
				if err := r.tx.Delete(ctx, r.key(kindCount, m.key)); err != nil {
					return nil, nil, err
				}
			} else {
				holders, ripe, err := decodeHolders(info.countVal)
				if err != nil {
					return nil, nil, err
				}
				if holders == 0 {
					if err := r.tx.Delete(ctx, r.queueKey(ripe, m.key)); err != nil {
						return nil, nil, err
					}
				}
			}
		}

		// Apply state-specific transitions.
		switch info.state {
		case childMarked, childWrittenOff:
			// Holder up alone suffices.
		case childParked, childUnmarked, childSwept:
			// isMissingEdge refused these states before the pass.
		case childPeerHeld, childPeerMissing:
			// Clear any in-progress unrefScan mark on kindFront if present so a
			// concurrent PromotePeerMissing cannot race with an unreferenced pop.
			if info.hasFront {
				if err := r.tx.Set(ctx, r.key(kindFront, m.key), nil); err != nil {
					return nil, nil, err
				}
			}
		case childUnverified:
			if gen == Generation_GENERATION_OPEN {
				if err := r.addFront(ctx, m.key); err != nil {
					return nil, nil, err
				}
			}
		case childStoredUnlisted:
			if gen == Generation_GENERATION_OPEN {
				if err := r.addFront(ctx, m.key); err != nil {
					return nil, nil, err
				}
				if err := r.tx.Set(ctx, r.key(kindUnmarked, m.key), nil); err != nil {
					return nil, nil, err
				}
			}
		case childHole, childRecovered:
			// Clear any in-progress unrefScan mark on the hole's front key so a
			// concurrent scan cannot forget a hole this Land just referenced.
			if info.hasFront {
				if err := r.tx.Set(ctx, r.key(kindFront, m.key), nil); err != nil {
					return nil, nil, err
				}
			}
			if err := r.putHoleNamer(ctx, m.key, parentKey); err != nil {
				return nil, nil, err
			}
		case childPending:
			if m.absent == AbsentPending {
				epoch := binary.BigEndian.AppendUint64(nil, state.GetOpenEpoch())
				if err := r.tx.Set(ctx, r.key(kindPending, m.key), epoch); err != nil {
					return nil, nil, err
				}
			}
			if err := r.putHoleNamer(ctx, m.key, parentKey); err != nil {
				return nil, nil, err
			}
		case childForeign:
			if !m.heldOnly {
				if err := r.tx.Delete(ctx, r.key(kindForeign, m.key)); err != nil {
					return nil, nil, err
				}
				switch m.absent {
				case AbsentPending:
					epoch := binary.BigEndian.AppendUint64(nil, state.GetOpenEpoch())
					if err := r.tx.Set(ctx, r.key(kindPending, m.key), epoch); err != nil {
						return nil, nil, err
					}
					if err := r.putHoleNamer(ctx, m.key, parentKey); err != nil {
						return nil, nil, err
					}
					if gen == Generation_GENERATION_OPEN {
						if err := r.addFront(ctx, m.key); err != nil {
							return nil, nil, err
						}
						r.pushedUnborn = true
					}
				case AbsentPeer:
					if info.hasFront {
						if err := r.tx.Set(ctx, r.key(kindFront, m.key), nil); err != nil {
							return nil, nil, err
						}
					} else if err := r.tx.Set(ctx, r.key(kindPeer, m.key), nil); err != nil {
						return nil, nil, err
					}
				}
			}
		case childAbsent:
			switch {
			case m.heldOnly:
				if info.hasFront {
					if err := r.tx.Set(ctx, r.key(kindFront, m.key), nil); err != nil {
						return nil, nil, err
					}
				} else if err := r.tx.Set(ctx, r.key(kindForeign, m.key), nil); err != nil {
					return nil, nil, err
				}
			case m.absent == AbsentPending:
				epoch := binary.BigEndian.AppendUint64(nil, state.GetOpenEpoch())
				if err := r.tx.Set(ctx, r.key(kindPending, m.key), epoch); err != nil {
					return nil, nil, err
				}
				if err := r.putHoleNamer(ctx, m.key, parentKey); err != nil {
					return nil, nil, err
				}
				if gen == Generation_GENERATION_OPEN {
					if err := r.addFront(ctx, m.key); err != nil {
						return nil, nil, err
					}
					r.pushedUnborn = true
				}
			case m.absent == AbsentPeer:
				if info.hasFront {
					if err := r.tx.Set(ctx, r.key(kindFront, m.key), nil); err != nil {
						return nil, nil, err
					}
				} else if err := r.tx.Set(ctx, r.key(kindPeer, m.key), nil); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	return ups, nil, nil
}

// isMissingEdge reports whether an edge to a child in state st must be refused
// as Missing under generation gen.
func isMissingEdge(gen Generation, st childState, heldOnly bool, absent AbsentPolicy) bool {
	switch st {
	case childParked, childUnmarked, childSwept:
		return true
	case childAbsent, childForeign:
		return !heldOnly && absent == AbsentMissing
	default:
		_ = gen
		return false
	}
}
