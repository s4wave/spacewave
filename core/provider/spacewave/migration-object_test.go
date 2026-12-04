package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/bucket"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
)

// TestCloudMigrationFlushBeforeTransfer keeps pending writes under their source
// authority until the cloud has accepted them, including a failed flush.
func TestCloudMigrationFlushBeforeTransfer(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "published"
		if fail {
			name = "flush-failed"
		}
		t.Run(name, func(t *testing.T) {
			var flushed, transferred atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/resource/transfer" || r.Method != http.MethodPost {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				if !flushed.Load() {
					t.Error("resource authority changed before pending writes were published")
				}
				transferred.Store(true)
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			source := NewTestProviderAccount(t, server.URL)
			destination := NewTestProviderAccount(t, server.URL)
			flushErr := errors.New("cloud upload interrupted")
			object := &SharedObject{tkr: &sobjectTracker{id: "pending-space"}, blkStore: &BlockStore{forceSync: func(context.Context) error {
				if fail {
					return flushErr
				}
				flushed.Store(true)
				return nil
			}}}
			err := destination.ImportMigrationObject(t.Context(), source, object, nil, nil)
			if fail {
				if !errors.Is(err, flushErr) || transferred.Load() {
					t.Fatalf("failed flush changed resource authority: transferred=%v err=%v", transferred.Load(), err)
				}
			} else if err != nil || !transferred.Load() {
				t.Fatalf("published resource did not transfer: transferred=%v err=%v", transferred.Load(), err)
			}
		})
	}
}

// TestCloudMigrationHeldBlockFails checks that a same-cloud migration whose
// source store holds a dirty block that reads corrupt fails before the
// transfer: ForceSync reports the held block, no checkpoint is published, the
// account epoch does not move and the source keeps the block dirty.
func TestCloudMigrationHeldBlockFails(t *testing.T) {
	var transferred, checkpoints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/resource/transfer":
			transferred.Add(1)
		case strings.HasSuffix(r.URL.Path, "/checkpoint"):
			checkpoints.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// Read the source's only dirty block as corrupt before the flush.
	_, key := newTestGenesisState(t)
	syncer := newDirtySyncExecuteTestController(t, newTestPublicationClient(server, key, mustPeerID(t, key)), nil)
	ref, err := block.BuildBlockRef([]byte("dirty block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	syncer.upper = &corruptUpperStore{StoreOps: syncer.upper, bad: ref.GetHash()}
	source := NewTestProviderAccount(t, server.URL)
	destination := NewTestProviderAccount(t, server.URL)
	epoch := destination.state.epoch
	object := &SharedObject{tkr: &sobjectTracker{id: "held-space"}, blkStore: &BlockStore{forceSync: syncer.FlushNowUnordered}}

	err = destination.ImportMigrationObject(t.Context(), source, object, nil, nil)
	if !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("migration = %v; want the held block error", err)
	}
	if transferred.Load() != 0 || checkpoints.Load() != 0 || destination.state.epoch != epoch {
		t.Fatalf("transferred = %d, checkpoints = %d, epoch %d -> %d; want nothing moved",
			transferred.Load(), checkpoints.Load(), epoch, destination.state.epoch)
	}
	if pending, err := syncer.scanDirtyCandidates(t.Context()); err != nil || len(pending) != 1 {
		t.Fatalf("source dirty = %d blocks, %v; want the held block", len(pending), err)
	}
}

// repeatedImportObject is a local source object whose signed history is one
// change.
type repeatedImportObject struct {
	sobject.SharedObject
}

func (repeatedImportObject) GetSharedObjectID() string { return "repeated-space" }

func (repeatedImportObject) ReadSharedObjectFullConfigHistory(context.Context, *sobject.SharedObjectConfig) ([]*sobject.SOConfigChange, error) {
	return []*sobject.SOConfigChange{{ConfigSeqno: 1}}, nil
}

// TestCloudMigrationRepeatFails checks that an import into a cloud that holds
// the object under another config, as after an interrupted import and a config
// change, fails with ErrMigrationTargetExists and posts nothing more, since the
// held copy lacks that change.
func TestCloudMigrationRepeatFails(t *testing.T) {
	var after atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path.Base(r.URL.Path) != "create-with-state" {
			after.Add(1)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"code":"initialization_conflict","message":"Shared object generation or ownership conflicts with the request"}`))
	}))
	defer server.Close()
	destination := NewTestProviderAccount(t, server.URL)
	entry := &sobject.SharedObjectListEntry{Meta: &sobject.SharedObjectMeta{BodyType: "notes"}}
	err := destination.ImportMigrationObject(t.Context(), nil, repeatedImportObject{}, entry, &sobject.SOState{Checkpoint: &sobject.SOCheckpoint{Inner: []byte("held")}})
	if !errors.Is(err, ErrMigrationTargetExists) || after.Load() != 0 {
		t.Fatalf("repeated import returned %v after %d more requests, want ErrMigrationTargetExists and none", err, after.Load())
	}
}

// TestCloudMigrationSpaceCopyHeldFails checks the copy of a Space into
// another cloud: when the destination store's flush holds a corrupt dirty
// block the copy wrote, the copy fails with the held error and posts no
// second checkpoint.
func TestCloudMigrationSpaceCopyHeldFails(t *testing.T) {
	var checkpoints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/checkpoint") {
			checkpoints.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// The destination store is the production one: the cloud overlay over a
	// marking upper, so the copy marks what it writes dirty. The copied root
	// reads back corrupt, so only the copy's mark can hold the flush.
	key, pid := generateTestKeypair(t)
	client := newTestPublicationClient(server, key, pid)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	src := newSyncTestBlockStore()
	root, _, err := src.PutBlock(t.Context(), []byte("space root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	syncer.upper = &corruptUpperStore{StoreOps: syncer.upper, bad: root.GetHash()}
	dirtyUpper := block_store_writeback.NewMarkingStore(syncer.upper, syncer.MarkDirty)
	overlay := block.NewWriteCacheOverlay(t.Context(), syncer.le, newSyncTestBlockStore(), dirtyUpper, nil)
	destination := NewTestProviderAccount(t, server.URL)
	dst := &BlockStore{ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("held-space", overlay)}, forceSync: syncer.FlushNowUnordered}
	destination.bstores = keyed.NewKeyedRefCount(func(id string) (keyed.Routine, *bstoreTracker) {
		return nil, &bstoreTracker{a: destination, id: id, bstoreCtr: ccontainer.NewCContainer(dst), errCh: make(chan error, 1)}
	})

	// Copy the root: the flush holds it back and no checkpoint follows.
	err = destination.copyMigrationSpace(t.Context(), client, "held-space", src, []*block.BlockRef{root}, &sobject.SOCheckpoint{Inner: []byte("state")})
	var heldErr *heldError
	if !errors.As(err, &heldErr) || !errors.Is(err, block.ErrBlockCorrupt) || heldErr.count != 1 {
		t.Fatalf("copy = %v; want the copied root held", err)
	}
	if checkpoints.Load() != 0 {
		t.Fatalf("checkpoints = %d; want none posted over a held store", checkpoints.Load())
	}
	if found, err := syncer.upper.GetBlockExists(t.Context(), root); err != nil || !found {
		t.Fatalf("copied root: found = %v, err = %v", found, err)
	}
}

// TestCloudMigrationSpaceCopyHeld checks that a copy into a cloud store lands
// held in the local cache bucket: the bucket's Volume frees, so an unheld put
// fails, and a collection during the flush keeps the copied root.
func TestCloudMigrationSpaceCopyHeld(t *testing.T) {
	var checkpoints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/checkpoint") {
			checkpoints.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// The destination is the production chain over a bucket of a Volume that
	// frees: source tracker, marking upper, cloud overlay, block store.
	ctx := t.Context()
	vol, err := volume_kvtx.NewVolume(ctx, "test/cloud-cache", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(),
		&store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: "1ns"}, false, false, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vol.Close() })
	key, pid := generateTestKeypair(t)
	client := newTestPublicationClient(server, key, pid)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	upper := &sourceTrackingStore{ForwardRoots: block.ForwardRoots{StoreOps: volume_controller.NewBucketStore(vol, &bucket.Config{Id: "cloud-cache", Rev: 1})}}
	overlay := block.NewWriteCacheOverlay(ctx, syncer.le, newSyncTestBlockStore(), block_store_writeback.NewMarkingStore(upper, syncer.MarkDirty), nil)
	src := newSyncTestBlockStore()
	root, _, err := src.PutBlock(ctx, []byte("space root"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// The flush collects first: only the copy's stage keeps the root.
	var keptRoot bool
	flush := func(ctx context.Context) error {
		if _, err := vol.Collect(ctx); err != nil {
			return err
		}
		found, err := vol.GetBlockExists(ctx, root)
		keptRoot = found
		return err
	}
	destination := NewTestProviderAccount(t, server.URL)
	dst := &BlockStore{ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("held-space", overlay)}, forceSync: flush}
	destination.bstores = keyed.NewKeyedRefCount(func(id string) (keyed.Routine, *bstoreTracker) {
		return nil, &bstoreTracker{a: destination, id: id, bstoreCtr: ccontainer.NewCContainer(dst), errCh: make(chan error, 1)}
	})

	// Copy the root: it lands held, survives the flush and posts the checkpoint.
	err = destination.copyMigrationSpace(ctx, client, "held-space", src, []*block.BlockRef{root}, &sobject.SOCheckpoint{Inner: []byte("state")})
	if err != nil {
		t.Fatalf("copy into a freeing cache bucket: %v", err)
	}
	if !keptRoot {
		t.Fatal("collection during the flush freed the copied root")
	}
	if checkpoints.Load() != 1 {
		t.Fatalf("checkpoints = %d; want one", checkpoints.Load())
	}
}
