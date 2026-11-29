package kvtx

import (
	"bytes"
	"context"
)

// PreparedWrites records a bounded mutation over one read snapshot. Its caller
// validates that snapshot's version in the transaction passed to Apply. Reads
// observe earlier recorded writes; no mutation reaches the backing transaction.
// Iteration is inherited from the read snapshot and must precede mutation.
type PreparedWrites struct {
	// Tx supplies the immutable reads during preparation, never the commit.
	Tx
	// writes retains only keys changed by this mutation, in write order.
	writes []preparedWrite
	// latest indexes the last mutation of each key for read-your-writes.
	latest map[string]int
}

// preparedWrite is one owned key and value, or a deletion.
type preparedWrite struct {
	// key is the owned key to mutate.
	key []byte
	// value is the owned value to store.
	value []byte
	// deleted identifies a deletion rather than an empty value.
	deleted bool
}

// NewPreparedWrites records mutations over read without changing it.
func NewPreparedWrites(read Tx) *PreparedWrites {
	return &PreparedWrites{Tx: read, latest: make(map[string]int)}
}

// Get reads a recorded value first, then the captured read snapshot.
func (p *PreparedWrites) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	if i, ok := p.latest[string(key)]; ok {
		w := p.writes[i]
		return bytes.Clone(w.value), !w.deleted, nil
	}
	return p.Tx.Get(ctx, key)
}

// Exists reports membership including recorded mutations.
func (p *PreparedWrites) Exists(ctx context.Context, key []byte) (bool, error) {
	_, found, err := p.Get(ctx, key)
	return found, err
}

// Set records owned bytes without changing the backing read transaction.
func (p *PreparedWrites) Set(ctx context.Context, key, value []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.latest[string(key)] = len(p.writes)
	p.writes = append(p.writes, preparedWrite{key: bytes.Clone(key), value: bytes.Clone(value)})
	return nil
}

// Delete records a deletion without changing the backing read transaction.
func (p *PreparedWrites) Delete(ctx context.Context, key []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.latest[string(key)] = len(p.writes)
	p.writes = append(p.writes, preparedWrite{key: bytes.Clone(key), deleted: true})
	return nil
}

// Apply writes the prepared delta in one transaction after its version compare.
func (p *PreparedWrites) Apply(ctx context.Context, tx TxOps) error {
	for _, w := range p.writes {
		var err error
		if w.deleted {
			err = tx.Delete(ctx, w.key)
		} else {
			err = tx.Set(ctx, w.key, w.value)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Commit refuses to commit the captured read scope as though it stored writes.
func (p *PreparedWrites) Commit(context.Context) error { return ErrNotWrite }

// _ verifies the transaction adapter used by preparation.
var _ Tx = (*PreparedWrites)(nil)
