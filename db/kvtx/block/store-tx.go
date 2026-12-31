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

// Set sets a key in the write transaction.
func (s *storeTx) Set(ctx context.Context, key, value []byte) error {
	if err := s.writable(); err != nil {
		return err
	}
	return s.writeTx.Set(ctx, key, value)
}

// Delete deletes a key in the write transaction.
func (s *storeTx) Delete(ctx context.Context, key []byte) error {
	if err := s.writable(); err != nil {
		return err
	}
	return s.writeTx.Delete(ctx, key)
}

// SetCursorAtKey sets a key to the object at bcs in the write transaction.
func (s *storeTx) SetCursorAtKey(ctx context.Context, key []byte, bcs *block.Cursor, isBlob bool) error {
	if err := s.writable(); err != nil {
		return err
	}
	return s.writeTx.SetCursorAtKey(ctx, key, bcs, isBlob)
}

// DeleteCursorAtKey deletes a key in the write transaction and returns the
// cursor to its value, or nil if the key was not found.
func (s *storeTx) DeleteCursorAtKey(ctx context.Context, key []byte) (*block.Cursor, error) {
	if err := s.writable(); err != nil {
		return nil, err
	}
	return s.writeTx.DeleteCursorAtKey(ctx, key)
}

// writable returns an error unless the transaction accepts writes. Readers
// share one snapshot tree, and some trees apply a write without asking whether
// they were opened for one, so a write through a reader would reach the others.
func (s *storeTx) writable() error {
	if s.writeTx == nil {
		return tx.ErrNotWrite
	}
	if s.rel.Load() != 0 {
		return tx.ErrDiscarded
	}
	return nil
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
	} else if commitErr == nil {
		commitErr = s.st.commitRootLocked(ctx, nroot)
	}
	s.st.writeTx = nil // clear write tx
	s.st.rmtx.Unlock()
	s.st.wmtx.Release(1)

	return commitErr
}

// commitRootLocked confirms the written root through commitFn and publishes it.
// It opens the new root first, so a root that cannot be read is rolled back
// before the owner records it, and a confirmed root is always published. The
// caller holds rmtx.
func (s *Store) commitRootLocked(ctx context.Context, nroot *block.BlockRef) error {
	// Open the new root before anything outside the store learns of it.
	nextRootRef := s.read.root.GetRef()
	nextRootRef.RootRef = nroot
	next, err := s.openRootLocked(ctx, nextRootRef)
	if err != nil {
		return err
	}

	// Confirm it with the store's owner, or drop it unpublished.
	if s.commitFn != nil {
		if err := s.commitFn(nextRootRef.Clone()); err != nil {
			if next != nil {
				next.drop()
			}
			return err
		}
	}

	// Publish it to readers.
	if next != nil {
		s.replaceReadLocked(next).drop()
	}
	return nil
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
