package kvtx_block

import (
	"context"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"
)

// CommitFn is a function to call with the updated root before confirming it.
// Should be used to write the updated state back to storage.
// Note: store rmtx is locked while cb is called, do not block or call engine funcs!
// If an error is returned the change will be rolled back.
// Once it returns nil the store publishes nref: Commit reads the new root before
// it calls CommitFn, so nothing after the call can fail.
// Do not change the nref during this call.
type CommitFn func(nref *bucket.ObjectRef) error

// cursorGeneration keeps the base cursor's stage alive across ordinary commits.
// Each distinct snapshot owns one reference until its last reader leaves.
type cursorGeneration struct {
	// refs counts live snapshots, not individual readers.
	refs atomic.Int64
	// release is set before dropping the store's last snapshot on this stage.
	release func()
}

// readSnapshot owns the transaction and cursor for one committed root.
type readSnapshot struct {
	// tx is shared by readers of this root.
	tx kvtx.BlockTx
	// root is the cursor that built tx.
	root *bucket_lookup.Cursor
	// generation pins the storage behind root.
	generation *cursorGeneration
	// refs counts the store and every open reader of this root.
	refs atomic.Int64
}

// drop releases a snapshot before its stage. The store takes new references
// only under rmtx, so a count that reaches zero can never rise again.
func (r *readSnapshot) drop() {
	// Finish the backend before releasing its cursor.
	if r.refs.Add(-1) != 0 {
		return
	}
	r.tx.Discard()
	r.root.Release()

	// Another snapshot may still read through this stage.
	g := r.generation
	if g.refs.Add(-1) == 0 && g.release != nil {
		g.release()
	}
}

// Store is a block graph backed kvtx store.
type Store struct {
	// le is the logger.
	le *logrus.Entry
	// wmtx ensures only one write transaction is active at a time.
	wmtx *semaphore.Weighted
	// rmtx guards the base cursor, current snapshot and writer.
	rmtx sync.RWMutex
	// baseRoot is the base root cursor to use.
	// the root cursor is derived with FollowRef from this cursor.
	baseRoot *bucket_lookup.Cursor
	// read holds the current root and its shared transaction.
	read *readSnapshot
	// writeTx is the current write tx.
	// canceled if the state changes mid-write
	// note: may not be set to nil when canceled.
	writeTx *storeTx
	// commitFn is a function to be called just before a commit is confirmed.
	// can be nil.
	commitFn CommitFn
}

// NewStore constructs a new store with a root cursor.
func NewStore(
	ctx context.Context,
	le *logrus.Entry,
	root *bucket_lookup.Cursor,
	commitFn CommitFn,
) (*Store, error) {
	// Build the first snapshot before publishing the store.
	read, err := openSnapshot(ctx, root.Clone(), new(cursorGeneration))
	if err != nil {
		return nil, err
	}
	return &Store{le: le, baseRoot: root, read: read, commitFn: commitFn, wmtx: semaphore.NewWeighted(1)}, nil
}

// GetRootRef gets the current root cursor reference.
func (s *Store) GetRootRef() *bucket.ObjectRef {
	s.rmtx.RLock()
	ref := s.read.root.GetRef()
	s.rmtx.RUnlock()
	return ref
}

// SetRootRef updates the root cursor to point to a new reference.
// Re-creates the internal read transaction with the updated state.
// Cancels any ongoing write tx (to be re-created against new state).
// Can return an error to indicate validation failure.
func (s *Store) SetRootRef(ctx context.Context, ref *bucket.ObjectRef) error {
	s.rmtx.Lock()
	defer s.rmtx.Unlock()

	return s.setRootRefLocked(ctx, ref)
}

// SetRootCursor installs a fresh generation even at an equal root. On success
// the last reader of the previous generation calls releasePrevious, or the
// store calls it immediately if there are no readers. On failure the caller
// retains the new cursor and the store keeps the previous one.
func (s *Store) SetRootCursor(ctx context.Context, root *bucket_lookup.Cursor, releasePrevious func()) error {
	// Decode the replacement without blocking readers or changing the old root.
	next, err := openSnapshot(ctx, root.Clone(), new(cursorGeneration))
	if err != nil {
		return err
	}

	// Switch generations atomically with reader admission.
	s.rmtx.Lock()
	prev := s.replaceReadLocked(next)
	s.baseRoot = root
	prev.generation.release = releasePrevious
	s.rmtx.Unlock()

	// Never close a stage under the store lock.
	prev.drop()
	return nil
}

// ReleaseRoot ends the store's ownership after the last writer. Existing
// readers can finish before release closes their storage.
func (s *Store) ReleaseRoot(release func()) {
	// Detach the last snapshot under the reader gate.
	s.rmtx.Lock()
	prev := s.read
	s.read = nil
	prev.generation.release = release
	s.rmtx.Unlock()

	// Release the store's reference outside the gate.
	prev.drop()
}

// NewTransaction returns a new transaction against the store.
// Indicate write if the transaction will not be read-only.
// Always call Discard() after the caller is done with the transaction.
func (s *Store) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	return s.NewKvtxBlockTransaction(ctx, write)
}

// NewKvtxBlockTransaction returns a new kvtx block transaction.
// Indicate write if the transaction will not be read-only.
// Always call Discard() after the caller is done with the transaction.
func (s *Store) NewKvtxBlockTransaction(ctx context.Context, write bool) (kvtx.BlockTx, error) {
	// writeTx is nil for a read-only tx
	if !write {
		s.rmtx.Lock()
		defer s.rmtx.Unlock()
		if s.read == nil {
			return nil, kvtx.ErrInvalidSnapshot
		}
		return s.newStoreTx(nil, nil), nil
	}

	// Released in Discard or Commit
	if err := s.wmtx.Acquire(ctx, 1); err != nil {
		return nil, err
	}

	// Guard the Store root while opening its write transaction.
	s.rmtx.Lock()
	defer s.rmtx.Unlock()

	// Open the block transaction against the current Store root.
	if s.read == nil {
		s.wmtx.Release(1)
		return nil, kvtx.ErrInvalidSnapshot
	}
	writeTx, writeBtx, err := buildBlockTx(ctx, s.read.root, true)
	if err != nil {
		s.wmtx.Release(1)
		return nil, err
	}

	// Retain the write transaction until commit or discard.
	storeTx := s.newStoreTx(writeTx, writeBtx)
	s.writeTx = storeTx
	return storeTx, nil
}

// setRootRefLocked updates the root reference while rmtx is locked.
func (s *Store) setRootRefLocked(ctx context.Context, ref *bucket.ObjectRef) error {
	next, err := s.openRootLocked(ctx, ref)
	if err != nil || next == nil {
		return err
	}
	s.replaceReadLocked(next).drop()
	return nil
}

// openRootLocked opens a snapshot at ref without publishing it, or returns nil
// when the store is at ref already. The caller publishes or drops the snapshot
// and holds rmtx.
func (s *Store) openRootLocked(ctx context.Context, ref *bucket.ObjectRef) (*readSnapshot, error) {
	// if no changes, ignore the call
	if s.read.root.GetRef().EqualsRef(ref) {
		return nil, nil
	}

	// validate the new root
	if err := ref.Validate(); err != nil {
		return nil, err
	}

	// Keep the old snapshot readable until its last reader leaves.
	nextRoot, err := s.baseRoot.FollowRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	return openSnapshot(ctx, nextRoot, s.read.generation)
}

// openSnapshot takes ownership of root even on failure.
func openSnapshot(ctx context.Context, root *bucket_lookup.Cursor, generation *cursorGeneration) (*readSnapshot, error) {
	// Validate the new backend before retaining its stage.
	tx, _, err := buildBlockTx(ctx, root, false)
	if err != nil {
		root.Release()
		return nil, err
	}

	// The store owns the first reference to this root.
	read := &readSnapshot{tx: tx, root: root, generation: generation}
	read.refs.Store(1)
	generation.refs.Add(1)
	return read, nil
}

// buildBlockTx builds a transaction over root.
func buildBlockTx(ctx context.Context, root *bucket_lookup.Cursor, write bool) (kvtx.BlockTx, *block.Transaction, error) {
	// Build the selected KV backend over the root block transaction.
	btx, bcs := root.BuildTransaction(nil)
	if !write {
		btx.SetReadOnly()
		btx = nil
	}
	mtx, err := BuildKvTransaction(ctx, bcs, write)
	if err != nil {
		return nil, nil, err
	}
	return mtx, btx, nil
}

// replaceReadLocked cancels any writer based on the previous snapshot and
// transfers that snapshot to the caller. The caller holds rmtx.
func (s *Store) replaceReadLocked(next *readSnapshot) *readSnapshot {
	if s.writeTx != nil {
		s.writeTx.Discard()
		s.writeTx = nil
	}
	prev := s.read
	s.read = next
	return prev
}

// _ is a type assertion
var _ kvtx.Store = (*Store)(nil)
