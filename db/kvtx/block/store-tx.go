package kvtx_block

import (
	"context"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/tx"
)

// storeTx is a kvtx transaction for a Store.
type storeTx struct {
	// BlockTx is the underlying block tx.
	kvtx.BlockTx
	// rel indicates if this tx is released.
	rel atomic.Uint32
	// st is the store.
	st *Store
	// read pins a read transaction until Discard.
	read *readSnapshot
	// writeTx is the write transaction.
	// if nil, this tx is a read-only transaction.
	writeTx kvtx.BlockTx
	// writeBtx is the write block transaction.
	// nil if writeTx is nil.
	writeBtx *block.Transaction
}

// newStoreTx constructs a new store tx.
// writeTx and btx are nil for a read-only tx.
func (s *Store) newStoreTx(writeTx kvtx.BlockTx, btx *block.Transaction) *storeTx {
	// Pin the snapshot before releasing the reader gate.
	if writeTx == nil {
		s.read.refs.Add(1)
		return &storeTx{BlockTx: s.read.tx, read: s.read}
	}

	// The writer owns a separate transaction.
	return &storeTx{
		BlockTx:  writeTx,
		st:       s,
		writeTx:  writeTx,
		writeBtx: btx,
	}
}

// Commit commits the transaction to storage.
// Can return an error to indicate tx failure.
func (s *storeTx) Commit(ctx context.Context) error {
	// Reject commits through a read-only Store transaction.
	if s.writeTx == nil {
		s.Discard()
		return tx.ErrNotWrite
	}

	// ensure tx is not already discarded
	// also marks the tx as discarded
	if !s.release() {
		return tx.ErrDiscarded
	}

	// commit underlying write tx
	commitErr := s.writeTx.Commit(ctx)

	// commit block transaction
	var nroot *block.BlockRef
	if commitErr == nil {
		nroot, _, commitErr = s.writeBtx.Write(ctx, true)
		if commitErr == nil {
			// expect a non-nil ref
			commitErr = nroot.Validate(false)
		}
	}

	// apply committed changes or rollback
	s.st.rmtx.Lock()
	if s.st.writeTx != s {
		// discarded mid-write
		if commitErr == nil {
			commitErr = tx.ErrDiscarded
		}
	} else {
		// call commitFn if set
		if commitErr == nil {
			nextRootRef := s.st.read.root.GetRef()
			nextRootRef.RootRef = nroot
			// call the commit function if set
			if s.st.commitFn != nil {
				commitErr = s.st.commitFn(nextRootRef.Clone())
			}
			if commitErr == nil {
				commitErr = s.st.setRootRefLocked(ctx, nextRootRef)
			}
		}
	}
	s.st.writeTx = nil // clear write tx
	s.st.rmtx.Unlock()
	s.st.wmtx.Release(1)

	return commitErr
}

// Discard cancels the transaction.
// If called after Commit, does nothing.
// Cannot return an error.
// Can be called unlimited times.
func (s *storeTx) Discard() {
	if !s.release() {
		return
	}
	if s.read != nil {
		s.read.drop()
		return
	}
	s.writeTx.Discard()
	s.st.wmtx.Release(1)
}

// release releases the tx.
func (s *storeTx) release() bool {
	rel := s.rel.Swap(1)
	return rel != 1
}

// _ is a type assertion
var _ kvtx.BlockTx = (*storeTx)(nil)
