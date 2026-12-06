package kvtx

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// processOpenEpochs keeps the open epoch this process holds for each stamped
// Volume ID so an in-process reopen reuses its epoch while another process
// opening the store in between advances it.
var processOpenEpochs struct {
	mu     sync.Mutex
	epochs map[string]uint64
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
	processOpenEpochs.mu.Lock()
	kept := processOpenEpochs.epochs[volID]
	processOpenEpochs.mu.Unlock()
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
	processOpenEpochs.mu.Lock()
	if processOpenEpochs.epochs == nil {
		processOpenEpochs.epochs = make(map[string]uint64)
	}
	processOpenEpochs.epochs[volID] = next
	processOpenEpochs.mu.Unlock()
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
