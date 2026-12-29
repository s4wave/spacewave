package space_backup_restore_test

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_backup_restore "github.com/s4wave/spacewave/core/space/backup/restore"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/crypto"
)

// TestRestoreScalingO1ListObjects measures whole-Space restoration at 100 vs
// 2,000 World objects over one shared OpenReadOnly PackStore and asserts O(1)
// ListObjects calls (identical count at both sizes) with zero writes/deletes.
func TestRestoreScalingO1ListObjects(t *testing.T) {
	type scaleMetrics struct {
		objectCount int
		elapsed     time.Duration
		listCalls   int64
		getCalls    int64
		rangeCalls  int64
	}

	runScale := func(t *testing.T, count int) scaleMetrics {
		// Populate count UnixFS directory objects in batches so fixture setup
		// stays fast while producing count distinct World objects.
		ctx := t.Context()
		fx := newBackupFixture(t)
		ts := timestamppb.New(time.Unix(1700000000, 0))
		const setupBatch = 100
		for start := 0; start < count-1; start += setupBatch {
			end := min(start+setupBatch, count-1)
			wtx, err := fx.engine.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			for i := start; i < end; i++ {
				key := "fs/obj-" + strconv.Itoa(i)
				obj, _, err := world.CreateWorldObject(ctx, wtx, key, func(bcs *block.Cursor) error {
					nroot, _, err := unixfs_world.NewFSRootWithType(unixfs_world.FSType_FSType_FS_NODE, unixfs.NewFSCursorNodeType_Dir(), ts)
					if err != nil {
						return err
					}
					bcs.SetBlock(nroot, true)
					root, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
					if err != nil {
						return err
					}
					if err := root.SetPermissions(0o755); err != nil {
						return err
					}
					fileTree, err := root.Mknod("data.txt", unixfs_block.NodeType_NodeType_FILE, nil, 0o644, ts)
					if err != nil {
						return err
					}
					return fileTree.InitFileWithBytes(ctx, []byte("payload-"+strconv.Itoa(i)))
				})
				world.ReleaseObjectState(obj)
				if err != nil {
					wtx.Discard()
					t.Fatalf("create %s: %v", key, err)
				}
				if err := world_types.SetObjectType(ctx, wtx, key, unixfs_block.FSNodeTypeID); err != nil {
					wtx.Discard()
					t.Fatalf("set type %s: %v", key, err)
				}
			}
			if err := wtx.Commit(ctx); err != nil {
				wtx.Discard()
				t.Fatalf("commit setup batch: %v", err)
			}
		}

		// Back up the whole World into a countingObjectStore.
		objects := newCountingObjectStore()
		pass := &space_backup.Pass{
			Log:               fx.le,
			Snapshot:          fx.snapshot(t),
			Source:            fx.source,
			Local:             kvtx_inmem.NewStore(),
			Destination:       "scale-" + strconv.Itoa(count),
			Prefix:            backupPrefix,
			RootTypes:         optypes.BlockConstructors(ctx),
			ProviderAccountID: "account",
			EntityID:          "entity",
			Recipients:        []crypto.PubKey{fx.pub},
			Open: func(_ context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
				store := block_store_s3.NewPackStore(fx.le, objects, "", backupPrefix, &block_store_s3.PackStoreOptions{
					KeepPacks:  true,
					SoleWriter: true,
					Index:      index,
				})
				return store, objects, store.Close, nil
			},
		}
		out, err := pass.Run(ctx, nil)
		if err != nil || out.Published == nil {
			t.Fatalf("backup %d objects: out=%+v err=%v", count, out, err)
		}

		// Reset counters and measure Mount + RestoreAll over one shared PackStore.
		objects.resetCounts()
		destDir := filepath.Join(t.TempDir(), "restore-"+strconv.Itoa(count))
		start := time.Now()
		mounted, err := space_backup_restore.Mount(ctx, fx.le, objects, "", backupPrefix, "", func(index *space_backup.Index) (*space_backup.Snapshot, error) {
			return space_backup.Unseal(index, []crypto.PrivKey{fx.priv})
		})
		if err != nil {
			t.Fatalf("Mount(%d): %v", count, err)
		}
		defer func() {
			if err := mounted.Close(); err != nil {
				t.Errorf("close mounted: %v", err)
			}
		}()
		res, err := mounted.RestoreAll(ctx, destDir, space_backup_restore.DefaultRestoreOptions())
		if err != nil {
			t.Fatalf("RestoreAll(%d): %v", count, err)
		}
		elapsed := time.Since(start)

		// Verify every object restored and zero writes/deletes occurred.
		if len(res.UnixFS) != count {
			t.Fatalf("restored %d unixfs objects, want %d", len(res.UnixFS), count)
		}
		if objects.putCalls.Load() != 0 || objects.deleteCalls.Load() != 0 {
			t.Fatalf("restore mutated remote store: put=%d delete=%d", objects.putCalls.Load(), objects.deleteCalls.Load())
		}
		return scaleMetrics{
			objectCount: count,
			elapsed:     elapsed,
			listCalls:   objects.listCalls.Load(),
			getCalls:    objects.getCalls.Load(),
			rangeCalls:  objects.rangeCalls.Load(),
		}
	}

	// Measure both 100 and 2,000 objects and assert O(1) ListObjects calls.
	m100 := runScale(t, 100)
	m2000 := runScale(t, 2000)
	t.Logf("scale 100 objects: elapsed=%s listCalls=%d getCalls=%d rangeCalls=%d",
		m100.elapsed.Round(time.Millisecond), m100.listCalls, m100.getCalls, m100.rangeCalls)
	t.Logf("scale 2000 objects: elapsed=%s listCalls=%d getCalls=%d rangeCalls=%d",
		m2000.elapsed.Round(time.Millisecond), m2000.listCalls, m2000.getCalls, m2000.rangeCalls)

	if m100.listCalls > 2 {
		t.Fatalf("expected O(1) (<=2) ListObjects calls for 100 objects, got %d", m100.listCalls)
	}
	if m2000.listCalls != m100.listCalls {
		t.Fatalf("ListObjects calls scaled with object count: 100=%d, 2000=%d (want equal O(1))", m100.listCalls, m2000.listCalls)
	}
}
