package block_gc

import (
	"bytes"
	"context"
	"encoding/binary"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/kvtx"
)

// addFront pushes the block at key onto the front, raising the add
// revision, as kindAddRev describes. It and addFrontAtCommit are the only
// writers that add a front key, and they write no value, which deletes the
// mark a reference scan set on an entry already there.
func (r *Records) addFront(ctx context.Context, key []byte) error {
	if err := r.raiseAddRev(ctx); err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindFront, key), nil)
}

// addHole records the block at key as a hole, raising the add revision
// and deleting the holes-clear mark, as kindAddRev and kindHolesClear
// describe. It is the one writer that adds a hole key: writeOffHole
// rewrites the value of one that exists.
func (r *Records) addHole(ctx context.Context, key []byte) error {
	if err := r.raiseAddRev(ctx); err != nil {
		return err
	}
	if err := r.tx.Delete(ctx, r.key(kindHolesClear)); err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindHole, key), nil)
}

// addFrontAtCommit pushes the block at key onto the front as addFront does,
// raising the add revision at the commit, as raiseAddRevAtCommit describes.
// Land's pushes use it.
func (r *Records) addFrontAtCommit(ctx context.Context, key []byte) error {
	if err := r.raiseAddRevAtCommit(ctx); err != nil {
		return err
	}
	return r.tx.Set(ctx, r.key(kindFront, key), nil)
}

// raiseAddRevAtCommit raises the add revision once per transaction, at its
// commit through kvtx.AtCommit, so two optimistic puts that push onto the
// front do not conflict on the one record. With SharedInBody set, or on a
// transaction that cannot defer, it raises it at once.
//
// Invariants:
//   - The raise commits in the transaction that adds the front key, read and
//     written under the store's writer, so a reader that holds revision n
//     still sees every later front key change it, as kindAddRev describes.
//   - The body never reads the add revision after deferring the raise: only
//     Land defers it, and no body that reads it (flipProof, clearHoles) lands.
func (r *Records) raiseAddRevAtCommit(ctx context.Context) error {
	// Raise it at once when it was raised or deferring is off.
	tx, ok := r.commitTx()
	if r.addRaised || !ok {
		return r.raiseAddRev(ctx)
	}

	// Raise it at the commit, holding the writer.
	r.addRaised = true
	prefix := r.prefix
	return kvtx.AtCommit(ctx, tx, func(ctx context.Context, tx kvtx.Tx) error {
		return NewRecords(tx, prefix).raiseAddRev(ctx)
	})
}

// raiseAddRev raises the add revision once per transaction. Cost: one point
// read and one write, in a transaction that writes a front or hole key.
func (r *Records) raiseAddRev(ctx context.Context) error {
	// Raise it once, however many keys the transaction adds.
	if r.addRaised {
		return nil
	}
	rev, err := r.addRev(ctx)
	if err != nil {
		return err
	}
	r.addRaised = true
	return r.tx.Set(ctx, r.key(kindAddRev), binary.BigEndian.AppendUint64(nil, rev+1))
}

// addRev reads the add revision. It reads one key.
func (r *Records) addRev(ctx context.Context) (uint64, error) {
	value, found, err := r.tx.Get(ctx, r.key(kindAddRev))
	if err != nil || !found {
		return 0, err
	}
	if len(value) != 8 {
		return 0, errors.New("liveness add revision is malformed")
	}
	return binary.BigEndian.Uint64(value), nil
}

// holeWrittenOff is the value of a hole key an operator wrote off.
var holeWrittenOff = []byte{'w'}

// writeOffHole writes off the hole at key, and reports whether a hole
// record exists there. A hole written off already keeps its value.
//
// Rule: a write-off refuses with ErrHoleOwed a block the settle front
// holds or a marked list names: it may be a real child whose stored
// descendants only its list reaches. pushOwed puts each unmarked block a
// marked list names on the front, so the front key stands for the marked
// lists here, and WriteOffHoles scans them too before it writes.
//
// Invariant: a written-off hole has no front key, and pushOwed, the one
// push that reaches a block without a list, skips one. So the front never
// holds the flip for it, and the write-off pops nothing and raises no pop
// mark. The record stays a hole key, so the holes-clear mark stays absent,
// Land still reads the key for a put of the block and refills it, a copied
// put stays refused, an audit finds it recorded, and the adoption forgets
// it once no holder references it. What the write-off gives up is what the
// Volume stores only below the hole, which the run then frees.
//
// Cost: three point reads and two writes, in an operator's transaction.
func (r *Records) writeOffHole(ctx context.Context, key []byte) (bool, error) {
	// Require the hole record, and refuse one the front holds.
	hole, err := r.tx.Exists(ctx, r.key(kindHole, key))
	if err != nil || !hole {
		return false, err
	}
	front, err := r.tx.Exists(ctx, r.key(kindFront, key))
	if err != nil {
		return true, err
	}
	if front {
		return true, ErrHoleOwed
	}

	// Write it off, raising the add revision as every hole write does.
	if err := r.raiseAddRev(ctx); err != nil {
		return true, err
	}
	return true, r.tx.Set(ctx, r.key(kindHole, key), holeWrittenOff)
}

// writtenOff reports whether the block at key is a written-off hole. It
// reads the holes-clear mark, and the hole key only while the mark is
// absent, so it costs one point read while no hole is recorded.
func (r *Records) writtenOff(ctx context.Context, key []byte) (bool, error) {
	open, err := r.holesOpen(ctx)
	if err != nil || !open {
		return false, err
	}
	value, found, err := r.tx.Get(ctx, r.key(kindHole, key))
	return found && bytes.Equal(value, holeWrittenOff), err
}

// holesOpen reports whether a hole key may exist: the holes-clear mark is
// absent, as kindHolesClear describes. It reads one key.
func (r *Records) holesOpen(ctx context.Context) (bool, error) {
	clear, err := r.tx.Exists(ctx, r.key(kindHolesClear))
	return !clear, err
}

// holesHold reports whether a recorded hole may hold the flip: the
// holes-clear mark is absent and a hole key is not written off. It reads
// the mark, and without it every hole key and value, which a Volume
// carries only while an operator leaves a loss recorded.
func (r *Records) holesHold(ctx context.Context) (bool, error) {
	// Take the mark's word.
	open, err := r.holesOpen(ctx)
	if err != nil || !open {
		return false, err
	}

	// Stop at the first hole nobody wrote off.
	var holds bool
	err = r.scan(ctx, r.key(kindHole), nil, func(_ []byte, value func() ([]byte, error)) (bool, error) {
		v, err := value()
		holds = err == nil && !bytes.Equal(v, holeWrittenOff)
		return err == nil && !holds, err
	})
	return holds, err
}
