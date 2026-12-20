//go:build !js

package world_block_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_store_kvtx "github.com/s4wave/spacewave/db/block/store/kvtx"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// encryptedFileWorldFixture builds a real file-backed s4db + durable KVTxBlock
// + AEAD-encrypted block_transform + world_block.Engine fixture for adversarial
// tests and benchmarks.
type encryptedFileWorldFixture struct {
	path          string
	db            *s4db.DB
	blkStore      *block_store_kvtx.KVTxBlock
	lookup        *bucket_lookup.Cursor
	engine        *world_block.Engine
	transform     *block_transform.Transformer
	transformConf *block_transform.Config
	stepFactories *block_transform.StepFactorySet
}

// newEncryptedFileWorldFixture opens a file-backed encrypted World engine.
func newEncryptedFileWorldFixture(
	t testing.TB,
	path string,
	s4Opts s4db.Options,
	existingRoot *bucket.ObjectRef,
) *encryptedFileWorldFixture {
	t.Helper()
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())

	// Open file-backed s4db and durable KVTxBlock store.
	db, err := s4db.Open(path, s4Opts)
	if err != nil {
		t.Fatal(err)
	}
	blkStore := block_store_kvtx.NewDurableKVTxBlock(
		store_kvkey.NewDefaultKVKey(),
		db,
		hash.HashType_HashType_SHA256,
	)

	// Build a deterministic AEAD transform so stored blocks are real ciphertext.
	sfs := transform_all.BuildFactorySet()
	key := bytes.Repeat([]byte{0x42}, 32)
	cfg, err := block_transform.NewConfig([]config.Config{
		&transform_blockenc.Config{
			BlockEnc: blockenc.BlockEnc_BlockEnc_AES_256_GCM,
			Key:      key,
		},
	})
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: le}, sfs, cfg)
	if err != nil {
		_ = db.Close()
		t.Fatal(err)
	}

	// Build bucket lookup cursor over the durable block store.
	lookup := bucket_lookup.NewCursor(
		ctx,
		nil,
		le,
		sfs,
		blkStore,
		xfrm,
		nil,
		&bucket.BucketOpArgs{VolumeId: "local-vol", BucketId: "local-bkt"},
		cfg,
	)

	// Initialize an empty World root when creating a fresh fixture.
	if existingRoot != nil {
		lookup.SetRootRef(existingRoot.GetRootRef())
	} else {
		btx, bcs := lookup.BuildTransaction(nil)
		root := world_block.NewWorld(world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV, false)
		root.ObjectKeyValue = kvtx_block.NewKeyValueStore(kvtx_block.KVImplType_KV_IMPL_TYPE_IAVL)
		bcs.SetBlock(root, true)
		rootRef, _, err := btx.Write(ctx, true)
		if err != nil {
			lookup.Release()
			_ = db.Close()
			t.Fatal(err)
		}
		lookup.SetRootRef(rootRef)
	}

	// Open the World Engine over the encrypted cursor.
	engine, err := world_block.NewEngine(ctx, le, lookup, world_mock.LookupMockOp, nil, false)
	if err != nil {
		lookup.Release()
		_ = db.Close()
		t.Fatal(err)
	}
	return &encryptedFileWorldFixture{
		path:          path,
		db:            db,
		blkStore:      blkStore,
		lookup:        lookup,
		engine:        engine,
		transform:     xfrm,
		transformConf: cfg,
		stepFactories: sfs,
	}
}

// close releases the World Engine, cursor, and s4db handle.
func (f *encryptedFileWorldFixture) close() {
	if f.engine != nil {
		_ = f.engine.Close()
	}
	if f.lookup != nil {
		f.lookup.Release()
	}
	if f.db != nil {
		_ = f.db.Close()
	}
}

// currentRootRef returns the current committed World root ObjectRef.
func (f *encryptedFileWorldFixture) currentRootRef(ctx context.Context) (*bucket.ObjectRef, error) {
	var ref *bucket.ObjectRef
	err := f.engine.AccessWorldState(ctx, nil, func(c *bucket_lookup.Cursor) error {
		ref = c.GetRef()
		return nil
	})
	return ref, err
}

// writeObjectBody writes raw bytes as an object's encrypted root block and
// returns the committed root ref.
func writeObjectBody(ctx context.Context, t testing.TB, engine world.Engine, key string, data []byte) *block.BlockRef {
	t.Helper()
	var writtenRef *block.BlockRef
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create or open the object.
		obj, exists, err := ws.GetObject(ctx, key)
		if err != nil {
			world.ReleaseObjectState(obj)
			return err
		}
		if !exists {
			world.ReleaseObjectState(obj)
			obj, err = ws.CreateObject(ctx, key, &bucket.ObjectRef{})
			if err != nil {
				world.ReleaseObjectState(obj)
				return err
			}
		}
		defer world.ReleaseObjectState(obj)

		// Stage the body block through the World's encrypted storage cursor.
		stage, err := ws.StageWorldState(ctx)
		if err != nil {
			return err
		}
		defer stage.Release()
		sc, err := stage.BuildStorageCursor(ctx)
		if err != nil {
			return err
		}
		ref, _, err := sc.PutBlock(ctx, data, nil)
		sc.Release()
		if err != nil {
			return err
		}
		baseRef, _, err := obj.GetRootRef(ctx)
		if err != nil {
			return err
		}
		if _, err := obj.SetRootRef(ctx, &bucket.ObjectRef{RootRef: ref}, world.ObjectRootExpectation(baseRef)); err != nil {
			return err
		}
		writtenRef = ref
		return nil
	})
	if err != nil {
		t.Fatalf("writeObjectBody(%q): %v", key, err)
	}
	return writtenRef
}

// unknownGapEngine wraps an Engine and injects Unknown ChangeSets on demand to
// test gap / unavailable-history fallback in ObjectBodyCursor.Watch.
type unknownGapEngine struct {
	world.Engine
	injectUnknown atomic.Bool
}

// WatchIndexedChanges emits an Unknown ChangeSet once injectUnknown is armed.
func (u *unknownGapEngine) WatchIndexedChanges(
	ctx context.Context,
	afterSeqno uint64,
	interest *world.ChangeInterest,
	cb func(uint64, *world.ChangeSet) error,
) error {
	return world.WatchInterestedChanges(ctx, u.Engine, afterSeqno, interest, func(seqno uint64, changes *world.ChangeSet) error {
		if u.injectUnknown.Swap(false) {
			return cb(seqno, world.NewUnknownChangeSet(world.UnknownWatchBehind))
		}
		return cb(seqno, changes)
	})
}

// TestObjectBodyCursorAdversarialContracts verifies Mechanism A against every
// adversarial edge case: full reads, ordered duplicates, deletions, delete +
// recreate (same Rev, new ModSeqno), missing roots, staged writes, page
// budgets, keep callbacks, gaps/Unknown history, reconnects, cancellation, and
// storage corruption.
func TestObjectBodyCursorAdversarialContracts(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "adversarial.s4wave")
	fx := newEncryptedFileWorldFixture(t, path, s4db.Options{CacheBytes: 2 << 20}, nil)
	defer fx.close()

	// Seed 4 objects with 2 KiB bodies (stored as external values in s4db).
	bodyA := bytes.Repeat([]byte("A"), 2048)
	bodyB := bytes.Repeat([]byte("B"), 2048)
	bodyC := bytes.Repeat([]byte("C"), 2048)
	bodyBig := bytes.Repeat([]byte("Z"), 8192)
	writeObjectBody(ctx, t, fx.engine, "obj/a", bodyA)
	refB := writeObjectBody(ctx, t, fx.engine, "obj/b", bodyB)
	writeObjectBody(ctx, t, fx.engine, "obj/c", bodyC)
	writeObjectBody(ctx, t, fx.engine, "obj/big", bodyBig)

	cursor := world.NewObjectBodyCursor(fx.engine, 1<<20)

	// 1. Ordered duplicates & missing key: verify exact order and warm cursor.
	keysDup := []string{"obj/a", "obj/missing", "obj/b", "obj/a", "obj/c"}
	tx1, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	got1, err := cursor.ReadState(ctx, tx1, keysDup)
	tx1.Discard()
	if err != nil {
		t.Fatal(err)
	}
	assertBodiesEqual := func(step string, got []*world.ObjectBody, wantKeys []string, wantData [][]byte, wantExists []bool) {
		t.Helper()
		if len(got) != len(wantKeys) {
			t.Fatalf("%s: len = %d, want %d", step, len(got), len(wantKeys))
		}
		for i := range wantKeys {
			if got[i].ObjectKey != wantKeys[i] || got[i].Exists != wantExists[i] || !bytes.Equal(got[i].Body, wantData[i]) {
				t.Fatalf("%s[%d]: key=%q exists=%v len=%d, want key=%q exists=%v len=%d",
					step, i, got[i].ObjectKey, got[i].Exists, len(got[i].Body), wantKeys[i], wantExists[i], len(wantData[i]))
			}
		}
	}
	assertBodiesEqual("initial", got1, keysDup, [][]byte{bodyA, nil, bodyB, bodyA, bodyC}, []bool{true, false, true, true, true})

	// 2. Conditional read on unchanged objects skips all 2 KiB root block body
	// fetches (only small IAVL object-tree metadata may be read when no shared
	// decoded cache is attached).
	s4Before := fx.db.HandleReadStats()
	tx2, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	readCtx, rc := block.WithReadCounter(ctx)
	got2, err := cursor.ReadState(readCtx, tx2, keysDup)
	tx2.Discard()
	if err != nil {
		t.Fatal(err)
	}
	s4After := fx.db.HandleReadStats()
	assertBodiesEqual("unchanged-cond", got2, keysDup, [][]byte{bodyA, nil, bodyB, bodyA, bodyC}, []bool{true, false, true, true, true})
	if s4After.CheckedValueReads != s4Before.CheckedValueReads {
		t.Fatalf("unchanged conditional read performed %d external value reads, want 0", s4After.CheckedValueReads-s4Before.CheckedValueReads)
	}
	if snap := rc.Snapshot(); snap.BlockReadBytes >= 2048 {
		t.Fatalf("unchanged conditional read fetched %d block bytes, expected < 2048 (no 2 KiB bodies fetched)", snap.BlockReadBytes)
	}

	// 3. Full read ALWAYS fetches bodies even when cursor already holds them.
	txFull, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	fullCtx, rcFull := block.WithReadCounter(ctx)
	gotFull, err := cursor.ReadFull(fullCtx, txFull, []string{"obj/a"})
	txFull.Discard()
	if err != nil || !bytes.Equal(gotFull[0].Body, bodyA) {
		t.Fatalf("ReadFull failed: %v", err)
	}
	if rcFull.Snapshot().BlockReadCount == 0 {
		t.Fatal("ReadFull skipped root block fetch; must always read in full")
	}

	// 4. Staged writes: write tx must NEVER skip and must see uncommitted mutations.
	wtx, err := fx.engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	stagedBody := bytes.Repeat([]byte("S"), 2048)
	stage, err := wtx.StageWorldState(ctx)
	if err != nil {
		wtx.Discard()
		t.Fatal(err)
	}
	sc, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		stage.Release()
		wtx.Discard()
		t.Fatal(err)
	}
	stagedRef, _, err := sc.PutBlock(ctx, stagedBody, nil)
	sc.Release()
	if err != nil {
		stage.Release()
		wtx.Discard()
		t.Fatal(err)
	}
	objA, found, err := wtx.GetObject(ctx, "obj/a")
	if err != nil || !found {
		stage.Release()
		wtx.Discard()
		t.Fatalf("wtx GetObject(obj/a): found=%v err=%v", found, err)
	}
	baseRefA, _, err := objA.GetRootRef(ctx)
	if err != nil {
		world.ReleaseObjectState(objA)
		stage.Release()
		wtx.Discard()
		t.Fatal(err)
	}
	if _, err := objA.SetRootRef(ctx, &bucket.ObjectRef{RootRef: stagedRef}, world.ObjectRootExpectation(baseRefA)); err != nil {
		world.ReleaseObjectState(objA)
		stage.Release()
		wtx.Discard()
		t.Fatal(err)
	}
	world.ReleaseObjectState(objA)
	stage.Release()

	gotStaged, err := cursor.ReadState(ctx, wtx, []string{"obj/a", "obj/c"})
	wtx.Discard()
	if err != nil {
		t.Fatal(err)
	}
	assertBodiesEqual("staged-write", gotStaged, []string{"obj/a", "obj/c"}, [][]byte{stagedBody, bodyC}, []bool{true, true})

	// After discarding wtx, read-only snapshot must still see original bodyA.
	txAfterDiscard, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	gotAfterDiscard, err := cursor.ReadState(ctx, txAfterDiscard, []string{"obj/a"})
	txAfterDiscard.Discard()
	if err != nil || !bytes.Equal(gotAfterDiscard[0].Body, bodyA) {
		t.Fatalf("after staged discard got len=%d err=%v, want original bodyA", len(gotAfterDiscard[0].Body), err)
	}

	// 5. Deletion AND delete + recreate at the same key (same Rev=1, new ModSeqno!).
	if err := world.ExecTransaction(ctx, fx.engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := ws.DeleteObject(ctx, "obj/c")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	txDel, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	gotDel, err := cursor.ReadState(ctx, txDel, []string{"obj/c"})
	txDel.Discard()
	if err != nil || gotDel[0].Exists {
		t.Fatalf("deleted obj/c still exists: %+v err=%v", gotDel[0], err)
	}

	// Recreate obj/a after delete with DIFFERENT body (Rev resets to 1, ModSeqno advances!).
	bodyA2 := bytes.Repeat([]byte("R"), 2048)
	if err := world.ExecTransaction(ctx, fx.engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, err := ws.DeleteObject(ctx, "obj/a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writeObjectBody(ctx, t, fx.engine, "obj/a", bodyA2)
	txRec, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	gotRec, err := cursor.ReadState(ctx, txRec, []string{"obj/a"})
	txRec.Discard()
	if err != nil || !gotRec[0].Exists || !bytes.Equal(gotRec[0].Body, bodyA2) {
		t.Fatalf("delete+recreate served stale body! got=%q err=%v", string(gotRec[0].Body[:min(8, len(gotRec[0].Body))]), err)
	}

	// 6. Page budgets & withheld oversized body must match baseline semantics.
	txPage, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	const tightBudget = 3000
	page, consumed, _, err := cursor.ReadStatePage(ctx, txPage, []string{"obj/a", "obj/big", "obj/b"}, tightBudget)
	txPage.Discard()
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != 2 || consumed != 2 || !bytes.Equal(page[0].Body, bodyA2) || page[1].WithheldSize != uint64(len(bodyBig)) || page[1].Body != nil {
		t.Fatalf("tight page budget mismatch: len=%d consumed=%d withheld=%d", len(page), consumed, page[1].WithheldSize)
	}

	// 7. Missing root: remove refB from durable store, reset cursor, verify MissingRoot
	// is reported and not cached as valid, then restore refB and verify recovery.
	rawCipherB, foundB, err := fx.blkStore.GetBlock(ctx, refB)
	if err != nil || !foundB {
		t.Fatalf("GetBlock(refB): found=%v err=%v", foundB, err)
	}
	if err := fx.blkStore.RmBlock(ctx, refB); err != nil {
		t.Fatal(err)
	}
	cursor.Reset()
	txMiss, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	gotMiss, err := cursor.ReadState(ctx, txMiss, []string{"obj/b"})
	txMiss.Discard()
	if err != nil || !gotMiss[0].Exists || gotMiss[0].MissingRoot == nil {
		t.Fatalf("expected MissingRoot for removed block, got %+v err=%v", gotMiss[0], err)
	}
	// Restore the block and confirm the next ReadState picks it up cleanly.
	if _, _, err := fx.blkStore.PutBlock(ctx, rawCipherB, &block.PutOpts{ForceBlockRef: refB}); err != nil {
		t.Fatal(err)
	}
	txRestored, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	gotRestored, err := cursor.ReadState(ctx, txRestored, []string{"obj/b"})
	txRestored.Discard()
	if err != nil || gotRestored[0].MissingRoot != nil || !bytes.Equal(gotRestored[0].Body, bodyB) {
		t.Fatalf("expected restored bodyB, got %+v err=%v", gotRestored[0], err)
	}

	// 8. WatchChanges incremental sync + Unknown gap fallback + cancellation.
	gapEng := &unknownGapEngine{Engine: fx.engine}
	watchCursor := world.NewObjectBodyCursor(gapEng, 1<<20)
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()

	var updatesMu sync.Mutex
	var updates [][]*world.ObjectBody
	notify := make(chan int, 16)
	watchErrCh := make(chan error, 1)
	watchKeys := []string{"obj/a", "obj/b", "obj/a"}
	go func() {
		watchErrCh <- watchCursor.Watch(watchCtx, watchKeys, func(_ uint64, bodies []*world.ObjectBody) error {
			updatesMu.Lock()
			updates = append(updates, bodies)
			n := len(updates)
			updatesMu.Unlock()
			notify <- n
			return nil
		})
	}()

	waitUpdate := func(want int) []*world.ObjectBody {
		t.Helper()
		for {
			select {
			case n := <-notify:
				if n >= want {
					updatesMu.Lock()
					got := updates[want-1]
					updatesMu.Unlock()
					return got
				}
			case err := <-watchErrCh:
				t.Fatalf("Watch exited unexpectedly while waiting for update %d: %v", want, err)
			case <-time.After(5 * time.Second):
				t.Fatalf("timed out waiting for watch update %d", want)
			}
		}
	}

	// Initial delivery.
	u1 := waitUpdate(1)
	assertBodiesEqual("watch-init", u1, watchKeys, [][]byte{bodyA2, bodyB, bodyA2}, []bool{true, true, true})

	// Update only obj/b -> incremental delta delivery preserves ordered duplicate obj/a.
	bodyB2 := bytes.Repeat([]byte("D"), 2048)
	writeObjectBody(ctx, t, fx.engine, "obj/b", bodyB2)
	u2 := waitUpdate(2)
	assertBodiesEqual("watch-delta", u2, watchKeys, [][]byte{bodyA2, bodyB2, bodyA2}, []bool{true, true, true})

	// Inject Unknown gap on next commit -> forces full snapshot fallback.
	gapEng.injectUnknown.Store(true)
	bodyA3 := bytes.Repeat([]byte("E"), 2048)
	writeObjectBody(ctx, t, fx.engine, "obj/a", bodyA3)
	u3 := waitUpdate(3)
	assertBodiesEqual("watch-unknown-fallback", u3, watchKeys, [][]byte{bodyA3, bodyB2, bodyA3}, []bool{true, true, true})

	// Cancel watchCtx and confirm clean exit with context.Canceled.
	cancelWatch()
	select {
	case err := <-watchErrCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Watch exit err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Watch cancellation")
	}

	// 9. Corrupt stored bytes on disk -> reopen fixture and verify ErrCorrupt / ErrBlockCorrupt.
	refCorrupt := writeObjectBody(ctx, t, fx.engine, "obj/corrupt", bytes.Repeat([]byte("K"), 2048))
	// Corrupt the stored block value in s4db directly by overwriting the key with bad bytes.
	rm, err := refCorrupt.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	blkKey := store_kvkey.NewDefaultKVKey().GetBlockKey(rm)
	badTx, err := fx.db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := badTx.Set(ctx, blkKey, bytes.Repeat([]byte{0xde}, 2048)); err != nil {
		badTx.Discard()
		t.Fatal(err)
	}
	if err := badTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rootRef, err := fx.currentRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fx.close()

	fx2 := newEncryptedFileWorldFixture(t, path, s4db.Options{CacheBytes: 2 << 20}, rootRef)
	defer fx2.close()
	txCorrupt, err := fx2.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = world.NewObjectBodyCursor(fx2.engine, 1<<20).ReadState(ctx, txCorrupt, []string{"obj/corrupt"})
	txCorrupt.Discard()
	if err == nil {
		t.Fatal("expected corruption error for corrupted root block, got nil")
	}
	if !errors.Is(err, block.ErrBlockCorrupt) && !errors.Is(err, s4db.ErrCorrupt) {
		t.Fatalf("unexpected error for corrupted root block: %v", err)
	}
}

// keepCountingStore wraps a block.StoreOps and registers a KeepDecodedRefs
// callback on every found GetBlock so tests can assert keep propagation.
type keepCountingStore struct {
	block.StoreOps
	kept *atomic.Int64
}

// GetBlock reads from the inner store and attaches a KeepDecodedRefs hook.
func (s *keepCountingStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	data, found, err := s.StoreOps.GetBlock(ctx, ref)
	if err == nil && found {
		block.KeepDecodedRefs(ctx, ref, &block.StoredBlock{Data: data, RefsSource: block.RefsUnknown}, func(_ context.Context, _ *block.StoredBlock) {
			s.kept.Add(1)
		})
	}
	return data, found, err
}

// BeginReadOperation wraps the opened read scope so GetBlock keeps firing.
func (s *keepCountingStore) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	scope, release, err := s.StoreOps.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &keepCountingStore{StoreOps: scope, kept: s.kept}, release, nil
}

// TestConditionalLookupPreservesKeepCallback verifies that KeepDecodedRefs
// callbacks are still attached to newly fetched bodies during conditional reads
// and fire when decoded.
func TestConditionalLookupPreservesKeepCallback(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "keep.s4wave")
	fx := newEncryptedFileWorldFixture(t, path, s4db.Options{CacheBytes: 1 << 20}, nil)
	defer fx.close()

	// Write one valid World object holding a block_mock.Example body.
	msg := block_mock.NewExample(fmt.Sprintf("keep-payload-%s", bytes.Repeat([]byte("k"), 1024)))
	raw, err := msg.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	writeObjectBody(ctx, t, fx.engine, "obj/keep", raw)

	// Open a World cursor backed by keepCountingStore so every body fetch
	// registers a KeepDecodedRefs callback.
	keepStore := &keepCountingStore{StoreOps: fx.blkStore, kept: &atomic.Int64{}}
	rootRef, err := fx.currentRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	keepCursor := bucket_lookup.NewCursor(
		ctx,
		nil,
		le,
		fx.stepFactories,
		keepStore,
		fx.transform,
		nil,
		&bucket.BucketOpArgs{VolumeId: "local-vol", BucketId: "local-bkt"},
		fx.transformConf,
	)
	defer keepCursor.Release()
	keepCursor.SetRootRef(rootRef.GetRootRef())
	keepEng, err := world_block.NewEngine(ctx, le, keepCursor, world_mock.LookupMockOp, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = keepEng.Close() }()

	// Read through LookupObjectBodies and verify the keep callback fired.
	tx, err := keepEng.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	decoded, err := world.LookupObjectBodies[block_mock.Example](ctx, tx, []string{"obj/keep"})
	if err != nil || len(decoded) != 1 || !decoded[0].Exists || decoded[0].Body.GetMsg() != msg.GetMsg() {
		t.Fatalf("LookupObjectBodies mismatch: %+v err=%v", decoded, err)
	}
	if keepStore.kept.Load() == 0 {
		t.Fatal("expected KeepDecodedRefs callback to fire during body decode")
	}
	cursor := world.NewObjectBodyCursor(keepEng, 1<<20)
	bodies, err := cursor.ReadState(ctx, tx, []string{"obj/keep"})
	if err != nil || len(bodies) != 1 || !bytes.Equal(bodies[0].Body, raw) {
		t.Fatalf("ReadState mismatch: len=%d err=%v", len(bodies), err)
	}
}
