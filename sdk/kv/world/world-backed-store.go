package s4wave_kv_world

import (
	"bytes"
	"context"
	"sync"

	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// WorldBackedStore wraps a KVTX block store and commits root updates through world ops.
//
// Invariant: a reader sees only roots the World held. A write transaction's root
// reaches the inner store through refreshInnerRoot, once the World accepted the
// operation that references it, so a write whose operation is in flight or was
// refused stays private to its transaction.
type WorldBackedStore struct {
	// inner is the KVTX block store at the object root.
	inner *kvtx_block.Store
	// ws publishes committed roots.
	ws world.WorldState
	// key is the world object key.
	key string
	// stage owns the store's writes until the World references them. writeMtx
	// guards it.
	stage world.WorldStage
	// worldRoot is the object root the World last gave the store. writeMtx
	// guards it.
	worldRoot *bucket.ObjectRef

	// mtx guards tx, admitted and closed.
	mtx sync.Mutex
	// writeMtx serializes write transactions. A client holds it for the life of
	// its write transaction, so every wait for it ends with the waiter's context.
	writeMtx csync.Mutex
	// tx is the open write transaction, if any.
	tx *worldBackedTx
	// admitted is set while a holder of writeMtx uses the inner store and stage.
	admitted bool
	// closed refuses new holders of writeMtx once Close ran. The admitted holder
	// releases the stage when it leaves.
	closed bool
}

// errRootCaptured is what captureCommittedRoot returns to end the inner commit
// without publishing its root to readers.
var errRootCaptured = errors.New("kv/store: root captured for the world operation")

// admit takes writeMtx to use the inner store and stage, and returns the release
// that gives them up. It returns ErrInvalidSnapshot once the store closed.
func (s *WorldBackedStore) admit(ctx context.Context) (func(), error) {
	// Wait for the current holder.
	release, err := s.writeMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}

	// Refuse a closed store, whose stage is gone.
	s.mtx.Lock()
	closed := s.closed
	s.admitted = !closed
	s.mtx.Unlock()
	if closed {
		release()
		return nil, kvtx.ErrInvalidSnapshot
	}

	// Give up the hold, releasing what a Close left to it, before the next one.
	return func() {
		// End the hold, so a later Close releases the stage itself.
		s.mtx.Lock()
		s.admitted = false
		closed := s.closed
		s.mtx.Unlock()

		// Release the stage of a store that closed meanwhile, then writeMtx.
		if closed {
			s.inner.ReleaseRoot(s.stage.Release)
		}
		release()
	}, nil
}

// NewWorldBackedStore opens a KVTX store against a world object's current
// root. The store stages its writes until it publishes the root that
// references them. Close releases the stage.
func NewWorldBackedStore(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	objectKey string,
) (*WorldBackedStore, error) {
	// Require the World state, root cursor, and object key for the store.
	if ws == nil {
		return nil, objecttype.ErrWorldStateRequired
	}
	if objectKey == "" {
		return nil, world.ErrEmptyObjectKey
	}

	// Open a staged cursor at the object's current root.
	root, stage, rootRef, err := world.OpenStagedObject(ctx, ws, objectKey)
	if err != nil {
		return nil, err
	}

	// Open the KVTX store on the staged root.
	st := &WorldBackedStore{
		ws:        ws,
		key:       objectKey,
		stage:     stage,
		worldRoot: rootRef,
	}
	inner, err := kvtx_block.NewStore(ctx, le, root, st.captureCommittedRoot)
	if err != nil {
		stage.Release()
		return nil, err
	}
	st.inner = inner
	return st, nil
}

// restage moves the store to a new stage at the object's current root when the
// World retired its stage, such as after a removal replaced the World's block
// key. The caller holds writeMtx.
func (s *WorldBackedStore) restage(ctx context.Context) error {
	// Keep a stage that takes writes.
	retired, err := world.StageRetired(ctx, s.stage)
	if err != nil || !retired {
		return err
	}

	// Replace it.
	root, stage, rootRef, err := world.OpenStagedObject(ctx, s.ws, s.key)
	if err != nil {
		return err
	}
	if err := s.inner.SetRootCursor(ctx, root, s.stage.Release); err != nil {
		stage.Release()
		return err
	}
	s.stage, s.worldRoot = stage, rootRef
	return nil
}

// baseRoot returns ref, the root the store is at, as the World names it when
// the World gave it. Following a root can change its transform table, and an
// operation whose base differs from the World's replays its changes instead of
// taking the root. The caller holds writeMtx.
func (s *WorldBackedStore) baseRoot(ref *bucket.ObjectRef) *bucket.ObjectRef {
	if ref.GetRootRef().EqualsRef(s.worldRoot.GetRootRef()) {
		return s.worldRoot.Clone()
	}
	return ref
}

// Close releases the root cursor and stage owned by the store. A write
// transaction still open, such as one waiting for its World operation when its
// client disconnected, keeps both until it ends.
func (s *WorldBackedStore) Close() {
	// Close the store once, leaving the release to an admitted holder.
	if s == nil {
		return
	}
	s.mtx.Lock()
	idle := !s.closed && !s.admitted
	s.closed = true
	s.mtx.Unlock()

	// Release an idle store now. Open readers finish on their own snapshots.
	if idle {
		s.inner.ReleaseRoot(s.stage.Release)
	}
}

// WatchPrefix streams current key/value snapshots for a prefix after world commits.
func (s *WorldBackedStore) WatchPrefix(ctx context.Context, prefix []byte, cb func(entries []kvtx.WatchEntry) error) error {
	return s.WatchPrefixBounded(ctx, prefix, kvtx.WatchLimits{}, cb)
}

// WatchPrefixBounded streams current key/value snapshots for a prefix after
// world commits while each snapshot stays within limits.
// Returns ErrWatchLimit without any callback when a snapshot exceeds limits.
func (s *WorldBackedStore) WatchPrefixBounded(ctx context.Context, prefix []byte, limits kvtx.WatchLimits, cb func(entries []kvtx.WatchEntry) error) error {
	// Skip the World watch when there is no snapshot consumer.
	if cb == nil {
		return nil
	}

	// Retain the World object, the last delivered snapshot, and the root it
	// was scanned from.
	var (
		prev     []kvtx.WatchEntry
		prevRoot *bucket.ObjectRef
		havePrev bool
	)
	obj, err := world.MustGetObject(ctx, s.ws, s.key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}

	// Deliver changed snapshots as the World object advances its revision.
	for {
		// Stop the World watch when its context is canceled.
		if err := ctx.Err(); err != nil {
			return err
		}

		// Read the World revision before scanning its current KV snapshot.
		root, rev, err := obj.GetRootRef(ctx)
		if err != nil {
			return err
		}

		// Skip the scan when no key under the prefix changed since the
		// scanned root.
		changed := !havePrev
		if havePrev {
			changed, err = s.prefixChanged(ctx, prevRoot, root, prefix)
			if err != nil {
				return err
			}
		}

		// Scan the prefix within the requested snapshot limits, and deliver
		// the snapshot only when its entries have changed.
		if changed {
			entries, scanned, err := s.scanWatchPrefix(ctx, prefix, limits)
			if err != nil {
				return err
			}
			if !havePrev || !kvWatchEntriesEqual(prev, entries) {
				if err := cb(entries); err != nil {
					return err
				}
				prev = entries
				havePrev = true
			}
			prevRoot = scanned
		}

		// Wait for the World object to publish its next revision.
		if _, err := obj.WaitRev(ctx, rev+1, false); err != nil {
			return err
		}
	}
}

// prefixChanged reports whether a key under prefix differs between two KV
// roots, reading only the tree nodes that may hold such a key. A root whose
// blocks are unavailable counts as changed, so the caller rescans.
func (s *WorldBackedStore) prefixChanged(ctx context.Context, before, after *bucket.ObjectRef, prefix []byte) (bool, error) {
	// Equal roots hold equal keys, and an empty root cannot be compared.
	if before.EqualsRef(after) {
		return false, nil
	}
	if before.GetEmpty() || after.GetEmpty() {
		return true, nil
	}

	// Compare the two roots within the prefix.
	var changed bool
	ranges := []kvtx_block.KeyRange{kvtx_block.PrefixKeyRange(prefix)}
	err := s.ws.AccessWorldState(ctx, before, func(beforeCs *bucket_lookup.Cursor) error {
		return s.ws.AccessWorldState(ctx, after, func(afterCs *bucket_lookup.Cursor) error {
			// List the changed keys under the prefix.
			_, left := beforeCs.BuildTransaction(nil)
			_, right := afterCs.BuildTransaction(nil)
			keys, err := kvtx_block.ChangedKeysIn(ctx, left, right, ranges)
			changed = len(keys) != 0
			return err
		})
	})
	if errors.Is(err, block.ErrNotFound) {
		return true, nil
	}
	return changed, err
}

// scanWatchPrefix scans one bounded snapshot in stable sorted key order and
// returns it with the root it was read from. It checks the record count before loading another value and the key and value
// bytes before cloning the next entry, returning ErrWatchLimit with no partial
// snapshot.
func (s *WorldBackedStore) scanWatchPrefix(
	ctx context.Context,
	prefix []byte,
	limits kvtx.WatchLimits,
) ([]kvtx.WatchEntry, *bucket.ObjectRef, error) {
	// Refresh the block root and open a read transaction between writes.
	release, err := s.admit(ctx)
	if err != nil {
		return nil, nil, err
	}
	root, tx, err := func() (*bucket.ObjectRef, kvtx.Tx, error) {
		// Hold the writers out while the root and transaction are read.
		defer release()
		root, err := s.refreshInnerRoot(ctx)
		if err != nil {
			return nil, nil, err
		}
		tx, err := s.inner.NewTransaction(ctx, false)
		return root, tx, err
	}()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Discard()

	// Scan sorted prefix entries while accounting for snapshot limits.
	var (
		entries    []kvtx.WatchEntry
		numBytes   uint64
		numRecords uint64
	)
	it := tx.Iterate(ctx, prefix, true, false)
	defer it.Close()
	for it.Next() {
		// Enforce the snapshot record limit before loading another value.
		if limits.MaxRecords != 0 && numRecords >= limits.MaxRecords {
			return nil, nil, kvtx.ErrWatchLimit
		}

		// Load the next prefix entry and enforce the snapshot byte limit.
		key := it.Key()
		value, err := it.Value()
		if err != nil {
			return nil, nil, err
		}
		if limits.MaxBytes != 0 && numBytes+uint64(len(key))+uint64(len(value)) > limits.MaxBytes {
			return nil, nil, kvtx.ErrWatchLimit
		}

		// Retain an independent entry and account for its snapshot size.
		entries = append(entries, kvtx.WatchEntry{
			Key:   bytes.Clone(key),
			Value: bytes.Clone(value),
		})
		numRecords++
		numBytes += uint64(len(key)) + uint64(len(value))
	}

	// Report an iterator failure before returning the completed snapshot.
	if err := it.Err(); err != nil {
		return nil, nil, err
	}
	return entries, root, nil
}

// kvWatchEntriesEqual reports whether two snapshots hold the same entries in
// the same order.
func kvWatchEntriesEqual(a, b []kvtx.WatchEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i].Key, b[i].Key) || !bytes.Equal(a[i].Value, b[i].Value) {
			return false
		}
	}
	return true
}

// NewTransaction returns a KVTX transaction.
func (s *WorldBackedStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	// Open a reader without waiting for the writer.
	if !write {
		return s.inner.NewTransaction(ctx, false)
	}

	// Wait for the current writer, then leave a stage the World retired.
	release, err := s.admit(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.restage(ctx); err != nil {
		release()
		return nil, err
	}

	// Retain the block root the mutations start from.
	baseRoot := s.baseRoot(s.inner.GetRootRef())

	// Open the block transaction and release the writer lock on failure.
	tx, err := s.inner.NewTransaction(ctx, true)
	if err != nil {
		release()
		return nil, err
	}

	// Register the World transaction to capture the next committed block root.
	wtx := &worldBackedTx{
		store:        s,
		inner:        tx,
		baseRoot:     baseRoot,
		writeRelease: release,
	}
	s.mtx.Lock()
	s.tx = wtx
	s.mtx.Unlock()
	return wtx, nil
}

// captureCommittedRoot keeps the root of the active transaction's inner commit
// and returns errRootCaptured, so the inner store does not publish the root to
// readers before the World holds it.
func (s *WorldBackedStore) captureCommittedRoot(root *bucket.ObjectRef) error {
	// Require a populated block root before attaching it to a transaction.
	if root == nil || root.GetEmpty() {
		return errors.New("kv/store: committed root is empty")
	}

	// Capture the committed block root under the active transaction lock.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if s.tx == nil {
		return errors.New("kv/store: committed root captured without active transaction")
	}
	s.tx.committedRoot = root.Clone()
	return errRootCaptured
}

func (s *WorldBackedStore) clearActiveTx(tx *worldBackedTx) {
	s.mtx.Lock()
	if s.tx == tx {
		s.tx = nil
	}
	s.mtx.Unlock()
}

func (s *WorldBackedStore) refreshInnerRoot(ctx context.Context) (*bucket.ObjectRef, error) {
	// Retain the World object while reading its current root.
	obj, err := world.MustGetObject(ctx, s.ws, s.key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}

	// Read the World root for the inner block store.
	root, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.inner.SetRootRef(ctx, root); err != nil {
		return nil, err
	}
	s.worldRoot = root
	return root, nil
}

type worldBackedTx struct {
	store         *WorldBackedStore
	inner         kvtx.Tx
	baseRoot      *bucket.ObjectRef
	committedRoot *bucket.ObjectRef
	mutations     []*KvMutation
	releaseOnce   sync.Once
	// writeRelease admits the next writer.
	writeRelease func()
}

// Commit stores KVTX data, advances the world object root outside KVTX locks, then
// publishes the root the World holds to the store's readers.
func (t *worldBackedTx) Commit(ctx context.Context) error {
	// Store the transaction's blocks and capture their root, which the inner
	// store does not publish, while retaining the writer lock.
	defer t.releaseWrite()
	err := t.inner.Commit(ctx)
	if err == nil {
		err = errors.New("kv/store: committed root was not captured")
	}
	if !errors.Is(err, errRootCaptured) {
		return err
	}
	root := t.committedRoot

	// Advance the World root with the transaction mutations, then drop the
	// stage's ownership of the root: the World now references it, or the
	// operation failed and nothing will. A lost release only keeps the root
	// until Close.
	_, _, err = t.store.ws.ApplyWorldOp(ctx, NewKvSetRootOp(t.store.key, t.baseRoot, root, t.mutations), peer.ID(""))
	_ = t.store.stage.ReleaseRoots(ctx, []*block.BlockRef{root.GetRootRef()})
	if err != nil {
		return &CommitPersistedError{Err: err}
	}

	// Publish the root the World operation set to the store's readers.
	if _, err := t.store.refreshInnerRoot(ctx); err != nil {
		return &CommitPersistedError{Err: err}
	}
	return nil
}

// Discard discards the transaction.
func (t *worldBackedTx) Discard() {
	t.releaseWrite()
	t.inner.Discard()
}

func (t *worldBackedTx) releaseWrite() {
	t.releaseOnce.Do(func() {
		t.store.clearActiveTx(t)
		t.writeRelease()
	})
}

// Size returns the number of keys in the transaction.
func (t *worldBackedTx) Size(ctx context.Context) (uint64, error) {
	return t.inner.Size(ctx)
}

// Get returns the value for a key.
func (t *worldBackedTx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	return t.inner.Get(ctx, key)
}

// Exists checks whether a key exists.
func (t *worldBackedTx) Exists(ctx context.Context, key []byte) (bool, error) {
	return t.inner.Exists(ctx, key)
}

// Set sets a key in the transaction.
func (t *worldBackedTx) Set(ctx context.Context, key, value []byte) error {
	if err := t.inner.Set(ctx, key, value); err != nil {
		return err
	}
	t.mutations = append(t.mutations, &KvMutation{
		Kind:  KvMutationKind_KV_MUTATION_KIND_SET,
		Key:   bytes.Clone(key),
		Value: bytes.Clone(value),
	})
	return nil
}

// Delete deletes a key in the transaction.
func (t *worldBackedTx) Delete(ctx context.Context, key []byte) error {
	if err := t.inner.Delete(ctx, key); err != nil {
		return err
	}
	t.mutations = append(t.mutations, &KvMutation{
		Kind: KvMutationKind_KV_MUTATION_KIND_DELETE,
		Key:  bytes.Clone(key),
	})
	return nil
}

// ScanPrefix scans key-value pairs by prefix.
func (t *worldBackedTx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	return t.inner.ScanPrefix(ctx, prefix, cb)
}

// ScanPrefixKeys scans keys by prefix.
func (t *worldBackedTx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	return t.inner.ScanPrefixKeys(ctx, prefix, cb)
}

// Iterate returns an iterator over the transaction.
func (t *worldBackedTx) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	return t.inner.Iterate(ctx, prefix, sort, reverse)
}

var (
	_ kvtx.Store = (*WorldBackedStore)(nil)
	_ kvtx.Tx    = (*worldBackedTx)(nil)
)
