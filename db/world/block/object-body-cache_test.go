//go:build !js

package world_block_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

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

// writeObjectBody commits data as an object's encrypted root block and returns
// its ref.
func writeObjectBody(ctx context.Context, t testing.TB, engine world.Engine, key string, data []byte) *block.BlockRef {
	t.Helper()
	tx, err := engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	ref := stageObjectBody(ctx, t, tx, key, data)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("write of %q: %v", key, err)
	}
	return ref
}

// stageObjectBody writes data as the root block of an object of ws, creating
// the object when it is missing, and returns the block's ref.
func stageObjectBody(ctx context.Context, t testing.TB, ws world.WorldState, key string, data []byte) *block.BlockRef {
	// Open or create the object.
	t.Helper()
	obj, exists, err := ws.GetObject(ctx, key)
	if err == nil && !exists {
		obj, err = ws.CreateObject(ctx, key, &bucket.ObjectRef{})
	}
	if err != nil {
		t.Fatalf("open %q: %v", key, err)
	}
	defer world.ReleaseObjectState(obj)

	// Stage the block through the World's encrypted storage cursor.
	stage, err := ws.StageWorldState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Release()
	sc, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer sc.Release()
	ref, _, err := sc.PutBlock(ctx, data, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Point the object at the block.
	baseRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := obj.SetRootRef(ctx, &bucket.ObjectRef{RootRef: ref}, world.ObjectRootExpectation(baseRef)); err != nil {
		t.Fatal(err)
	}
	return ref
}

// readBodies reads keys as a client does, from a read transaction of its own,
// and returns the bodies with the block reads they cost.
func readBodies(ctx context.Context, t testing.TB, engine world.Engine, keys ...string) ([]*world.ObjectBody, block.ReadCounterSnapshot) {
	t.Helper()
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	readCtx, counter := block.WithReadCounter(ctx)
	bodies, err := world.GetObjectBodiesBatch(readCtx, tx, keys)
	if err != nil {
		t.Fatal(err)
	}
	return bodies, counter.Snapshot()
}

// requireBodies checks that got answers keys in order. A nil body in want means
// a missing object.
func requireBodies(t testing.TB, step string, got []*world.ObjectBody, keys []string, want ...[]byte) {
	t.Helper()
	if len(got) != len(keys) {
		t.Fatalf("%s: %d bodies, want %d", step, len(got), len(keys))
	}
	for i, body := range got {
		if body.ObjectKey != keys[i] || body.Exists != (want[i] != nil) || !bytes.Equal(body.Body, want[i]) {
			t.Fatalf("%s: body %d is %q exists=%v with %d bytes, want %q with %d",
				step, i, body.ObjectKey, body.Exists, len(body.Body), keys[i], len(want[i]))
		}
	}
}

// TestObjectBodyCache checks that a repeated body read costs no block read and
// still answers from the reader's own World: after an update, a delete and a
// create at the same key, inside a write transaction with staged changes, and
// under a page budget. A lost root block is reported and never cached.
func TestObjectBodyCache(t *testing.T) {
	// Store four objects.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cache.s4wave")
	fx := newEncryptedFileWorldFixture(t, path, s4db.Options{CacheBytes: 2 << 20}, nil)
	defer fx.close()
	bodyA, bodyB, bodyC := bytes.Repeat([]byte("A"), 2048), bytes.Repeat([]byte("B"), 2048), bytes.Repeat([]byte("C"), 2048)
	bodyBig := bytes.Repeat([]byte("Z"), 8192)
	writeObjectBody(ctx, t, fx.engine, "obj/a", bodyA)
	refB := writeObjectBody(ctx, t, fx.engine, "obj/b", bodyB)
	writeObjectBody(ctx, t, fx.engine, "obj/c", bodyC)
	writeObjectBody(ctx, t, fx.engine, "obj/big", bodyBig)

	// Read them twice, with a missing key and a repeated one.
	keys := []string{"obj/a", "obj/missing", "obj/b", "obj/a", "obj/c"}
	got, _ := readBodies(ctx, t, fx.engine, keys...)
	requireBodies(t, "first read", got, keys, bodyA, nil, bodyB, bodyA, bodyC)
	got, reads := readBodies(ctx, t, fx.engine, keys...)
	requireBodies(t, "second read", got, keys, bodyA, nil, bodyB, bodyA, bodyC)
	if reads.BlockReadBytes >= 2048 {
		t.Fatalf("second read fetched %d block bytes, want no body", reads.BlockReadBytes)
	}

	// Update an object in a write transaction, which reads its own change.
	wtx, err := fx.engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	staged := bytes.Repeat([]byte("S"), 2048)
	stageObjectBody(ctx, t, wtx, "obj/a", staged)
	keys = []string{"obj/a", "obj/c"}
	got, err = world.GetObjectBodiesBatch(ctx, wtx, keys)
	wtx.Discard()
	if err != nil {
		t.Fatal(err)
	}
	requireBodies(t, "staged read", got, keys, staged, bodyC)
	got, _ = readBodies(ctx, t, fx.engine, keys...)
	requireBodies(t, "read after the discard", got, keys, bodyA, bodyC)

	// Delete two objects and create one again, back at its first revision.
	if err := world.ExecTransaction(ctx, fx.engine, true, func(ctx context.Context, ws world.WorldState) error {
		if _, err := ws.DeleteObject(ctx, "obj/c"); err != nil {
			return err
		}
		_, err := ws.DeleteObject(ctx, "obj/a")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bodyA2 := bytes.Repeat([]byte("R"), 2048)
	writeObjectBody(ctx, t, fx.engine, "obj/a", bodyA2)
	got, _ = readBodies(ctx, t, fx.engine, keys...)
	requireBodies(t, "read after the delete", got, keys, bodyA2, nil)

	// Withhold a body over the page budget, cached or not.
	tx, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		page, consumed, _, err := tx.GetObjectBodiesBatchPage(ctx, []string{"obj/a", "obj/big", "obj/b"}, 3000)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) != 2 || consumed != 2 || !bytes.Equal(page[0].Body, bodyA2) ||
			page[1].Body != nil || page[1].WithheldSize != uint64(len(bodyBig)) {
			t.Fatalf("page of %d bodies, consumed %d", len(page), consumed)
		}
	}
	tx.Discard()

	// Lose a root block, then restore it.
	stored, found, err := fx.blkStore.GetBlock(ctx, refB)
	if err != nil || !found {
		t.Fatalf("stored block: found=%v err=%v", found, err)
	}
	if err := fx.blkStore.RmBlock(ctx, refB); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, _ = readBodies(ctx, t, fx.engine, "obj/b"); !got[0].Exists || got[0].MissingRoot == nil || got[0].Body != nil {
			t.Fatalf("read of a lost block: %+v", got[0])
		}
	}
	if _, _, err := fx.blkStore.PutBlock(ctx, stored, &block.PutOpts{ForceBlockRef: refB}); err != nil {
		t.Fatal(err)
	}
	got, _ = readBodies(ctx, t, fx.engine, "obj/b")
	requireBodies(t, "read of the restored block", got, []string{"obj/b"}, bodyB)
}

// TestObjectBodyCacheScan checks that scanning objects again reads no body
// however many there are: 1 MiB and 10 MiB of bodies, five times what one
// reader's own cache once held.
func TestObjectBodyCacheScan(t *testing.T) {
	const bodySize = 32 << 10
	for _, count := range []int{32, 320} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			// Store the objects, each with a body of its own.
			ctx := t.Context()
			fx := newEncryptedFileWorldFixture(t, filepath.Join(t.TempDir(), "scan.s4wave"), s4db.Options{CacheBytes: 2 << 20}, nil)
			defer fx.close()
			keys := make([]string, count)
			for i := range keys {
				keys[i] = fmt.Sprintf("obj/%04d", i)
				writeObjectBody(ctx, t, fx.engine, keys[i], bytes.Repeat([]byte(keys[i]), bodySize/len(keys[i])))
			}

			// Scan them until the cache holds them, then once more.
			for range 2 {
				readBodies(ctx, t, fx.engine, keys...)
			}
			got, reads := readBodies(ctx, t, fx.engine, keys...)
			for i, body := range got {
				if !bytes.HasPrefix(body.Body, []byte(keys[i])) {
					t.Fatalf("body of %s starts with %q", keys[i], body.Body[:8])
				}
			}
			if reads.BlockReadBytes >= bodySize {
				t.Fatalf("scan of %d cached bodies fetched %d block bytes", count, reads.BlockReadBytes)
			}
		})
	}
}

// TestObjectBodyCorruptBlock checks that a body whose stored bytes changed
// fails its read.
func TestObjectBodyCorruptBlock(t *testing.T) {
	// Store an object and overwrite its block in the database.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "corrupt.s4wave")
	fx := newEncryptedFileWorldFixture(t, path, s4db.Options{CacheBytes: 2 << 20}, nil)
	ref := writeObjectBody(ctx, t, fx.engine, "obj/corrupt", bytes.Repeat([]byte("K"), 2048))
	rm, err := ref.MarshalKey()
	if err != nil {
		t.Fatal(err)
	}
	badTx, err := fx.db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := badTx.Set(ctx, store_kvkey.NewDefaultKVKey().GetBlockKey(rm), bytes.Repeat([]byte{0xde}, 2048)); err != nil {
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

	// Read it from a fresh engine.
	fx = newEncryptedFileWorldFixture(t, path, s4db.Options{CacheBytes: 2 << 20}, rootRef)
	defer fx.close()
	tx, err := fx.engine.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if _, err := world.GetObjectBodiesBatch(ctx, tx, []string{"obj/corrupt"}); !errors.Is(err, block.ErrBlockCorrupt) && !errors.Is(err, s4db.ErrCorrupt) {
		t.Fatalf("read of a corrupt block: %v", err)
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

// TestObjectBodyLookupKeepsDecodedRefs verifies that decoding a body hands its
// refs to a store that served the block without them.
func TestObjectBodyLookupKeepsDecodedRefs(t *testing.T) {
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

	// Open a World cursor backed by keepCountingStore so every body read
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
	bodies, err := world.GetObjectBodiesBatch(ctx, tx, []string{"obj/keep"})
	if err != nil || len(bodies) != 1 || !bytes.Equal(bodies[0].Body, raw) {
		t.Fatalf("raw body: %d bodies, err=%v", len(bodies), err)
	}
}
