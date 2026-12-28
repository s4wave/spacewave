package provider_local

import (
	"context"
	"math"
	"sync/atomic"
	"time"

	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	kvtx_volume "github.com/s4wave/spacewave/db/volume/common/kvtx"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/packfile/packahead"
	"golang.org/x/sync/errgroup"
)

// settingsWatch follows the account settings across the mounts of their
// SharedObject. A mount ends while its watchers live, as on a restart, a retry
// or the account's stop, and then shows an empty state. That state says nothing
// about the settings, so the watch opens the next mount rather than return it:
// a store that took it for settings without a placement would drop its upload
// queue. SettingsHostEnd.tla models this.
type settingsWatch struct {
	// a is the account whose settings the watch follows.
	a *ProviderAccount
	// ref is the settings SharedObject.
	ref *sobject.SharedObjectRef
	// states is the settings state of the open mount.
	states ccontainer.Watchable[sobject.SharedObjectStateSnapshot]
	// snapshot is the last settings snapshot read from the open mount, or nil.
	snapshot sobject.SharedObjectStateSnapshot
	// ended is done once the open mount's host has ended.
	ended context.Context
	// release releases the open mount.
	release func()
}

// close releases the watched state and then the mounted settings object.
func (w *settingsWatch) close() {
	w.release()
}

// lookupAccountSettingsRef returns the account settings SharedObject, or nil
// when the account has no settings yet.
func (a *ProviderAccount) lookupAccountSettingsRef(ctx context.Context) (*sobject.SharedObjectRef, error) {
	ref, err := a.GetAccountSettingsRef(ctx)
	if errors.Is(err, sobject.ErrSharedObjectNotFound) {
		return nil, nil
	}
	return ref, err
}

// watchAccountSettings mounts the account settings for watching.
func (a *ProviderAccount) watchAccountSettings(ctx context.Context, ref *sobject.SharedObjectRef) (*settingsWatch, error) {
	w := &settingsWatch{a: a, ref: ref, release: func() {}}
	if err := w.open(ctx); err != nil {
		return nil, err
	}
	return w, nil
}

// open mounts the settings object, waiting for a mount that is starting, and
// then releases the mount open before. It leaves that one open on an error.
func (w *settingsWatch) open(ctx context.Context) error {
	// Mount the settings object and open its state for watching.
	so, releaseSo, err := w.a.MountSharedObject(ctx, w.ref, nil)
	if err != nil {
		return err
	}
	ended, end := context.WithCancel(context.Background())
	states, releaseStates, err := so.AccessSharedObjectState(ctx, end)
	if err != nil {
		end()
		releaseSo()
		return err
	}

	// Watch the new mount from its first snapshot.
	previous := w.release
	w.states, w.snapshot, w.ended = states, nil, ended
	w.release = func() {
		releaseStates()
		end()
		releaseSo()
	}
	previous()
	return nil
}

// next waits for the next settings change and returns the settings. The first
// settings of a later mount count as a change.
func (w *settingsWatch) next(ctx context.Context) (*account_settings.AccountSettings, error) {
	for {
		// Wait for the next snapshot of the open mount.
		snapshot, err := w.waitSnapshot(ctx)
		if err != nil {
			return nil, err
		}
		if snapshot != nil {
			w.snapshot = snapshot
			return account_settings.ReadSnapshot(ctx, snapshot)
		}

		// The mount ended, so follow the next one.
		if err := w.follow(ctx); err != nil {
			return nil, err
		}
	}
}

// follow opens the settings' next mount, waiting past each one that fails. The
// tracker retries a failed mount while anyone holds a reference, and the
// settings cannot change before a mount succeeds, so a failure is no news to
// the watcher. follow fails only when ctx or the account ends, or when the
// settings no longer exist.
func (w *settingsWatch) follow(ctx context.Context) error {
	// Watch the mount's health, which each attempt sets anew. The reference
	// also keeps the attempts coming.
	health, release, err := w.a.AccessSharedObjectHealth(ctx, w.ref, nil)
	if err != nil {
		return err
	}
	defer release()
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.a.lifecycleCtx, cancel)()

	// Read the health before each attempt, so a change during it ends the wait.
	for {
		seen := health.GetValue()
		err := w.open(ctx)
		if err == nil || waitCtx.Err() != nil || errors.Is(err, sobject.ErrSharedObjectNotFound) {
			return err
		}
		w.a.le.WithError(err).Debug("account settings mount failed, waiting for the next one")
		if _, err := health.WaitValueChange(waitCtx, seen, nil); err != nil {
			return err
		}
	}
}

// waitSnapshot waits for the open mount's next snapshot, or returns nil once
// the mount has ended.
func (w *settingsWatch) waitSnapshot(ctx context.Context) (sobject.SharedObjectStateSnapshot, error) {
	// End the wait with the mount's host, whose state no longer changes then.
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.ended, cancel)()
	snapshot, err := w.states.WaitValueChange(waitCtx, w.snapshot, nil)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil && (w.ended.Err() != nil || errors.Is(err, sobject.ErrMountEnded)) {
		return nil, nil
	}
	return snapshot, err
}

// nextBackend waits for the next settings change and returns the store's
// placement, the storage backend holding it and the SQL backend its reads fall
// back to, or nil for all three when the store is on the account's own storage.
// The fallback is nil when the placement selects no fallback.
func (t *bstoreTracker) nextBackend(
	ctx context.Context,
	watch *settingsWatch,
) (*account_settings.BlockStorePlacement, *account_settings.StorageBackend, *account_settings.StorageBackend, error) {
	// Read the next settings change and resolve this store's backend.
	settings, err := watch.next(ctx)
	if err != nil {
		return nil, nil, nil, err
	}

	// Resolve the placement and its storage backend for this store.
	placement := settings.FindBlockStorePlacement(t.id)
	if placement == nil {
		return nil, nil, nil, nil
	}
	backend := settings.FindStorageBackend(placement.GetStorageBackendId())
	if backend == nil {
		return nil, nil, nil, errors.Wrap(account_settings.ErrStorageBackendNotFound, placement.GetStorageBackendId())
	}

	// Resolve the read fallback, which the settings validate as an SQL backend.
	fallbackID := placement.GetFallbackStorageBackendId()
	if fallbackID == "" {
		return placement, backend, nil, nil
	}
	fallback := settings.FindStorageBackend(fallbackID)
	if fallback == nil {
		return nil, nil, nil, errors.Wrap(account_settings.ErrStorageBackendNotFound, fallbackID)
	}
	return placement, backend, fallback, nil
}

// uploadPolicy returns when a placement's cache settings upload its writes and
// how many bytes the local disk keeps. A low mark of zero or past the high
// mark is nine tenths of the high mark.
func uploadPolicy(cache *account_settings.BlockStoreCache) block_store_writeback.Policy {
	high := min(cache.GetResidentHighBytes(), math.MaxInt64)
	low := cache.GetResidentLowBytes()
	if low == 0 || low > high {
		low = high / 10 * 9
	}
	return block_store_writeback.Policy{
		Settle:          time.Duration(cache.GetSettleSeconds()) * time.Second,
		MaxPendingBytes: int64(min(cache.GetMaxPendingBytes(), math.MaxInt64)),
		ResidentHigh:    int64(high),
		ResidentLow:     int64(low),
		MaxUploadReads:  int(cache.GetMaxUploadReads()),
		UploadReadSlow:  time.Duration(cache.GetUploadReadSlowMillis()) * time.Millisecond,
		FillQueueBytes:  int64(min(cache.GetFillQueueBytes(), math.MaxInt64)),
	}
}

// runPlacedUploads keeps every placed block store mounted while the account
// runs, so writes queued in a closed Space still upload, and deletes the
// objects of the block stores that left a backend.
func (a *ProviderAccount) runPlacedUploads(ctx context.Context) error {
	// Watch the account settings for placement changes.
	ref, err := a.lookupAccountSettingsRef(ctx)
	if err != nil || ref == nil {
		return err
	}
	watch, err := a.watchAccountSettings(ctx, ref)
	if err != nil {
		return err
	}
	defer watch.close()

	// Hold a reference on every placed block store while the account runs.
	releases := a.newStorageReleases()
	releases.SetContext(ctx, true)
	defer releases.SetContext(nil, false)

	// Track the stores this replica holds by block store ID.
	held := make(map[string]*keyed.KeyedRef[string, *bstoreTracker])
	defer func() {
		for _, ref := range held {
			ref.Release()
		}
	}()

	// Sync pending releases with the settings' pending placements.
	for {
		settings, err := watch.next(ctx)
		if err != nil {
			return err
		}

		releases.SyncKeys(pendingStorageReleases(settings), false)

		// Release stores that left a backend and hold newly placed stores.
		placed := make(map[string]struct{}, len(settings.GetBlockStorePlacements()))
		for _, placement := range settings.GetBlockStorePlacements() {
			placed[placement.GetBlockStoreId()] = struct{}{}
		}
		for id, ref := range held {
			if _, ok := placed[id]; !ok {
				ref.Release()
				delete(held, id)
			}
		}
		for id := range placed {
			if held[id] == nil {
				held[id], _, _ = a.bstores.AddKeyRef(id)
			}
		}
	}
}

// backendStore is a block store on a storage backend's bucket.
type backendStore interface {
	block.StoreOps
	// Close releases the store's open readers.
	Close()
}

// cleanedStore is a backend store that keeps a liveness index of its packs
// and runs a cleaner over them, as block_store_s3.PackStore does.
type cleanedStore interface {
	// ObserveRemoved takes the blocks a committed Volume transaction removed.
	// It must not block.
	ObserveRemoved(refs []*block.BlockRef)
	// RunCleaner keeps the index and runs the cleaner until ctx ends.
	RunCleaner(ctx context.Context, live func(context.Context, []*block.BlockRef) ([]bool, error)) error
}

// removedWatcher is a volume that reports the blocks each committed
// transaction removed.
type removedWatcher interface {
	// WatchRemoved calls fn with each commit's removed blocks and returns a
	// function that ends the watch.
	WatchRemoved(fn func([]*block.BlockRef)) func()
}

// childListProvider is a volume that serves recorded collector child lists.
type childListProvider interface {
	// GetChildList returns a block's recorded child refs and what they prove.
	GetChildList(ctx context.Context, ref *block.BlockRef) ([]*block.BlockRef, block.RefsSource, error)
}

// childListReceiver is a cleanedStore that accepts a Volume child-list lookup
// for spread measurement and root locality regrouping.
type childListReceiver interface {
	// SetChildListFunc registers the Volume child-list lookup.
	SetChildListFunc(fn func(context.Context, *block.BlockRef) ([]*block.BlockRef, block.RefsSource, error))
}

// preloader is a backend store that can read its packfile entries before its
// first read.
type preloader interface {
	// Preload starts loading the descriptors needed for later lookups.
	Preload(ctx context.Context) error
}

// openBackend is the open store of a storage backend.
type openBackend struct {
	// backend is the storage backend the store reads and writes.
	backend *account_settings.StorageBackend
	// store is the block store on the backend's bucket.
	store backendStore
	// s3 is the bucket's range reader when the backend is S3.
	s3 *block_store_s3.Client
}

// runUpload uploads the store's queued blocks, and the finalized packs drain
// holds when it is not nil, to the backend's bucket, which also serves reads
// the local store misses.
//
// The bucket store stays open across failed uploads and their retries, so an
// unreachable bucket fails reads with its own error and the store keeps the
// packfiles it knows. Clearing or changing the placement cancels ctx and
// closes the store. With serve set it only opens the store for reads, until
// ctx ends, and uploads and drains nothing. Otherwise a store with a cleaner
// runs it beside the upload, judging liveness with live and hearing of the
// volume's removals. While remote storage is refused it opens nothing and
// waits for ctx, so the queued writes stay queued and nothing retries.
func (t *bstoreTracker) runUpload(
	ctx context.Context,
	wb *block_store_writeback.Store,
	drain *packahead.Drain,
	backend *account_settings.StorageBackend,
	serve bool,
	live func(context.Context, []*block.BlockRef) ([]bool, error),
) error {
	// Reopen the backend store when the placement changed.
	remote := t.remote.Load()
	if remote == nil || !remote.backend.EqualVT(backend) {
		opened, err := t.openBackendStore(ctx, backend)
		if errors.Is(err, ErrRemoteStorageRefused) {
			t.a.le.WithError(err).WithField("bstore-id", t.id).Warn("storage backend refused, serving local blocks and keeping writes queued")
			<-ctx.Done()
			return context.Cause(ctx)
		}
		if err != nil {
			// A placement that changed during the open says nothing about
			// the backend.
			if ctx.Err() == nil {
				wb.SetError(err)
			}
			return err
		}
		remote = opened
		t.swapRemote(remote)

		// Drop the failure of an earlier open. With nothing queued, no
		// upload follows to clear it.
		wb.SetError(nil)

		// Read the store's packfile entries now, so the first read it serves
		// after a start, often a commit holding the World writer, does not
		// wait behind a cold read of them. A failed load retries on that read.
		if pre, ok := remote.store.(preloader); ok {
			go func() {
				if err := pre.Preload(ctx); err != nil && ctx.Err() == nil {
					t.a.le.WithError(err).Warn("unable to preload the backend's packfile entries")
				}
			}()
		}
	}

	// Serve mode keeps the store open for reads alone.
	if serve {
		<-ctx.Done()
		t.swapRemote(nil)
		return ctx.Err()
	}

	// Upload the queued blocks and the finalized packs, both paced by the
	// account's admit, closing the store when the context ends. A backend
	// that takes no packfiles leaves the packs local.
	eg, egCtx := errgroup.WithContext(ctx)
	eg.Go(func() error {
		return wb.UploadPaced(egCtx, remote.store, t.admitUpload)
	})
	if drain != nil {
		if packRemote, ok := remote.store.(packahead.Remote); ok {
			eg.Go(func() error {
				t.runDrain(egCtx, drain, packRemote)
				return nil
			})
		} else {
			t.a.le.WithField("bstore-id", t.id).Warn("storage backend takes no packfiles, keeping the packahead log local")
		}
	}
	if cleaned, ok := remote.store.(cleanedStore); ok {
		if recv, ok := remote.store.(childListReceiver); ok {
			if clp, ok := t.a.vol.(childListProvider); ok {
				recv.SetChildListFunc(clp.GetChildList)
			}
		}
		eg.Go(func() error {
			if vol, ok := t.a.vol.(removedWatcher); ok {
				defer vol.WatchRemoved(cleaned.ObserveRemoved)()
			}
			return cleaned.RunCleaner(egCtx, live)
		})
	}
	err := eg.Wait()
	if ctx.Err() != nil {
		t.swapRemote(nil)
	}
	return err
}

// drainRetryDelay is how long a failed pack drain waits before it retries.
const drainRetryDelay = 5 * time.Second

// runDrain drains the store's packahead log to remote until ctx ends,
// retrying after a failed step, so a pack the backend refuses never stops
// the queued block upload beside it.
func (t *bstoreTracker) runDrain(ctx context.Context, drain *packahead.Drain, remote packahead.Remote) {
	// The drain's reads and writes of the remote, its uploads and
	// presence checks, run in the background class.
	ctx = block.WithBackground(ctx)
	for {
		err := drain.Run(ctx, remote)
		if ctx.Err() != nil {
			return
		}
		t.a.le.WithError(err).WithField("bstore-id", t.id).Warn("packahead drain failed, retrying")
		select {
		case <-ctx.Done():
			return
		//gostyle:timer backoff
		case <-time.After(drainRetryDelay):
		}
	}
}

// openBackendStore opens the backend's bucket with its credential Secret.
func (t *bstoreTracker) openBackendStore(
	ctx context.Context,
	backend *account_settings.StorageBackend,
) (*openBackend, error) {
	// An FTPS server logs in from its netrc file and has no credential Secret.
	le := t.a.le.WithField("bstore-id", t.id)
	if location := backend.GetFtps(); location.SizeVT() != 0 {
		store, err := buildFTPSBlockStore(le, location, nil, t.packIndexStore())
		if err != nil {
			return nil, err
		}
		return &openBackend{backend: backend, store: store}, nil
	}

	// Read the credentials of the placed S3, SQL or Google Drive backend.
	creds, err := t.a.storageManager.ReadStorageCredentials(ctx, backend)
	if err != nil {
		return nil, err
	}

	// SQL needs no ranged-object reader.
	if location := backend.GetSql(); location.SizeVT() != 0 {
		store, err := buildSQLBlockStore(ctx, le, location, t.id, creds)
		if err != nil {
			return nil, err
		}
		return &openBackend{backend: backend, store: store}, nil
	}

	// A Google Drive folder signs in with the Secret's refresh token.
	if location := backend.GetGdrive(); location.SizeVT() != 0 {
		store, err := buildGdriveBlockStore(le, location, t.id, creds, t.packIndexStore())
		if err != nil {
			return nil, err
		}
		return &openBackend{backend: backend, store: store}, nil
	}

	// Share the open S3 client with the optional cold tier on this placement.
	store, client, err := buildS3BlockStore(le, backend.GetS3(), t.id, creds, t.packIndexStore())
	if err != nil {
		return nil, err
	}
	t.fillWindows(store)
	return &openBackend{backend: backend, store: store, s3: client}, nil
}

// openFallbackStore opens the SQL backend the store reads after its own
// backend misses, with the backend's credential Secret. The store is read only
// to its callers and connects on its first read.
func (t *bstoreTracker) openFallbackStore(
	ctx context.Context,
	backend *account_settings.StorageBackend,
) (backendStore, error) {
	// Open the fallback's table with its credential Secret.
	creds, err := t.a.storageManager.ReadStorageCredentials(ctx, backend)
	if err != nil {
		return nil, err
	}
	le := t.a.le.WithField("bstore-id", t.id).WithField("fallback", backend.GetId())
	return buildSQLFallbackStore(le, backend.GetSql(), t.id, creds)
}

// swapRemote replaces the open backend store and closes the previous one.
func (t *bstoreTracker) swapRemote(next *openBackend) {
	// Publish the handle and wake the waiters before releasing the old store.
	var prev *openBackend
	t.remoteBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		prev = t.remote.Swap(next)
		if prev != next {
			broadcast()
		}
	})

	// Closing a backend may block or call back into the tracker.
	if prev != nil && prev != next {
		prev.store.Close()
	}
}

// SetSQLPrimary makes the account's block stores placed on an SQL backend, as
// mounted after the call, write to that backend and read the local bucket, read
// only, before the backend. SetSQLPrimary also stops the account's GC cleanup
// and backend reclaim, since the backend's blocks reference local blocks
// without graph edges.
func (a *ProviderAccount) SetSQLPrimary(primary bool) {
	a.sqlPrimary.Store(primary)
}

// sqlMaxConns is the pool size of the SQL backend stores opened after it is
// set, zero for the store's default pool size.
var sqlMaxConns atomic.Int32

// SetSQLMaxConns bounds the open connections of each SQL backend store opened
// after the call. Zero or less uses the store's default pool size.
func SetSQLMaxConns(n int) {
	sqlMaxConns.Store(int32(max(n, 0))) // #nosec G115 -- pool sizes fit in int32.
}

// packIndexStores maps the storage volume ID of an account to the store its
// pack indexes live in, as SetPackIndexStore registered it.
var packIndexStores rwMap[string, kvtx.Store]

// SetPackIndexStore keeps the pack indexes of the FTPS and S3 placed block
// stores of the account providerID/accountID in store instead of the account
// volume. It must be called before the account starts, since the account
// mounts its placed block stores as it starts. Each index keeps its block
// store's key prefix, so the keys match the ones the volume would hold and a
// copy moves them unchanged. A nil store returns the account to its volume.
// The caller keeps store open while the account runs.
func SetPackIndexStore(providerID, accountID string, store kvtx.Store) {
	id := StorageVolumeID(providerID, accountID)
	if store == nil {
		packIndexStores.Delete(id)
		return
	}
	packIndexStores.Store(id, store)
}

// packIndexStore returns the key space for the pack index of the block store's
// packs: the account's registered pack index store when it has one, else the
// account volume's, or nil when the volume has no key/value store.
func (t *bstoreTracker) packIndexStore() kvtx.Store {
	// Prefer the account's registered index store over its volume.
	prefix := block_store_s3.PackIndexPrefix(t.id)
	id := StorageVolumeID(t.a.GetProviderID(), t.a.GetAccountID())
	if store, ok := packIndexStores.Load(id); ok {
		return kvtx_prefixer.NewPrefixer(store, prefix)
	}
	kvVol, ok := t.a.vol.(kvtx_volume.KvtxVolume)
	if !ok {
		return nil
	}
	return kvtx_prefixer.NewPrefixer(kvVol.GetKvtxStore(), prefix)
}
