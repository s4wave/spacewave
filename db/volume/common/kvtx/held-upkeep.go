package kvtx

import (
	"context"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
)

// NeedsHeldStamp reports whether store is at format 12 and would be stamped to
// format 13 when StampHeldFormat is enabled.
func NeedsHeldStamp(ctx context.Context, store kvtx.Store, keys *store_kvkey.KVKey) (bool, error) {
	version, err := readFormatVersion(ctx, store, keys)
	if err != nil {
		return false, err
	}
	return version == store_kvkey.FormatVersion, nil
}

// stampHeldFormat atomically stamps a format 12 Volume to format 13 when all
// preconditions hold: SerializesWriters, OwnsWriter, HeldEnforce (unless
// forceHeld is true for a stopped offline CLI stamp), and empty ObsoleteKinds.
func (v *Volume) stampHeldFormat(ctx context.Context, forceHeld bool) (bool, error) {
	// Require exclusive, serializing writer ownership and (online) HeldEnforce.
	if v.readOnly || v.heldFormat() {
		return false, nil
	}
	if !kvtx.SerializesWriters(v.kvtxStore) || !kvtx.OwnsWriter(v.kvtxStore) {
		return false, errors.New("format 13 stamp requires a store that declares SerializesWriters and OwnsWriter")
	}
	if !forceHeld && v.heldMode != block_gc.HeldEnforce {
		return false, errors.New("format 13 stamp requires HeldEnforce root hold mode")
	}

	// Verify format 12 and empty ObsoleteKinds, then stamp format 13 and
	// initialize HeldUpgrade in one transaction.
	var stamped bool
	err := v.withDirectAtomic(ctx, func(p *physicalTx) error {
		// Re-read format version under the writer.
		verData, verFound, err := p.tx.Get(ctx, v.kvKey.GetFormatVersionKey())
		if err != nil {
			return err
		}
		var version uint64
		if verFound {
			if version, err = store_kvkey.ParseFormatVersion(verData); err != nil {
				return err
			}
		}
		if version >= store_kvkey.FormatHeld {
			return nil
		}
		if version != store_kvkey.FormatVersion {
			return errors.Errorf("format 13 stamp requires format %d, found %d", store_kvkey.FormatVersion, version)
		}

		// Require no pending ObsoleteKinds sweep before stamping.
		state, err := p.rec.GetState(ctx)
		if err != nil {
			return err
		}
		if len(state.GetObsoleteKinds()) != 0 {
			return errors.New("format 13 stamp refused while ObsoleteKinds sweep is pending")
		}

		// Write format 13 and HeldUpgrade atomically.
		if err := p.tx.Set(ctx, v.kvKey.GetFormatVersionKey(), store_kvkey.MarshalFormatVersion(store_kvkey.FormatHeld)); err != nil {
			return err
		}
		state.HeldUpgrade = &block_gc.HeldUpgrade{Generation: state.GetGeneration()}
		if err := p.rec.SetState(ctx, state); err != nil {
			return err
		}
		stamped = true
		return nil
	})
	if err != nil {
		return false, err
	}
	if stamped {
		v.formatVersion = store_kvkey.FormatHeld
	}
	return stamped, nil
}

// StampHeld stamps a stopped writable format 12 Volume to format 13, advances
// its open epoch, recovers any pending entries, and runs the owe pass to
// completion.
func (v *Volume) StampHeld(ctx context.Context) (block_gc.OwePassResult, error) {
	// Stop any background upkeep goroutine (e.g. when re-running on a store
	// already stamped at format 13) so StampHeld drives recovery exclusively.
	if v.heldCancel != nil {
		v.heldCancel()
		<-v.heldDone
		v.heldCancel, v.heldDone = nil, nil
	}

	// Stamp format 13 and advance OpenEpoch.
	if _, err := v.stampHeldFormat(ctx, true); err != nil {
		return block_gc.OwePassResult{}, err
	}
	if err := v.advanceOpenEpoch(ctx); err != nil {
		return block_gc.OwePassResult{}, err
	}

	// Recover any stale pending entries and run the owe pass to completion.
	if _, err := block_gc.RecoverPending(ctx, collectorStore{v: v}); err != nil {
		return block_gc.OwePassResult{}, err
	}
	return block_gc.RunOwePass(ctx, collectorStore{v: v})
}

// processOpenEpochs keeps the open epoch this process holds for each stamped
// Volume ID so an in-process reopen reuses its epoch while another process
// opening the store in between advances it.
var processOpenEpochs = &openEpochs{epochs: make(map[string]uint64)}

// openEpochs holds the open epoch this process kept for each Volume ID.
type openEpochs struct {
	// mu guards epochs.
	mu sync.Mutex
	// epochs holds each Volume ID's kept open epoch.
	epochs map[string]uint64
}

// kept returns the epoch the process kept for volID, zero when it holds none.
func (e *openEpochs) kept(volID string) uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.epochs[volID]
}

// record keeps epoch for volID.
func (e *openEpochs) record(volID string, epoch uint64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.epochs[volID] = epoch
}

// advanceOpenEpoch updates state.OpenEpoch for a writable open of a format 13
// Volume, reusing the process's kept epoch when the stored value still matches
// and incrementing it otherwise.
func (v *Volume) advanceOpenEpoch(ctx context.Context) error {
	// Skip format 12 or read-only opens.
	if v.readOnly || !v.heldFormat() {
		return nil
	}

	// Read the process's kept epoch, then advance OpenEpoch atomically.
	volID := v.GetID()
	kept := processOpenEpochs.kept(volID)
	var next uint64
	err := v.withDirectAtomic(ctx, func(p *physicalTx) error {
		// Read the stored open epoch.
		state, err := p.rec.GetState(ctx)
		if err != nil {
			return err
		}
		stored := state.GetOpenEpoch()

		// Reuse this process's epoch when stored still matches, else advance.
		next = stored
		if stored == 0 || kept == 0 || stored != kept {
			next = stored + 1
		}

		// Persist the updated epoch when it changed.
		if next == stored {
			return nil
		}
		state.OpenEpoch = next
		return p.rec.SetState(ctx, state)
	})
	if err != nil {
		return err
	}

	// Record the committed epoch in the process map after commit succeeds.
	processOpenEpochs.record(volID, next)
	return nil
}

// runHeldUpkeep runs RecoverPending and RunOwePass in the background after a
// writable open of a format 13 Volume.
func (v *Volume) runHeldUpkeep(ctx context.Context) {
	// Always signal completion for Volume.Close.
	defer close(v.heldDone)
	ctx = block.WithBackground(ctx)

	// Recover older-epoch pending children into recovered holes.
	if _, err := block_gc.RecoverPending(ctx, collectorStore{v: v}); err != nil {
		if ctx.Err() == nil && v.le != nil {
			v.le.WithError(err).Warn("format 13 pending recovery failed; the next open resumes")
		}
		return
	}

	// Advance the format 13 owe pass to completion.
	if _, err := block_gc.RunOwePass(ctx, collectorStore{v: v}); err != nil {
		if ctx.Err() == nil && v.le != nil {
			v.le.WithError(err).Warn("format 13 owe pass failed; the next open resumes")
		}
	}
}
