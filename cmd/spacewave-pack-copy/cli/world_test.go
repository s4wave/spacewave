//go:build !js && !wasip1

package packcopy_cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/cli"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/packcopy"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	store_kvtx_sqlite "github.com/s4wave/spacewave/db/store/kvtx/sqlite"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// readLog serves a store's blocks and keeps each block it served.
type readLog struct {
	store  block.StoreOps
	mtx    sync.Mutex
	blocks map[string][]byte
}

// GetStoredBlock returns the block's bytes alone and keeps them.
func (l *readLog) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Read the block from the store.
	data, found, err := l.store.GetBlock(ctx, ref)
	if err != nil || !found {
		return nil, err
	}

	// Keep it by its ref.
	l.mtx.Lock()
	l.blocks[ref.MarshalString()] = data
	l.mtx.Unlock()
	return &block.StoredBlock{Data: data}, nil
}

// TestCommandTypesWorld runs the copy command over an encrypted World whose
// only source, a measure cache, holds every block without its refs, as Step 0
// keeps a leaf. Without the World the head is a refs-unknown hole and nothing
// under it is copied. With the World the copy reaches every block, and the
// copy alone reads back each object's blob.
func TestCommandTypesWorld(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	dir := t.TempDir()
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Encrypt every block, so only a typed decode learns a block's refs.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	transform, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      key,
	}})
	if err != nil {
		t.Fatal(err)
	}
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), transform, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}

	// Write objects whose roots are chunked blobs.
	written := make(map[string][]byte)
	ws := world.NewEngineWorldState(engine, true)
	for i := range 4 {
		objKey := "obj-" + strconv.Itoa(i)
		data := make([]byte, 1<<20)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		obj, _, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, data, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_types.SetObjectType(ctx, ws, objKey, "test/blob"); err != nil {
			t.Fatal(err)
		}
		written[objKey] = data
	}
	head := engine.GetRootRef()
	head.TransformConf = transform
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	rootTypes := packcopy_world.RootTypes{"test/blob": blob.NewBlobBlock}

	// Collect every block the World reaches by copying it, typed, from the
	// testbed's Volume with its refs hidden.
	log := &readLog{store: tb.Volume, blocks: make(map[string][]byte)}
	typer, err := packcopy_world.New(ctx, le, tb.Volume, []*bucket.ObjectRef{head}, rootTypes)
	if err != nil {
		t.Fatal(err)
	}
	_, collectObjects := s3test.New(t)
	collect := block_store_s3.NewPackStore(le, collectObjects, s3test.BucketName, "collect/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer collect.Close()
	if _, err := packcopy.Copy(ctx, &packcopy.Options{
		Roots:   []*block.BlockRef{head.GetRootRef()},
		Target:  collect,
		Sources: []packcopy.Source{log},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes: func(ref *block.BlockRef, reason string) error {
			return errors.Errorf("collect hole %s %s", ref.MarshalString(), reason)
		},
		Typer: typer,
	}); err != nil {
		t.Fatal(err)
	}

	// Write the blocks to a measure cache, each without its refs.
	cachePath := filepath.Join(dir, "measure.db")
	cacheStore, err := store_kvtx_sqlite.Open(ctx, cachePath, "scratch")
	if err != nil {
		t.Fatal(err)
	}
	db := cacheStore.GetDB()
	if _, err := db.ExecContext(ctx, "CREATE TABLE cache (ref TEXT PRIMARY KEY, data BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	for ref, data := range log.blocks {
		obj, err := block.EncodeBlockObject(data, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO cache (ref, data) VALUES (?, ?)", ref, obj); err != nil {
			t.Fatal(err)
		}
	}
	if err := cacheStore.Close(); err != nil {
		t.Fatal(err)
	}

	// Point the command at the cache, an empty source and a bucket.
	sourceIndex := filepath.Join(dir, "source-index.db")
	if err := os.WriteFile(sourceIndex, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s3, objects := s3test.New(t)
	t.Setenv(keyIDEnv, "key")
	t.Setenv(keyEnv, "secret")
	holes := filepath.Join(dir, "holes.txt")
	newArgs := func(scratch string, w *World) *Args {
		return &Args{
			Scratch:      filepath.Join(dir, scratch),
			StoreID:      "hyperline-world",
			SourceIndex:  sourceIndex,
			TargetIndex:  filepath.Join(dir, scratch+"-index.db"),
			Width:        2,
			SourceBucket: s3test.BucketName,
			SourcePrefix: "source/",
			SourceRate:   100,
			MeasureCache: cachePath,
			Bucket:       s3test.BucketName,
			Endpoint:     s3.URL(),
			TargetPrefix: scratch + "/",
			Holes:        holes,
			Store:        "hyperline-world",
			Reads:        4,
			Uploads:      2,
			World:        w,
		}
	}
	heads := func(context.Context) ([]*bucket.ObjectRef, error) { return []*bucket.ObjectRef{head}, nil }

	// Without the World, the head is the only hole and nothing under it is
	// copied.
	bare := newArgs("bare", nil)
	bare.Roots = *cli.NewStringSlice(head.GetRootRef().MarshalString())
	if err := bare.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || !bytes.HasSuffix(list, []byte(" refs-unknown\n")) || bytes.Count(list, []byte("\n")) != 1 {
		t.Fatalf("holes list without the World: %q, %v", list, err)
	}

	// A cache holding only the World's root leaves the blocks below it holes,
	// and a run with every block then completes the same copy.
	starvedPath := filepath.Join(dir, "starved.db")
	starvedStore, err := store_kvtx_sqlite.Open(ctx, starvedPath, "scratch")
	if err != nil {
		t.Fatal(err)
	}
	rootObj, err := block.EncodeBlockObject(log.blocks[head.GetRootRef().MarshalString()], nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{sql: "CREATE TABLE cache (ref TEXT PRIMARY KEY, data BLOB NOT NULL)"},
		{sql: "INSERT INTO cache (ref, data) VALUES (?, ?)", args: []any{head.GetRootRef().MarshalString(), rootObj}},
	} {
		if _, err := starvedStore.GetDB().ExecContext(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := starvedStore.Close(); err != nil {
		t.Fatal(err)
	}
	starved := newArgs("starved", &World{Heads: heads, RootTypes: rootTypes})
	starved.MeasureCache = starvedPath
	starved.OutputAccountStore = filepath.Join(dir, "starved-account.db")
	starved.Finish = true
	starved.AccountSource = newAccountSource(t, dir)
	starved.Volume.table = "kv"
	if err := starved.runCopy(nil); err == nil || !strings.Contains(err.Error(), "--accept-holes") {
		t.Fatalf("finish a copy with holes: %v", err)
	}
	if list, err := os.ReadFile(holes); err != nil || !bytes.Contains(list, []byte(" missing\n")) {
		t.Fatalf("holes list of the starved copy: %q, %v", list, err)
	}

	// Accepting those holes finishes it.
	starved.AcceptHoles = filepath.Join(dir, "accepted.txt")
	if err := os.Rename(holes, starved.AcceptHoles); err != nil {
		t.Fatal(err)
	}
	if err := starved.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	starved.AcceptHoles = ""
	starved.MeasureCache = cachePath
	if err := starved.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("holes list of the fed copy: %q, %v", list, err)
	}

	// With the World but no root types, the World's own tree is copied and
	// each object's root is a hole.
	untyped := newArgs("untyped", &World{Heads: heads})
	if err := untyped.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || bytes.Count(list, []byte(" refs-unknown\n")) != len(written) {
		t.Fatalf("holes list without root types: %q, %v", list, err)
	}

	// With them, the copy has no hole.
	typed := newArgs("typed", &World{Heads: heads, RootTypes: rootTypes})
	if err := typed.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("typed holes list: %q, %v", list, err)
	}

	// The target alone opens the World and reads back every object's blob.
	targetIndex, err := store_kvtx_sqlite.OpenWithPragmas(ctx, typed.TargetIndex, defaultIndexTable, store_kvtx_sqlite.Pragmas{WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	defer targetIndex.Close()
	target := block_store_s3.NewPackStore(le, objects, s3test.BucketName, typed.TargetPrefix, &block_store_s3.PackStoreOptions{
		KeepPacks:  true,
		Index:      kvtx_prefixer.NewPrefixer(targetIndex, block_store_s3.PackIndexPrefix(typed.StoreID)),
		SoleWriter: true,
	})
	defer target.Close()
	snap, err := world_block.OpenSnapshot(ctx, le, packcopy.NewSourceStore([]packcopy.Source{target}), head)
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	tx, err := snap.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for objKey, data := range written {
		obj, found, err := tx.GetObject(ctx, objKey)
		if err != nil || !found {
			t.Fatalf("object %s: found=%t %v", objKey, found, err)
		}
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			got, err := blob.FetchToBytes(ctx, bcs)
			if err == nil && !bytes.Equal(got, data) {
				t.Fatalf("object %s read back %d bytes that differ", objKey, len(got))
			}
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("read object %s from the copy: %v", objKey, err)
		}
	}
}

// TestCommandWriteThroughCacheAndBatchReads checks that copying a World served
// solely from a remote S3 pack store merges nearby extents into fewer HTTP GETs
// than blocks copied, persists every fetched block into the writable measure
// cache, and serves a restarted run with zero remote GETs.
func TestCommandWriteThroughCacheAndBatchReads(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())
	dir := t.TempDir()
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Build an encrypted World with multiple objects so packs hold many blocks.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	transform, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      key,
	}})
	if err != nil {
		t.Fatal(err)
	}
	cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), transform, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	ws := world.NewEngineWorldState(engine, true)
	written := make(map[string][]byte)
	for i := range 12 {
		objKey := "obj-" + strconv.Itoa(i)
		data := make([]byte, 64<<10)
		if _, err := rand.Read(data); err != nil {
			t.Fatal(err)
		}
		obj, _, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
			_, err := blob.BuildBlobWithBytes(ctx, data, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := world_types.SetObjectType(ctx, ws, objKey, "test/blob"); err != nil {
			t.Fatal(err)
		}
		written[objKey] = data
	}
	head := engine.GetRootRef()
	head.TransformConf = transform
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}
	rootTypes := packcopy_world.RootTypes{"test/blob": blob.NewBlobBlock}

	// Copy the World into a remote S3 pack store and build its source index.
	s3Bucket, objects := s3test.New(t)
	var sourceGets atomic.Int64
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/source/packs/") {
			sourceGets.Add(1)
		}
		s3Bucket.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.Close)

	sourceIndexPath := filepath.Join(dir, "source-index.db")
	sourceIndexStore, err := store_kvtx_sqlite.OpenWithPragmas(ctx, sourceIndexPath, defaultIndexTable, store_kvtx_sqlite.Pragmas{WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	srcPackStore := block_store_s3.NewPackStore(le, objects, s3test.BucketName, "source/", &block_store_s3.PackStoreOptions{
		KeepPacks:  true,
		Index:      kvtx_prefixer.NewPrefixer(sourceIndexStore, block_store_s3.PackIndexPrefix("hyperline-world")),
		SoleWriter: true,
	})
	seedTyper, err := packcopy_world.New(ctx, le, tb.Volume, []*bucket.ObjectRef{head}, rootTypes)
	if err != nil {
		t.Fatal(err)
	}
	seedRes, err := packcopy.Copy(ctx, &packcopy.Options{
		Roots:   []*block.BlockRef{head.GetRootRef()},
		Target:  srcPackStore,
		Sources: []packcopy.Source{tb.Volume},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes: func(ref *block.BlockRef, reason string) error {
			return errors.Errorf("seed hole %s %s", ref.MarshalString(), reason)
		},
		Typer: seedTyper,
	})
	if err != nil {
		t.Fatal(err)
	}
	srcPackStore.Close()

	// Leave the source index as one that got its packs from a newer copy: each
	// has its entry and its number, and no block row.
	stripBlockRows(t, kvtx_prefixer.NewPrefixer(sourceIndexStore, block_store_s3.PackIndexPrefix("hyperline-world")))
	if err := sourceIndexStore.Close(); err != nil {
		t.Fatal(err)
	}
	totalBlocks := seedRes.Written

	// Run 1: copy from the remote S3 source with an empty writable measure cache.
	cachePath := filepath.Join(dir, "measure.db")
	t.Setenv(keyIDEnv, "key")
	t.Setenv(keyEnv, "secret")
	heads := func(context.Context) ([]*bucket.ObjectRef, error) { return []*bucket.ObjectRef{head}, nil }
	holes := filepath.Join(dir, "holes.txt")
	newRunArgs := func(name string) *Args {
		return &Args{
			Scratch:      filepath.Join(dir, name+".scratch"),
			StoreID:      "hyperline-world",
			SourceIndex:  sourceIndexPath,
			TargetIndex:  filepath.Join(dir, name+"-target-index.db"),
			Width:        2,
			SourceBucket: s3test.BucketName,
			SourcePrefix: "source/",
			SourceRate:   1000,
			MeasureCache: cachePath,
			Bucket:       s3test.BucketName,
			Endpoint:     proxy.URL,
			TargetPrefix: name + "/",
			Holes:        holes,
			Store:        "hyperline-world",
			Reads:        8,
			Uploads:      2,
			World:        &World{Heads: heads, RootTypes: rootTypes},
		}
	}
	if err := newRunArgs("run1").runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("run1 holes: %q, %v", list, err)
	}
	run1Gets := sourceGets.Load()
	if run1Gets == 0 {
		t.Fatal("run1 made 0 source GETs, expected remote fetches from empty cache")
	}
	if uint64(run1Gets) >= totalBlocks {
		t.Fatalf("run1 made %d source GETs for %d blocks; expected batched range merging", run1Gets, totalBlocks)
	}
	t.Logf("run1: %d blocks fetched in %d merged HTTP range GETs", totalBlocks, run1Gets)

	// Run 2: restart against a fresh target prefix with the same measure.db;
	// every block must be served from the cache with zero remote GETs.
	sourceGets.Store(0)
	if err := newRunArgs("run2").runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("run2 holes: %q, %v", list, err)
	}
	if run2Gets := sourceGets.Load(); run2Gets != 0 {
		t.Fatalf("run2 made %d remote source GETs after cache warm-up, want 0", run2Gets)
	}

	// Fetch the World into a fresh measure cache. A copy after it reads nothing
	// from the source, and neither does a second fetch.
	sourceGets.Store(0)
	fetched := newRunArgs("fetched")
	fetched.MeasureCache = filepath.Join(dir, "measure-fetched.db")
	fetched.OutputAccountStore = filepath.Join(dir, "account.db")
	fetched.Finish = true
	fetched.AccountSource = newAccountSource(t, dir)
	fetched.Volume.table = "kv"
	if err := fetched.runFetch(nil); err != nil {
		t.Fatal(err)
	}
	fetchGets := sourceGets.Load()
	// The World's change log is a list whose links are read one by one, so it
	// may cost a request a revision. The rest must share requests.
	if fetchGets == 0 || uint64(fetchGets) >= totalBlocks/2 {
		t.Fatalf("the fetch made %d source GETs for %d blocks, want fewer than half", fetchGets, totalBlocks)
	}
	if err := fetched.runFetch(nil); err != nil {
		t.Fatal(err)
	}
	if err := fetched.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("holes after the fetch: %q, %v", list, err)
	}
	if gets := sourceGets.Load(); gets != fetchGets {
		t.Fatalf("the copy after the fetch made %d source GETs, want 0", gets-fetchGets)
	}

	// The copy verifies from its own files. A second pass downloads no pack
	// again, and fails once a child list lost its refs.
	verify := func(name string) error {
		check := *fetched
		check.Scratch = filepath.Join(dir, name)
		return check.runVerify(&verifyArgs{packs: filepath.Join(dir, "mirror")})
	}
	if err := verify("verify-good"); err != nil {
		t.Fatal(err)
	}
	if err := verify("verify-good"); err == nil {
		t.Fatal("verify took the scratch file of another pass")
	}
	unset := *fetched
	unset.Roots = *cli.NewStringSlice("")
	if err := unset.runVerify(&verifyArgs{packs: filepath.Join(dir, "mirror")}); err == nil {
		t.Fatal("verify took an empty root")
	}
	unsafe := *fetched
	unsafe.Scratch = filepath.Join(dir, "verify-unsafe")
	unsafe.AcceptHoles = filepath.Join(dir, "unsafe.txt")
	if err := os.WriteFile(unsafe.AcceptHoles, []byte("hyperline-world 00 "+packcopy.FaultList+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unsafe.runVerify(&verifyArgs{packs: filepath.Join(dir, "mirror")}); err == nil || !strings.Contains(err.Error(), "may be accepted") {
		t.Fatalf("verify accepted a wrong child list: %v", err)
	}
	foreign := *fetched
	foreign.Scratch = filepath.Join(dir, "verify-foreign")
	foreign.SourceIndex = foreign.TargetIndex
	if err := foreign.runVerify(&verifyArgs{packs: filepath.Join(dir, "mirror")}); err == nil || !strings.Contains(err.Error(), "own index") {
		t.Fatalf("verify took the copy's own index as the source's: %v", err)
	}
	fresh := *fetched
	fresh.OutputAccountStore = filepath.Join(dir, "fresh-account.db")
	if err := fresh.runCopy(nil); err == nil || !strings.Contains(err.Error(), "holds no child list") {
		t.Fatalf("copy into an account store without the target's lists: %v", err)
	}
	account, err := store_kvtx_sqlite.OpenWithPragmas(ctx, fetched.OutputAccountStore, "kv", store_kvtx_sqlite.Pragmas{WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	err = packcopy.RecordChildLists(ctx, account, []*block.PutBatchEntry{{Ref: head.GetRootRef()}})
	if cerr := account.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := verify("verify-bad"); err == nil || !strings.Contains(err.Error(), "1 faults,") {
		t.Fatalf("verify of a copy whose root lost its child list: %v", err)
	}
	if list, err := os.ReadFile(holes); err != nil || !bytes.HasSuffix(list, []byte(" "+packcopy.FaultList+"\n")) {
		t.Fatalf("faults list: %q, %v", list, err)
	}

	// Run 3: copy with a fresh measure cache and a local replica holding the
	// first half of each source pack, as a copy cut short would. The replica
	// serves the blocks its files hold, the bucket serves the blocks past
	// each cut, and the copy leaves no hole.
	localDir := filepath.Join(dir, "local-packs")
	if err := os.Mkdir(localDir, 0o700); err != nil {
		t.Fatal(err)
	}
	packKeys := s3Bucket.Keys("source/packs/")
	for i, key := range packKeys {
		rc, err := objects.GetObject(ctx, s3test.BucketName, key)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("%016x-%s.pack", i+1, strings.TrimPrefix(key, "source/packs/"))
		if err := os.WriteFile(filepath.Join(localDir, name), data[:len(data)/2], 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sourceGets.Store(0)
	run3 := newRunArgs("run3")
	run3.MeasureCache = filepath.Join(dir, "measure3.db")
	run3.LocalPacks.dir = localDir
	if err := run3.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("run3 holes: %q, %v", list, err)
	}
	run3Gets := sourceGets.Load()
	if run3Gets == 0 {
		t.Fatal("run3 made 0 source GETs, want the blocks past each cut read from the bucket")
	}
	if run3Gets >= run1Gets {
		t.Fatalf("run3 made %d source GETs with half of each pack local, want fewer than run1's %d", run3Gets, run1Gets)
	}
	t.Logf("run3: half of %d packs local, %d source GETs against run1's %d", len(packKeys), run3Gets, run1Gets)

	// Run 4 reads whole copies of the packs under minted ids, as a host's
	// block cache names them, which no index row names: --local-packs would
	// find none of them, and --fill-packs serves every block by hash.
	fillDir := filepath.Join(dir, "fill-packs")
	if err := os.Mkdir(fillDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, key := range packKeys {
		rc, err := objects.GetObject(ctx, s3test.BucketName, key)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("%016x-minted%d.pack", i+1, i)
		if err := os.WriteFile(filepath.Join(fillDir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sourceGets.Store(0)
	run4 := newRunArgs("run4")
	run4.MeasureCache = filepath.Join(dir, "measure4.db")
	run4.FillPacks.dir = fillDir
	if err := run4.runCopy(nil); err != nil {
		t.Fatal(err)
	}
	if list, err := os.ReadFile(holes); err != nil || len(list) != 0 {
		t.Fatalf("run4 holes: %q, %v", list, err)
	}
	if run4Gets := sourceGets.Load(); run4Gets != 0 {
		t.Fatalf("run4 made %d source GETs with every pack in --fill-packs, want 0", run4Gets)
	}

	// The fill-packs command finds every indexed block in the fill packs and
	// reads its sample back. The measure cache holds every block run1 read
	// from the bucket, so few of the index's blocks count as misses.
	measure := newRunArgs("measure")
	fields, err := measure.measureFill(ctx, logrus.NewEntry(logrus.New()), &fillMeasureArgs{fill: fillPacksArgs{dir: fillDir}, verify: 10})
	if err != nil {
		t.Fatal(err)
	}
	if fields["index-rows"].(uint64) == 0 || fields["index-held-frac"] != 1.0 || fields["verify-ok"].(uint64) != uint64(fields["verify-sampled"].(int)) {
		t.Fatalf("fill-packs measured %v", fields)
	}
	if fields["miss-rows"].(uint64) >= fields["index-rows"].(uint64) {
		t.Fatalf("fill-packs left %v of %v rows as misses with a filled measure cache", fields["miss-rows"], fields["index-rows"])
	}
	t.Logf("fill-packs: %v", fields)
}

// stripBlockRows deletes the block rows and the cached tails of a pack index and
// marks its packs as not indexed.
func stripBlockRows(t *testing.T, index kvtx.Store) {
	t.Helper()
	tx, err := index.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for _, prefix := range []string{"h", "t/", "p/"} {
		rows := make(map[string][]byte)
		if err := tx.ScanPrefix(t.Context(), []byte(prefix), func(key, value []byte) error {
			rows[string(key)] = bytes.Clone(value)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if prefix != "t/" && len(rows) == 0 {
			t.Fatalf("the index has no %s rows to strip", prefix)
		}
		for key, value := range rows {
			if prefix != "p/" {
				err = tx.Delete(t.Context(), []byte(key))
			} else {
				value[len(value)-1] = 0
				err = tx.Set(t.Context(), []byte(key), value)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// newAccountSource writes a Volume file that holds a private key.
func newAccountSource(t *testing.T, dir string) string {
	// Create the file.
	t.Helper()
	path := filepath.Join(dir, "source-account.db")
	store, err := store_kvtx_sqlite.OpenWithPragmas(t.Context(), path, "kv", store_kvtx_sqlite.Pragmas{WithoutRowID: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// Write the key.
	tx, err := store.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Set(t.Context(), []byte("h/priv"), []byte("key")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return path
}
