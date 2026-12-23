package packcopy_world

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strconv"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	transform_s2 "github.com/s4wave/spacewave/db/block/transform/s2"
	"github.com/s4wave/spacewave/db/blocktype"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/db/world/refwalk"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

// switchedWorld is a World written under several transform confs in turn,
// with the bytes of every object it holds.
type switchedWorld struct {
	tb *testbed.Testbed
	le *logrus.Entry
	// head is the World's head with its conf table.
	head *bucket.ObjectRef
	// cursor and engine write under the head's current conf.
	cursor *bucket_lookup.Cursor
	engine *world_block.Engine
	ws     world.WorldState
	// objects holds the bytes of each object's blob by key.
	objects map[string][]byte
	// quads counts the graph quads written and not deleted.
	quads int
}

// switchedConf returns a conf that compresses and then encrypts with a key
// filled with seed, so no conf reads a block another wrote.
func switchedConf(t *testing.T, compress config.Config, seed byte) *block_transform.Config {
	t.Helper()
	conf, err := block_transform.NewConfig([]config.Config{compress, &transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      bytes.Repeat([]byte{seed}, 32),
	}})
	if err != nil {
		t.Fatal(err)
	}
	return conf
}

// newSwitchedWorld starts an empty World that writes under conf.
func newSwitchedWorld(t *testing.T, conf *block_transform.Config) *switchedWorld {
	// Start a testbed whose volume holds the World's blocks.
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.WarnLevel)
	le := logrus.NewEntry(log)
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Open an engine on an empty head that carries the conf inline.
	sw := &switchedWorld{tb: tb, le: le, objects: make(map[string][]byte)}
	t.Cleanup(sw.close)
	cursor, head, err := bucket_lookup.BuildEmptyCursor(ctx, tb.Bus, le, tb.StepFactorySet, tb.BucketId, tb.Volume.GetID(), conf, nil)
	if err != nil {
		t.Fatal(err)
	}
	sw.cursor = cursor
	sw.head = head.Clone()
	sw.head.TransformConf = conf
	sw.open(t)
	return sw
}

// open starts an engine on the cursor.
func (sw *switchedWorld) open(t *testing.T) {
	t.Helper()
	engine, err := world_block.NewEngine(t.Context(), sw.le, sw.cursor, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	sw.engine = engine
	sw.ws = world.NewEngineWorldState(engine, true)
}

// close stops the engine and releases its cursor.
func (sw *switchedWorld) close() {
	// Stop the engine before the cursor it reads through.
	if sw.engine != nil {
		_ = sw.engine.Close()
		sw.engine = nil
	}
	if sw.cursor != nil {
		sw.cursor.Release()
		sw.cursor = nil
	}
}

// sync records the engine's root in the head, keeping the head's conf table.
func (sw *switchedWorld) sync() {
	sw.head.RootRef = sw.engine.GetRootRef().GetRootRef().Clone()
}

// switchTo closes the engine, switches the head to conf and reopens the
// World at the switched head.
func (sw *switchedWorld) switchTo(t *testing.T, conf *block_transform.Config) {
	// Switch the head the engine last published.
	t.Helper()
	ctx := t.Context()
	sw.sync()
	sw.close()
	head, err := sw.head.SwitchTransformConf(conf)
	if err != nil {
		t.Fatal(err)
	}
	sw.head = head

	// Reopen the World through the switched head.
	cursor, err := bucket_lookup.BuildCursor(ctx, sw.tb.Bus, sw.le, sw.tb.StepFactorySet, sw.tb.Volume.GetID(), head, nil)
	if err != nil {
		t.Fatal(err)
	}
	sw.cursor = cursor
	sw.open(t)
}

// addObject writes an object typed test/blob whose blob is size bytes.
func (sw *switchedWorld) addObject(t *testing.T, key string, size int) {
	// Derive the bytes from the key, so they compress and differ per object.
	t.Helper()
	ctx := t.Context()
	sum := sha256.Sum256([]byte(key))
	data := bytes.Repeat(sum[:], size/len(sum)+1)[:size]

	// Write the object and its type.
	obj, _, err := world.CreateWorldObject(ctx, sw.ws, key, func(bcs *block.Cursor) error {
		_, err := blob.BuildBlobWithBytes(ctx, data, bcs)
		return err
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, sw.ws, key, "test/blob"); err != nil {
		t.Fatal(err)
	}
	sw.objects[key] = data
}

// switchQuad returns the i-th graph quad between the first objects.
func switchQuad(i, objects int) world.GraphQuad {
	return world.NewGraphQuadWithKeys("obj-"+strconv.Itoa(i%objects), "<link-"+strconv.Itoa(i)+">", "obj-"+strconv.Itoa((i+1)%objects), "")
}

// addQuads writes the graph quads numbered from lo up to hi.
func (sw *switchedWorld) addQuads(t *testing.T, lo, hi, objects int) {
	t.Helper()
	for i := lo; i < hi; i++ {
		if err := sw.ws.SetGraphQuad(t.Context(), switchQuad(i, objects)); err != nil {
			t.Fatal(err)
		}
		sw.quads++
	}
}

// delQuads deletes the graph quads numbered from lo up to hi.
func (sw *switchedWorld) delQuads(t *testing.T, lo, hi, objects int) {
	t.Helper()
	for i := lo; i < hi; i++ {
		if err := sw.ws.DeleteGraphQuad(t.Context(), switchQuad(i, objects)); err != nil {
			t.Fatal(err)
		}
		sw.quads--
	}
}

// check opens the head on store alone and reads every quad and every
// object's bytes, returning the first failure.
func (sw *switchedWorld) check(ctx context.Context, store block.StoreOps) error {
	// Open the head on the store.
	snap, err := world_block.OpenSnapshot(ctx, sw.le, store, sw.head)
	if err != nil {
		return err
	}
	defer snap.Close()
	tx, err := snap.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	defer tx.Discard()

	// Read the whole graph tree.
	quads, err := tx.LookupGraphQuads(ctx, world.NewGraphQuad("", "", "", ""), 0)
	if err != nil {
		return err
	}
	if len(quads) < sw.quads {
		return errSwitched("read " + strconv.Itoa(len(quads)) + " quads, want " + strconv.Itoa(sw.quads))
	}

	// Read every object's blob and compare its bytes.
	for key, want := range sw.objects {
		obj, found, err := tx.GetObject(ctx, key)
		if err != nil {
			world.ReleaseObjectState(obj)
			return err
		}
		if !found {
			return errSwitched("object " + key + " not found")
		}
		var got []byte
		_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
			var err error
			got, err = blob.FetchToBytes(ctx, bcs)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return errSwitched("object " + key + ": " + err.Error())
		}
		if !bytes.Equal(got, want) {
			return errSwitched("object " + key + " read other bytes")
		}
	}
	return nil
}

// errSwitched is a failed read of a switched World.
type errSwitched string

// Error returns the failure.
func (e errSwitched) Error() string { return string(e) }

// switchedKeep copies each block a walk keeps into a store, and counts the
// kept child refs that carry a transform id.
type switchedKeep struct {
	dst block.StoreOps
	// mtx guards marked.
	mtx sync.Mutex
	// marked counts the child refs kept with a transform id.
	marked int
}

// StoreDecodedRefs puts the block under its ref with its child list.
func (k *switchedKeep) StoreDecodedRefs(ctx context.Context, ref *block.BlockRef, data []byte, edges block.Edges) error {
	// Count the child refs that are not identities.
	k.mtx.Lock()
	for _, child := range edges.Walk {
		if child.GetTransformId() != 0 {
			k.marked++
		}
	}
	k.mtx.Unlock()

	// Store the block as the source holds it.
	_, err := k.dst.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: block.IdentityRef(ref), Data: data, Refs: block.IdentityRefs(edges.Walk), HeldRefs: edges.Held, RefsKnown: true}})
	return err
}

// buildSwitchedWorld writes a World under three confs in turn: objects and a
// graph tree of several pages under the first, then under each later conf new
// objects, new quads and deletes that split and merge the pages the earlier
// confs wrote. It ends with blocks of all three confs under one head.
func buildSwitchedWorld(t *testing.T) *switchedWorld {
	// Write the first objects and quads under gzip and the first key.
	const objects = 8
	sw := newSwitchedWorld(t, switchedConf(t, &transform_gzip.Config{}, 1))
	for i := range objects {
		sw.addObject(t, "obj-"+strconv.Itoa(i), 96<<10)
	}
	sw.addQuads(t, 0, 1200, objects)

	// Switch to s2 and a second key, then split and merge the old pages.
	sw.switchTo(t, switchedConf(t, &transform_s2.Config{}, 2))
	if err := sw.check(t.Context(), sw.tb.Volume); err != nil {
		t.Fatalf("after the first switch, before a write: %v", err)
	}
	sw.addObject(t, "second-0", 96<<10)
	sw.addQuads(t, 1200, 1500, objects)
	sw.delQuads(t, 100, 400, objects)

	// Rotate the key again, and write a little more.
	sw.switchTo(t, switchedConf(t, &transform_s2.Config{}, 3))
	sw.addObject(t, "third-0", 96<<10)
	sw.addQuads(t, 1500, 1600, objects)
	sw.delQuads(t, 700, 800, objects)
	sw.sync()

	// The head lists both earlier confs, and the source reads whole.
	if sw.head.GetTransformConfId() != 3 || len(sw.head.GetEarlierTransformConfs()) != 2 {
		t.Fatalf("head conf id %d with %d earlier confs, want 3 and 2", sw.head.GetTransformConfId(), len(sw.head.GetEarlierTransformConfs()))
	}
	if err := sw.check(t.Context(), sw.tb.Volume); err != nil {
		t.Fatalf("source World: %v", err)
	}
	return sw
}

// TestSwitchedWorldWalkers carries a World that holds blocks of three
// transform confs to fresh stores with each walker, and reads every quad and
// object from each target alone. A walker that decoded a marked ref's block
// under the head's current conf would stop at the first old page.
func TestSwitchedWorldWalkers(t *testing.T) {
	// Build the World, and confirm an unmarked head cannot read it.
	ctx := t.Context()
	sw := buildSwitchedWorld(t)
	blobType := blocktype.New[blob.Blob]("test/blob")
	plain := &switchedWorld{le: sw.le, objects: sw.objects, quads: sw.quads, head: &bucket.ObjectRef{
		RootRef:       block.IdentityRef(sw.head.GetRootRef()),
		BucketId:      sw.head.GetBucketId(),
		TransformConf: sw.head.GetTransformConf(),
	}}
	if err := plain.check(ctx, sw.tb.Volume); err == nil {
		t.Fatal("a head without the earlier confs read the whole World")
	}

	// The typed walk reads every block with its refs hidden and keeps each.
	t.Run("packcopy walk", func(t *testing.T) {
		src := &walkHiddenRefs{store: sw.tb.Volume, reads: map[walkKey]int{}}
		keep := &switchedKeep{dst: block_mock.NewMockStore(0)}
		w, err := NewWalk(sw.le, WalkConfig{
			Source:      src,
			Store:       sw.tb.Volume,
			RootTypes:   RootTypes{"test/blob": blob.NewBlobBlock},
			Concurrency: 8,
			Keep:        keep,
		}, walkPinOf(sw.head, 1))
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Run(ctx); err != nil {
			t.Fatal(err)
		}
		st := w.Snapshot()
		if st.GetMissing()+st.GetErrors()+st.GetUntyped()+st.GetUndecodable() != 0 {
			t.Fatalf("walk holes %v", st.GetFirstHoles())
		}
		if keep.marked != 0 {
			t.Fatalf("walk kept %d child refs with a transform id", keep.marked)
		}
		if err := sw.check(ctx, keep.dst); err != nil {
			t.Fatalf("target of the walk: %v", err)
		}
	})

	// Types saved by one typer and loaded by another decode every block to
	// the same refs, whichever conf wrote it.
	t.Run("saved types", func(t *testing.T) {
		// Build both typers.
		heads := []*bucket.ObjectRef{sw.head}
		saver, err := New(ctx, sw.le, sw.tb.Volume, heads, RootTypes{"test/blob": blob.NewBlobBlock})
		if err != nil {
			t.Fatal(err)
		}
		loader, err := New(ctx, sw.le, sw.tb.Volume, heads, RootTypes{"test/blob": blob.NewBlobBlock})
		if err != nil {
			t.Fatal(err)
		}

		// Walk with the types of the first, decoding with those of the second.
		queue := []packcopy.TypedRef{{Ref: sw.head.GetRootRef(), Type: saver.RootType(sw.head.GetRootRef())}}
		seen := make(map[string]struct{})
		ids := make(map[uint32]int)
		for len(queue) != 0 {
			// Save and load the block's type.
			n := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			key := block.IdentityRef(n.Ref).MarshalString()
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			data, err := saver.SaveType(n.Type)
			if err != nil {
				t.Fatal(err)
			}
			typ, ok, err := loader.LoadType(data)
			if err != nil || !ok {
				t.Fatalf("load type of %s: %v, %v", key, ok, err)
			}
			saved := &SavedType{}
			if err := saved.UnmarshalVT(data); err != nil {
				t.Fatal(err)
			}
			ids[saved.GetTransformId()]++

			// Decode the block both ways.
			bytes, found, err := sw.tb.Volume.GetBlock(ctx, block.IdentityRef(n.Ref))
			if err != nil || !found {
				t.Fatalf("read %s: %v, %v", key, found, err)
			}
			want, wok, err := saver.Decode(ctx, n.Type, n.Ref, bytes)
			if err != nil || !wok {
				t.Fatalf("decode %s: %v, %v", key, wok, err)
			}
			got, gok, err := loader.Decode(ctx, typ, n.Ref, bytes)
			if err != nil || !gok || len(got.Refs) != len(want.Refs) {
				t.Fatalf("decode %s by its loaded type: %d refs, %v, %v; want %d", key, len(got.Refs), gok, err, len(want.Refs))
			}
			for i := range want.Refs {
				if !got.Refs[i].Ref.EqualVT(want.Refs[i].Ref) {
					t.Fatalf("ref %d of %s differs", i, key)
				}
			}
			queue = append(queue, want.Refs...)
		}
		if ids[1] == 0 || ids[2] == 0 || ids[3] == 0 {
			t.Fatalf("walked blocks of confs %v, want each of the three", ids)
		}
	})

	// The ref walker reads every block typed, and its bytes fill a store.
	t.Run("refwalk", func(t *testing.T) {
		dst := block_mock.NewMockStore(0)
		w := refwalk.NewWalker(sw.le, sw.tb.Volume, func(context.Context, string) (blocktype.BlockType, error) {
			return blobType, nil
		})
		defer w.Close()
		w.KeepBytes()
		node, err := w.WorldNode(sw.head, sw.head.GetRootRef())
		if err != nil {
			t.Fatal(err)
		}
		var blocks int
		err = w.Walk(ctx, node, func(ctx context.Context, batch []refwalk.Visit) error {
			for _, v := range batch {
				if !v.Found || v.DecodeErr != nil || v.Unsure {
					t.Errorf("block %s: found %v unsure %v: %v", v.Node.Ref.MarshalString(), v.Found, v.Unsure, v.DecodeErr)
					continue
				}
				blocks++
				if _, err := dst.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: block.IdentityRef(v.Node.Ref), Data: v.Data, Refs: block.IdentityRefs(v.Refs), RefsKnown: true}}); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(w.Untyped()); n != 0 {
			t.Fatalf("walker left %d untyped reasons: %v", n, w.Untyped())
		}
		if err := sw.check(ctx, dst); err != nil {
			t.Fatalf("target of the ref walker after %d blocks: %v", blocks, err)
		}
	})

	// The graph copy follows the child lists the writes stored, by identity.
	t.Run("graph copy", func(t *testing.T) {
		dst := block_mock.NewMockStore(0)
		if err := block.CopyGraph(ctx, sw.tb.Volume, dst, sw.head.GetRootRef(), nil); err != nil {
			t.Fatal(err)
		}
		if err := sw.check(ctx, dst); err != nil {
			t.Fatalf("target of the graph copy: %v", err)
		}
	})

	// The object walk decodes the World's own blocks under each ref's conf.
	t.Run("object walk", func(t *testing.T) {
		var mtx sync.Mutex
		var decoded int
		root := bucket_lookup.NewWalkObjectBlocksWithRef(sw.head.GetRootRef(), world_block.NewWorldBlock)
		err := bucket_lookup.WalkObjectBlocks(ctx, root, func(e *bucket_lookup.WalkObjectBlocksEntry) (bool, error) {
			if e.Err != nil {
				return false, e.Err
			}
			if !e.IsSubBlock && !e.Ref.GetEmpty() && !e.Found {
				return false, errSwitched("block " + e.Ref.MarshalString() + " not found")
			}
			if !e.IsSubBlock && e.Blk != nil {
				mtx.Lock()
				decoded++
				mtx.Unlock()
			}
			return true, nil
		}, sw.cursor.GetRawBucket(), sw.cursor.GetTransformer(), 4, true)
		if err != nil {
			t.Fatal(err)
		}
		if decoded < 8 {
			t.Fatalf("object walk decoded %d blocks, want the World's trees", decoded)
		}
	})
}
