package packcopy_world

import (
	"bytes"
	"context"
	"crypto/rand"
	"maps"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// hiddenRefs serves a store's blocks with their refs unknown, as a store that
// never recorded them does.
type hiddenRefs struct {
	store block.StoreOps
}

// GetStoredBlock returns the block's bytes alone.
func (h hiddenRefs) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	data, found, err := h.store.GetBlock(ctx, ref)
	if err != nil || !found {
		return nil, err
	}
	return &block.StoredBlock{Data: data}, nil
}

// holes collects the copy's holes.
type holes struct {
	mtx     sync.Mutex
	reasons map[string]string
}

// add records one hole.
func (h *holes) add(ref *block.BlockRef, reason string) error {
	h.mtx.Lock()
	h.reasons[ref.MarshalString()] = reason
	h.mtx.Unlock()
	return nil
}

// TestTyperRecoversWorldRefs checks that a copy of an encrypted World whose
// store knows no block's refs reaches every block of the typed objects'
// roots, and leaves only the untyped objects' roots as holes.
func TestTyperRecoversWorldRefs(t *testing.T) {
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()

	// Encrypt every block, so only a typed decode reads one.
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

	// Write objects with chunked blob roots, typed and untyped, and link them.
	const typed, untyped = 24, 4
	written := make(map[string][]byte, typed)
	ws := world.NewEngineWorldState(engine, true)
	for i := range typed + untyped {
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
		typeID := "test/blob"
		if i < typed {
			written[objKey] = data
		}
		if i >= typed {
			typeID = "test/other"
		}
		if err := world_types.SetObjectType(ctx, ws, objKey, typeID); err != nil {
			t.Fatal(err)
		}
		if i != 0 {
			if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys("obj-0", "<link>", objKey, "")); err != nil {
				t.Fatal(err)
			}
		}
	}
	head := engine.GetRootRef()
	head.TransformConf = transform
	if err := engine.Close(); err != nil {
		t.Fatal(err)
	}

	// Copy with the store's refs hidden, typed by the World.
	typer, err := New(ctx, le, tb.Volume, []*bucket.ObjectRef{head}, RootTypes{"test/blob": blob.NewBlobBlock})
	if err != nil {
		t.Fatal(err)
	}
	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	h := &holes{reasons: make(map[string]string)}
	result, err := packcopy.Copy(ctx, &packcopy.Options{
		Roots:   []*block.BlockRef{head.GetRootRef()},
		Target:  target,
		Sources: []packcopy.Source{hiddenRefs{store: tb.Volume}},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes:   h.add,
		Typer:   typer,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Only the untyped objects' roots are holes. Every other block is
	// copied.
	t.Logf("result %+v untyped %v", *result, typer.Untyped())
	if len(h.reasons) != untyped {
		t.Fatalf("holes %v, want the %d untyped roots", h.reasons, untyped)
	}
	for k, reason := range h.reasons {
		if reason != packcopy.ReasonRefsUnknown {
			t.Fatalf("hole %s is %q, want %q", k, reason, packcopy.ReasonRefsUnknown)
		}
	}
	if typer.Untyped()["object without a listed type"] < untyped {
		t.Fatalf("untyped %v, want at least %d unlisted roots", typer.Untyped(), untyped)
	}

	// The copy alone opens the World and reads back every typed object's blob.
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
			if err != nil {
				return err
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("object %s read back %d bytes that differ", objKey, len(got))
			}
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatalf("read object %s from the copy: %v", objKey, err)
		}
	}
}

// countingBatchSource wraps a block store to count single-block reads,
// batch calls, and total distinct/repeat block fetches.
type countingBatchSource struct {
	// store backs the block reads.
	store block.StoreOps
	// singleCalls counts single-block GetStoredBlock calls.
	singleCalls atomic.Int64
	// batchCalls counts GetStoredBlockBatch calls.
	batchCalls atomic.Int64
	// mtx guards fetches.
	mtx sync.Mutex
	// fetches counts how many times each ref was read from store.
	fetches map[string]int
}

// GetStoredBlock reads one block and counts the call.
func (c *countingBatchSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	c.singleCalls.Add(1)
	c.noteFetch(ref)
	return c.store.GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch reads a batch of blocks and counts the batch call.
func (c *countingBatchSource) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	c.batchCalls.Add(1)
	for _, ref := range refs {
		c.noteFetch(ref)
	}
	return block.GetStoredBlockBatch(ctx, c.store, refs, fn)
}

// noteFetch records one fetch of ref.
func (c *countingBatchSource) noteFetch(ref *block.BlockRef) {
	c.mtx.Lock()
	c.fetches[ref.MarshalString()]++
	c.mtx.Unlock()
}

// repeatFetches returns the number of redundant reads beyond the first per ref.
func (c *countingBatchSource) repeatFetches() int {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	repeats := 0
	for _, n := range c.fetches {
		if n > 1 {
			repeats += n - 1
		}
	}
	return repeats
}

// TestTyperBatchesGraphReads checks that New resolves object types via batched
// KV lookups on both Cayley KV and NodeGraph Worlds, filters deleted type
// edges, skips absent root types without per-type scans, and never refetches
// any block through SourceStore.
func TestTyperBatchesGraphReads(t *testing.T) {
	formats := []struct {
		name   string
		format world_block.WorldFormat
	}{
		{name: "cayley_kv", format: world_block.WorldFormat_WORLD_FORMAT_CAYLEY_KV},
		{name: "node_graph", format: world_block.WorldFormat_WORLD_FORMAT_NODE_GRAPH},
	}

	// Build and type a multi-type World in each supported graph format.
	for _, tc := range formats {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			le := logrus.NewEntry(logrus.New())
			tb, err := testbed.NewTestbed(ctx, le)
			if err != nil {
				t.Fatal(err)
			}
			defer tb.Release()

			// Create a World in tc.format with 40 objects across 3 types plus a deleted type edge.
			cursor, _, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cursor.Release()
			if tc.format == world_block.WorldFormat_WORLD_FORMAT_NODE_GRAPH {
				btx, bcs := cursor.BuildTransaction(nil)
				bcs.SetBlock(world_block.NewWorld(tc.format, false), true)
				rootRef, _, err := btx.Write(ctx, true)
				if err != nil {
					t.Fatal(err)
				}
				cursor.SetRootRef(rootRef)
			}
			engine, err := world_block.NewEngine(ctx, le, cursor, nil, nil, false)
			if err != nil {
				t.Fatal(err)
			}
			ws := world.NewEngineWorldState(engine, true)
			want := make(map[string]string)
			presentTypes := []string{"test/alpha", "test/beta", "test/gamma"}
			for i := range 40 {
				objKey := "item-" + strconv.Itoa(i)
				obj, _, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
					_, err := blob.BuildBlobWithBytes(ctx, []byte("payload-"+strconv.Itoa(i)), bcs)
					return err
				})
				world.ReleaseObjectState(obj)
				if err != nil {
					t.Fatal(err)
				}
				typeID := presentTypes[i%len(presentTypes)]
				if err := world_types.SetObjectType(ctx, ws, objKey, typeID); err != nil {
					t.Fatal(err)
				}
				want[objKey] = typeID
			}

			// Retype item-0 so the old type quad becomes deleted in Cayley KV.
			if err := world_types.SetObjectType(ctx, ws, "item-0", "test/gamma"); err != nil {
				t.Fatal(err)
			}
			want["item-0"] = "test/gamma"

			// Delete item-1 so a deleted object is not listed.
			if _, err := ws.DeleteObject(ctx, "item-1"); err != nil {
				t.Fatal(err)
			}
			delete(want, "item-1")
			head := engine.GetRootRef()
			if err := engine.Close(); err != nil {
				t.Fatal(err)
			}

			// Ask for 3 present types plus 50 absent types, like Hyperline's 360 root types.
			roots := RootTypes{
				"test/alpha": blob.NewBlobBlock,
				"test/beta":  blob.NewBlobBlock,
				"test/gamma": blob.NewBlobBlock,
			}
			for i := range 50 {
				roots["test/unused-"+strconv.Itoa(i)] = blob.NewBlobBlock
			}

			// Type the World through SourceStore and verify batching + zero repeats.
			src := &countingBatchSource{store: tb.Volume, fetches: make(map[string]int)}
			typer, err := New(ctx, le, packcopy.NewSourceStore([]packcopy.Source{src}), []*bucket.ObjectRef{head}, roots)
			if err != nil {
				t.Fatal(err)
			}
			if failed := typer.FailedTypes(); len(failed) != 0 {
				t.Fatalf("FailedTypes = %v, want none", failed)
			}
			if len(typer.objects) != len(want) {
				t.Fatalf("listed %d objects, want %d", len(typer.objects), len(want))
			}
			for k, wantType := range want {
				if got := typer.objects[k]; got != wantType {
					t.Fatalf("object %s typed as %q, want %q", k, got, wantType)
				}
			}
			if src.batchCalls.Load() == 0 {
				t.Fatal("expected batched block reads during type listing, got 0 batch calls")
			}
			if repeats := src.repeatFetches(); repeats != 0 {
				t.Fatalf("repeat block fetches = %d, want 0", repeats)
			}
			t.Logf("%s: distinct=%d single=%d batch=%d repeats=%d", tc.name, len(src.fetches), src.singleCalls.Load(), src.batchCalls.Load(), src.repeatFetches())

			// List again with a listing file, which saves the listing.
			heads := []*bucket.ObjectRef{head}
			opts := &Options{ListingPath: filepath.Join(t.TempDir(), "types.bin")}
			if _, err := NewWithOptions(ctx, le, packcopy.NewSourceStore([]packcopy.Source{src}), heads, roots, opts); err != nil {
				t.Fatal(err)
			}

			// A second Typer reads the saved listing and no block.
			saved := &countingBatchSource{store: tb.Volume, fetches: make(map[string]int)}
			loaded, err := NewWithOptions(ctx, le, packcopy.NewSourceStore([]packcopy.Source{saved}), heads, roots, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(loaded.objects, typer.objects) {
				t.Fatalf("loaded listing %v, want %v", loaded.objects, typer.objects)
			}
			if n := saved.singleCalls.Load() + saved.batchCalls.Load(); n != 0 {
				t.Fatalf("loading the listing made %d reads, want 0", n)
			}

			// A type no longer wanted leaves the listing, which saves without it.
			delete(roots, "test/gamma")
			dropped := &countingBatchSource{store: tb.Volume, fetches: make(map[string]int)}
			roots["test/added"] = blob.NewBlobBlock
			fewer, err := NewWithOptions(ctx, le, packcopy.NewSourceStore([]packcopy.Source{dropped}), heads, roots, opts)
			if err != nil {
				t.Fatal(err)
			}
			for key, typeID := range fewer.objects {
				if typeID == "test/gamma" {
					t.Fatalf("object %s kept a type no longer wanted", key)
				}
			}

			// A type the saved listing lacks is listed and joins the others.
			roots["test/gamma"] = blob.NewBlobBlock
			relisted := &countingBatchSource{store: tb.Volume, fetches: make(map[string]int)}
			again, err := NewWithOptions(ctx, le, packcopy.NewSourceStore([]packcopy.Source{relisted}), heads, roots, opts)
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(again.objects, typer.objects) {
				t.Fatalf("completed listing %v, want %v", again.objects, typer.objects)
			}
			if relisted.batchCalls.Load() == 0 {
				t.Fatal("the missing type was not listed")
			}
		})
	}
}

// TestDecodeHeldRefs checks that decoding a block that names another bucket's
// root returns the root as a held-only ref, which no walk follows, and that a
// root in the block's own bucket stays a ref a walk follows.
func TestDecodeHeldRefs(t *testing.T) {
	// Name one root from its own bucket and from another.
	root, err := block.BuildBlockRef([]byte("root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	typer := &Typer{untyped: make(map[string]uint64)}
	typ := &nodeType{ctor: func() block.Block { return &bucket.ObjectRef{} }}
	for _, bucketID := range []string{"", "other"} {
		data, err := (&bucket.ObjectRef{RootRef: root, BucketId: bucketID}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}

		// Decode it and compare the two ref sets.
		dec, ok, err := typer.Decode(t.Context(), typ, nil, data)
		if err != nil || !ok {
			t.Fatalf("decode in bucket %q: ok %v, err %v", bucketID, ok, err)
		}
		edges := dec.IdentityEdges()
		walk, held := 1, 0
		if bucketID != "" {
			walk, held = 0, 1
		}
		if len(edges.Walk) != walk || len(edges.Held) != held {
			t.Fatalf("bucket %q: %d walk and %d held refs, want %d and %d", bucketID, len(edges.Walk), len(edges.Held), walk, held)
		}
	}
}
