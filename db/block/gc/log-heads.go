package block_gc

import (
	"context"
	"os"

	"github.com/s4wave/spacewave/db/block"
)

// LogHeadsEnv names the environment variable that selects where a writable
// open keeps the log heads: "state" keeps them in the state record, the
// layout before the LogHeads record, and any other value moves them to it.
const LogHeadsEnv = "SPACEWAVE_GC_LOG_HEADS"

// LogHeadsSplit reports whether this process keeps the log heads in their
// own record, as LogHeadsEnv selects.
func LogHeadsSplit() bool {
	return os.Getenv(LogHeadsEnv) != "state"
}

// SetLogLayout moves the log heads to the layout split selects, as a
// writable open does, and returns the state it leaves. One transaction reads
// the heads where the state's log_heads says they are and writes them where
// split puts them, deleting the LogHeads record when it leaves it, so a crash
// leaves one whole layout. A Volume already in that layout writes nothing.
//
// The move changes no count, page or cursor, and SetState recomputes the
// frees mark over the record it writes, so frees stay as they read.
func SetLogLayout(ctx context.Context, store Store, split bool) (*LivenessState, error) {
	var state *LivenessState
	err := store.Update(ctx, func(rec *Records, _ block.StoreOps) error {
		// Read the state. A layout already as asked writes nothing.
		var err error
		state, err = rec.GetState(ctx)
		if err != nil || state.GetLogHeads() == split {
			return err
		}

		// Read the heads from the layout they are in.
		heads, err := rec.LogHeads(ctx, state)
		if err != nil {
			return err
		}
		if !split {
			if err := rec.tx.Delete(ctx, rec.key(kindLogHeads)); err != nil {
				return err
			}
		}

		// Store them in the other layout, and write the state.
		state.LogHeads, state.UpSeq, state.DownSeq = split, 0, 0
		if err := rec.setLogHeads(ctx, state, heads); err != nil {
			return err
		}
		return rec.SetState(ctx, state)
	})
	return state, err
}
