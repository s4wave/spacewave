package block_gc

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// LogHeadsEnv names the environment variable that selects where a writable
// open keeps the log heads: "split", the default when unset, keeps them in
// the LogHeads record, and "state" in the state record, the layout before
// it.
const LogHeadsEnv = "SPACEWAVE_GC_LOG_HEADS"

// LogHeadsSplit reports whether this process keeps the log heads in their
// own record, as LogHeadsEnv selects. It rejects a value other than the two
// layout names, so a mistyped rollback fails the open instead of keeping
// the split layout.
func LogHeadsSplit() (bool, error) {
	switch v := os.Getenv(LogHeadsEnv); v {
	case "", "split":
		return true, nil
	case "state":
		return false, nil
	default:
		return false, errors.Errorf("%s is %q, want split or state", LogHeadsEnv, v)
	}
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

// appendLogs appends ups and downs, block keys gaining or losing one holder
// each, to the up and down logs at now, in pages of logPageKeys, advancing
// the log heads, which the caller writes with state in the state layout
// (setLogHeads). It reads no head when it has nothing to append. A down page
// nets only in a slice that drained the up log, as Collector.netLogs
// describes, so it nets after these ups.
func (r *Records) appendLogs(ctx context.Context, state *LivenessState, now time.Time, ups, downs [][]byte) error {
	// Read the heads only to append.
	if len(ups) == 0 && len(downs) == 0 {
		return nil
	}
	heads, err := r.LogHeads(ctx, state)
	if err != nil {
		return err
	}

	// Append the pages at the heads.
	for len(ups) != 0 {
		n := min(len(ups), logPageKeys)
		if err := r.tx.Set(ctx, r.upKey(heads.GetUpSeq()), slices.Concat(ups[:n]...)); err != nil {
			return err
		}
		heads.UpSeq++
		ups = ups[n:]
	}
	for len(downs) != 0 {
		n := min(len(downs), logPageKeys)
		value := downValue(now.UnixMilli(), downs[:n]...)
		if err := r.tx.Set(ctx, r.downKey(heads.GetDownSeq()), value); err != nil {
			return err
		}
		heads.DownSeq++
		downs = downs[n:]
	}
	return r.setLogHeads(ctx, state, heads)
}

// appendLogsAtCommit appends ups and downs as appendLogs does, at the commit
// of the transaction in the LogHeads layout, through kvtx.AtCommit: an
// optimistic transaction then reads no head in its body, so two puts that
// only log never conflict on the heads. In the state layout, with SharedInBody
// set, or on a transaction that cannot defer, it appends at once, and the
// caller writes the state in the state layout.
//
// Invariants:
//   - The heads and the pages at them are read and written only under the
//     store's writer, in the transaction that commits the ups and downs, so
//     two committed pages never share a sequence and a commit's pages lie
//     below the heads it wrote.
//   - The body never reads the heads or a log page after deferring an
//     append, since the append has not run yet: Land appends last.
//   - The deferred append reads the layout from the state the body read,
//     which the commit validated, since every layout move writes the state.
func (r *Records) appendLogsAtCommit(ctx context.Context, state *LivenessState, now time.Time, ups, downs [][]byte) error {
	// Append in the body when there is nothing to defer or deferring is off.
	tx, ok := r.commitTx()
	if len(ups) == 0 && len(downs) == 0 || !state.GetLogHeads() || !ok {
		return r.appendLogs(ctx, state, now, ups, downs)
	}

	// Append at the commit, holding the writer.
	prefix := r.prefix
	return kvtx.AtCommit(ctx, tx, func(ctx context.Context, tx kvtx.Tx) error {
		return NewRecords(tx, prefix).appendLogs(ctx, state, now, ups, downs)
	})
}

// LogHeads returns the sequences the next log pages take, from the LogHeads
// record while state's log_heads is set, or from state's own fields. A
// caller that acts on a head, such as a ripe sequence or a cursor set to a
// log's end, reads it in the transaction that acts, so the commit validates
// it. A transaction that reads none keeps a put that logs out of its read
// set.
func (r *Records) LogHeads(ctx context.Context, state *LivenessState) (*LogHeads, error) {
	// Copy the state layout's fields.
	if !state.GetLogHeads() {
		return &LogHeads{UpSeq: state.GetUpSeq(), DownSeq: state.GetDownSeq()}, nil
	}

	// Read the record. An absent one is a pair of empty logs.
	heads := &LogHeads{}
	value, found, err := r.tx.Get(ctx, r.key(kindLogHeads))
	if err == nil && found {
		err = heads.UnmarshalVT(value)
	}
	return heads, err
}

// upHead returns the sequence the next up page takes, as LogHeads reads it.
func (r *Records) upHead(ctx context.Context, state *LivenessState) (uint64, error) {
	heads, err := r.LogHeads(ctx, state)
	return heads.GetUpSeq(), err
}

// setLogHeads stores heads where state's layout keeps them: the LogHeads
// record, or state's own fields, which the caller then writes with SetState.
func (r *Records) setLogHeads(ctx context.Context, state *LivenessState, heads *LogHeads) error {
	// Copy into the state layout's fields.
	if !state.GetLogHeads() {
		state.UpSeq, state.DownSeq = heads.GetUpSeq(), heads.GetDownSeq()
		return nil
	}

	// Write the record.
	value, err := heads.MarshalVT()
	if err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindLogHeads), value)
}
