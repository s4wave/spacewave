//go:build darwin || linux

package rootwalk_test

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// separateStoredReader wraps a StoredBlockReader in a distinct concrete type
// so sameStore(blocks, stored) returns false and exercises the fallback read.
type separateStoredReader struct {
	// inner supplies stored blocks.
	inner block_gc.StoredBlockReader
	// calls counts GetStoredBlock invocations.
	calls atomic.Uint64
}

// GetStoredBlock forwards to inner while counting calls.
func (s *separateStoredReader) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	s.calls.Add(1)
	return s.inner.GetStoredBlock(ctx, ref)
}

// buildSmallStage2Volume builds a small file-backed s4db Volume with typed
// blobs, untyped multi-block objects (one referencing an absent held-only ref),
// and unverified child lists for fast adversarial Stage 2 tests.
func buildSmallStage2Volume(t *testing.T, dbPath string, bgCacheBytes int) (*s4db.DB, *volume_kvtx.Volume, *bucket.ObjectRef, *block.BlockRef, *block.BlockRef) {
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)

	// Open the s4db file and atomic kvtx Volume.
	db, err := s4db.Open(dbPath, s4db.Options{
		CacheBytes:                   256 << 10,
		BackgroundSnapshotCacheBytes: bgCacheBytes,
	})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	kvKey := store_kvkey.NewDefaultKVKey()
	volInit, err := volume_kvtx.NewVolume(ctx, "test/front-walk", kvKey, db, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewVolume init: %v", err)
	}
	if err := volInit.Close(); err != nil {
		_ = db.Close()
		t.Fatalf("close init vol: %v", err)
	}
	ftx, err := db.NewTransaction(ctx, true)
	if err != nil {
		_ = db.Close()
		t.Fatalf("format tx: %v", err)
	}
	if err := ftx.Set(ctx, kvKey.GetFormatVersionKey(), store_kvkey.MarshalFormatVersion(store_kvkey.FormatHeld)); err != nil {
		ftx.Discard()
		_ = db.Close()
		t.Fatalf("stamp format 13: %v", err)
	}
	if err := ftx.Commit(ctx); err != nil {
		_ = db.Close()
		t.Fatalf("commit format 13: %v", err)
	}
	vol, err := volume_kvtx.NewVolume(ctx, "test/front-walk", kvKey, db, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewVolume: %v", err)
	}

	// Build a World containing typed blobs and untyped blocks with held edges.
	factories := transform_all.BuildFactorySet()
	bucketID := "space-adv"
	cur := bucket_lookup.NewCursor(ctx, nil, le, factories, vol, nil, &bucket.ObjectRef{BucketId: bucketID}, &bucket.BucketOpArgs{BucketId: bucketID}, nil)
	btx, bcs := cur.BuildTransaction(nil)
	bcs.SetBlock(world_block.NewWorld(world_block.WorldFormat_WORLD_FORMAT_PAGE_TREE, false), true)
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatalf("write world root: %v", err)
	}
	cur.SetRootRef(rootRef)
	engine, err := world_block.NewEngine(ctx, le, cur, nil, nil, false)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	ws := world.NewEngineWorldState(engine, true)

	// Add typed blob objects.
	for i := range 12 {
		key := "typed/" + strconv.Itoa(i)
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, []byte("typed-payload-"+strconv.Itoa(i)), bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("create typed %d: %v", i, err)
		}
		if err := world_types.SetObjectType(ctx, ws, key, benchTypedBlobType); err != nil {
			t.Fatalf("set typed type: %v", err)
		}
	}

	// Add untyped objects with one present child, one absent held-only child,
	// and unverified child lists.
	absentRef, err := block.BuildBlockRef([]byte("absent-held-child"), nil)
	if err != nil {
		t.Fatalf("build absentRef: %v", err)
	}
	var firstUntypedLeaf *block.BlockRef
	var firstUntypedRoot *block.BlockRef
	for i := range 8 {
		key := "untyped/" + strconv.Itoa(i)
		leafRef, _, err := vol.PutBlock(ctx, []byte("untyped-leaf-"+strconv.Itoa(i)), &block.PutOpts{RefsKnown: false})
		if err != nil {
			t.Fatalf("put untyped leaf: %v", err)
		}
		if firstUntypedLeaf == nil {
			firstUntypedLeaf = leafRef
		}
		children := []*block.BlockRef{leafRef, absentRef}
		rootBytes, err := (&space_world.HeldRoots{Roots: children}).MarshalVT()
		if err != nil {
			t.Fatalf("marshal untyped root: %v", err)
		}
		uref, _, err := vol.PutBlock(ctx, rootBytes, &block.PutOpts{Refs: children, RefsKnown: false})
		if err != nil {
			t.Fatalf("put untyped root: %v", err)
		}
		if firstUntypedRoot == nil {
			firstUntypedRoot = uref
		}
		obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetRefAtCursor(uref, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("create untyped %d: %v", i, err)
		}
		if err := world_types.SetObjectType(ctx, ws, key, benchUntypedPlugType); err != nil {
			t.Fatalf("set untyped type: %v", err)
		}
	}

	// Capture head, close engine, and register the Space's replay-base root.
	head := engine.GetRootRef().Clone()
	_ = engine.Close()
	cur.Release()
	if err := vol.SetBucketRoots(ctx, bucketID, nil, []block.NamedRoot{{Name: space_world.RootReplayBase, Ref: head.GetRootRef()}}); err != nil {
		t.Fatalf("SetBucketRoots: %v", err)
	}
	return db, vol, head, firstUntypedRoot, firstUntypedLeaf
}

// TestFrontWalkerAdversarialCoversReuseFallbackHeldCancelCorruptReopen checks
// untyped child-list reuse, separate-store fallback, held-edge demotion,
// non-skipping when zero lists are newly verified, cancellation, corruption,
// reopen/cold-start, and equal outputs across background cache budgets.
func TestFrontWalkerAdversarialCoversReuseFallbackHeldCancelCorruptReopen(t *testing.T) {
	// Build a base database and copy it for independent adversarial cases.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	basePath := filepath.Join(t.TempDir(), "base.s4wave")
	db0, vol0, head, untypedRoot, untypedLeaf := buildSmallStage2Volume(t, basePath, -1)
	_ = vol0.Close()
	_ = db0.Close()

	makeSpaces := func(vol *volume_kvtx.Volume, rootBlocks block.StoreOps) []rootwalk.Space {
		return []rootwalk.Space{{
			World: head,
			GetRoot: func(ctx context.Context, name string) (*block.BlockRef, error) {
				return vol.GetBucketRoot(ctx, "space-adv", name)
			},
			RootBlocks: rootBlocks,
			Cursor: &space_world.ReplayCursor{
				Base: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: head}},
				Head: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: head}},
			},
		}}
	}

	// Verify equal final roots, verified lists, held edges, zero duplicate
	// GetStoredBlock calls, and non-skipping on zero-verified second pass
	// across off / 256 KiB / 1 MiB / 4 MiB background snapshot budgets.
	var wantDigest string
	var wantVisits, wantProved uint64
	for _, budget := range []int{-1, 256 << 10, 1 << 20, 4 << 20} {
		runPath := filepath.Join(t.TempDir(), "budget-"+strconv.Itoa(budget)+".s4wave")
		copyFile(t, basePath, runPath)
		db, err := s4db.Open(runPath, s4db.Options{CacheBytes: 256 << 10, BackgroundSnapshotCacheBytes: budget})
		if err != nil {
			t.Fatalf("open budget %d: %v", budget, err)
		}
		vol, err := volume_kvtx.NewVolume(ctx, "test/front-walk", store_kvkey.NewDefaultKVKey(), db, &store_kvtx.Config{}, false, false, nil, nil)
		if err != nil {
			_ = db.Close()
			t.Fatalf("NewVolume budget %d: %v", budget, err)
		}
		cvol := &countingVolume{Volume: vol}
		bgCtx := block.WithBackground(ctx)
		walkFn := rootwalk.OpenFrontWalkerSpaces(le, cvol, cvol, benchLookupType, makeSpaces(vol, cvol))
		var visits, proved uint64
		for {
			rb, err := vol.OpenListRebuild(bgCtx)
			if err != nil {
				t.Fatalf("OpenListRebuild: %v", err)
			}
			proof, err := walkFn(bgCtx, rb, time.Millisecond)
			if err != nil {
				t.Fatalf("walk budget %d: %v", budget, err)
			}
			visits += proof.Read
			proved += proof.Proved
			if proof.Next == nil {
				break
			}
		}
		if dup := cvol.getStoredCalls.Load(); dup != 0 {
			t.Fatalf("budget %d made %d duplicate GetStoredBlock calls, want 0", budget, dup)
		}
		if proved == 0 {
			t.Fatalf("budget %d proved 0 lists on unverified untyped fixture", budget)
		}

		// Verify absent child of untypedRoot was demoted into kindHeld on format 13.
		heldCount := 0
		rtx, err := db.NewTransaction(ctx, false)
		if err != nil {
			t.Fatalf("held check tx: %v", err)
		}
		if err := rtx.ScanPrefix(ctx, []byte{2, 'j'}, func(_, _ []byte) error {
			heldCount++
			return nil
		}); err != nil {
			rtx.Discard()
			t.Fatalf("held scan: %v", err)
		}
		rtx.Discard()
		if heldCount == 0 {
			t.Fatalf("budget %d recorded 0 kindHeld entries for absent untyped refs", budget)
		}
		_ = untypedRoot

		// Confirm equal final roots and verified lists across every budget.
		digest := stateDigest(t, db)
		if wantDigest == "" {
			wantDigest, wantVisits, wantProved = digest, visits, proved
		} else if digest != wantDigest || visits != wantVisits || proved != wantProved {
			t.Fatalf("budget %d mismatch: got (visits=%d proved=%d digest=%s), want (%d %d %s)",
				budget, visits, proved, digest, wantVisits, wantProved, wantDigest)
		}

		// Second pass after reopening (cold start + zero newly verified lists)
		// must still walk every eligible descendant without skipping.
		_ = vol.Close()
		_ = db.Close()
		db2, err := s4db.Open(runPath, s4db.Options{CacheBytes: 256 << 10, BackgroundSnapshotCacheBytes: budget})
		if err != nil {
			t.Fatalf("reopen budget %d: %v", budget, err)
		}
		vol2, err := volume_kvtx.NewVolume(ctx, "test/front-walk", store_kvkey.NewDefaultKVKey(), db2, &store_kvtx.Config{}, false, false, nil, nil)
		if err != nil {
			_ = db2.Close()
			t.Fatalf("reopen NewVolume: %v", err)
		}
		cvol2 := &countingVolume{Volume: vol2}
		walkFn2 := rootwalk.OpenFrontWalkerSpaces(le, cvol2, cvol2, benchLookupType, makeSpaces(vol2, cvol2))
		var p2Visits, p2Proved uint64
		for {
			rb, err := vol2.OpenListRebuild(bgCtx)
			if err != nil {
				t.Fatalf("pass2 OpenListRebuild: %v", err)
			}
			proof, err := walkFn2(bgCtx, rb, 5*time.Second)
			if err != nil {
				t.Fatalf("pass2 walk: %v", err)
			}
			p2Visits += proof.Read
			p2Proved += proof.Proved
			if proof.Next == nil {
				break
			}
		}
		if p2Proved != 0 || p2Visits != wantVisits {
			t.Fatalf("budget %d reopen pass2 got (visits=%d proved=%d), want (visits=%d proved=0)",
				budget, p2Visits, p2Proved, wantVisits)
		}
		_ = vol2.Close()
		_ = db2.Close()
	}

	// Verify fallback to s.stored.GetStoredBlock when s.stored differs from s.blocks.
	sepPath := filepath.Join(t.TempDir(), "separate.s4wave")
	copyFile(t, basePath, sepPath)
	dbSep, err := s4db.Open(sepPath, s4db.Options{CacheBytes: 256 << 10})
	if err != nil {
		t.Fatalf("open separate: %v", err)
	}
	volSep, err := volume_kvtx.NewVolume(ctx, "test/front-walk", store_kvkey.NewDefaultKVKey(), dbSep, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		_ = dbSep.Close()
		t.Fatalf("NewVolume separate: %v", err)
	}
	sepReader := &separateStoredReader{inner: volSep}
	bgCtx := block.WithBackground(ctx)
	walkSep := rootwalk.OpenFrontWalkerSpaces(le, volSep, sepReader, benchLookupType, makeSpaces(volSep, volSep))
	rbSep, err := volSep.OpenListRebuild(bgCtx)
	if err != nil {
		t.Fatalf("separate OpenListRebuild: %v", err)
	}
	if _, err := walkSep(bgCtx, rbSep, 5*time.Second); err != nil {
		t.Fatalf("separate walk: %v", err)
	}
	if sepReader.calls.Load() == 0 {
		t.Fatal("separate stored reader received 0 GetStoredBlock fallback calls, want > 0")
	}
	if got := stateDigest(t, dbSep); got != wantDigest {
		t.Fatalf("separate stored reader digest %s != %s", got, wantDigest)
	}
	_ = volSep.Close()
	_ = dbSep.Close()

	// Verify cancellation returns context.Canceled and releases the slice scope cleanly.
	cancelPath := filepath.Join(t.TempDir(), "cancel.s4wave")
	copyFile(t, basePath, cancelPath)
	dbCan, err := s4db.Open(cancelPath, s4db.Options{CacheBytes: 256 << 10})
	if err != nil {
		t.Fatalf("open cancel: %v", err)
	}
	volCan, err := volume_kvtx.NewVolume(ctx, "test/front-walk", store_kvkey.NewDefaultKVKey(), dbCan, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		_ = dbCan.Close()
		t.Fatalf("NewVolume cancel: %v", err)
	}
	walkCan := rootwalk.OpenFrontWalkerSpaces(le, volCan, volCan, benchLookupType, makeSpaces(volCan, volCan))
	rbCan, err := volCan.OpenListRebuild(bgCtx)
	if err != nil {
		t.Fatalf("cancel OpenListRebuild: %v", err)
	}
	cctx, cancel := context.WithCancel(bgCtx)
	cancel()
	if _, err := walkCan(cctx, rbCan, 5*time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled walk err = %v, want context.Canceled", err)
	}
	_ = volCan.Close()
	_ = dbCan.Close()

	// Verify corrupt stored bytes surface block.ErrBlockCorrupt and release scope.
	corPath := filepath.Join(t.TempDir(), "corrupt.s4wave")
	copyFile(t, basePath, corPath)
	dbCor, err := s4db.Open(corPath, s4db.Options{CacheBytes: 256 << 10})
	if err != nil {
		t.Fatalf("open corrupt: %v", err)
	}
	rm, err := untypedLeaf.MarshalKey()
	if err != nil {
		t.Fatalf("MarshalKey: %v", err)
	}
	wtx, err := dbCor.NewTransaction(ctx, true)
	if err != nil {
		t.Fatalf("corrupt tx: %v", err)
	}
	if err := wtx.Set(ctx, store_kvkey.NewDefaultKVKey().GetBlockKey(rm), []byte("corrupted-leaf-data")); err != nil {
		wtx.Discard()
		t.Fatalf("corrupt Set: %v", err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatalf("corrupt Commit: %v", err)
	}
	volCor, err := volume_kvtx.NewVolume(ctx, "test/front-walk", store_kvkey.NewDefaultKVKey(), dbCor, &store_kvtx.Config{}, false, false, nil, nil)
	if err != nil {
		_ = dbCor.Close()
		t.Fatalf("NewVolume corrupt: %v", err)
	}
	walkCor := rootwalk.OpenFrontWalkerSpaces(le, volCor, volCor, benchLookupType, makeSpaces(volCor, volCor))
	rbCor, err := volCor.OpenListRebuild(bgCtx)
	if err != nil {
		t.Fatalf("corrupt OpenListRebuild: %v", err)
	}
	if _, err := walkCor(bgCtx, rbCor, 5*time.Second); !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("corrupt walk err = %v, want block.ErrBlockCorrupt", err)
	}
	_ = volCor.Close()
	_ = dbCor.Close()
}
