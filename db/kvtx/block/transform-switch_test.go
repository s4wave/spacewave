package kvtx_block_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
	transform_s2 "github.com/s4wave/spacewave/db/block/transform/s2"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	"github.com/s4wave/spacewave/db/util/blockenc"
)

// switchConf returns a transform conf of one compression step and an
// encryption step under a key filled with seed, so a block under one conf
// fails to decode under another.
func switchConf(t testing.TB, compress config.Config, seed byte) *block_transform.Config {
	// Compress, then encrypt with authentication.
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

// switchTree is a key/value tree under a head ref that switches its
// transform conf, with the model of what the tree must hold.
type switchTree struct {
	t     testing.TB
	store *block_mock.RefStore
	// head names the tree's root block and the transform confs it reads under.
	head *bucket.ObjectRef
	// model holds the expected value of every key.
	model map[string][]byte
}

// newSwitchTree writes an empty tree of impl under conf.
func newSwitchTree(t testing.TB, impl kvtx_block.KVImplType, conf *block_transform.Config) *switchTree {
	// Start a head that writes under conf.
	t.Helper()
	s := &switchTree{
		t:     t,
		store: block_mock.NewRefStore(nil),
		head:  &bucket.ObjectRef{TransformConf: conf},
		model: make(map[string][]byte),
	}

	// Store the empty tree as the head's root.
	btx, cursor := block.NewTransaction(s.store, s.transformer(), nil, nil)
	cursor.SetBlock(kvtx_block.NewKeyValueStore(impl), true)
	ref, _, err := btx.Write(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	s.head.RootRef = ref
	return s
}

// transformer builds the transformer of the head's transform confs.
func (s *switchTree) transformer() *block_transform.Transformer {
	// Build the current conf's transformer over the head's conf table.
	s.t.Helper()
	xfrm, err := block_transform.NewTransformerForHead(controller.ConstructOpts{}, transform_all.BuildFactorySet(), s.head)
	if err != nil {
		s.t.Fatal(err)
	}
	return xfrm
}

// switchTo moves the head to conf, keeping the confs its blocks read under.
func (s *switchTree) switchTo(conf *block_transform.Config) {
	// Replace the head ref, which is all a switch writes.
	s.t.Helper()
	head, err := s.head.SwitchTransformConf(conf)
	if err != nil {
		s.t.Fatal(err)
	}
	s.head = head
}

// update applies fn to the tree in one write transaction and stores the new
// root under the head's current conf.
func (s *switchTree) update(fn func(tx kvtx.BlockTx)) {
	// Open a write transaction at the head's root.
	s.t.Helper()
	ctx := context.Background()
	btx, cursor := block.NewTransaction(s.store, s.transformer(), s.head.GetRootRef(), nil)
	tx, err := kvtx_block.BuildKvTransaction(ctx, cursor, true)
	if err != nil {
		s.t.Fatal(err)
	}
	defer tx.Discard()

	// Apply the writes and store the new root, which the current conf wrote.
	fn(tx)
	if err := tx.Commit(ctx); err != nil {
		s.t.Fatal(err)
	}
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		s.t.Fatal(err)
	}
	if ref.GetTransformId() != 0 {
		s.t.Fatalf("written root carries transform id %d", ref.GetTransformId())
	}
	s.head.RootRef = ref
}

// set stores a value derived from gen at each key index in idx.
func (s *switchTree) set(idx []int, gen int) {
	s.t.Helper()
	s.update(func(tx kvtx.BlockTx) {
		for _, i := range idx {
			key, value := switchKey(i), switchValue(i, gen)
			if err := tx.Set(context.Background(), key, value); err != nil {
				s.t.Fatal(err)
			}
			s.model[string(key)] = value
		}
	})
}

// del deletes each key index in idx.
func (s *switchTree) del(idx []int) {
	s.t.Helper()
	s.update(func(tx kvtx.BlockTx) {
		for _, i := range idx {
			key := switchKey(i)
			if err := tx.Delete(context.Background(), key); err != nil {
				s.t.Fatal(err)
			}
			delete(s.model, string(key))
		}
	})
}

// check reads every key of the model by lookup and by iteration.
func (s *switchTree) check() {
	// Open a read transaction at the head's root.
	s.t.Helper()
	ctx := context.Background()
	_, cursor := block.NewTransaction(s.store, s.transformer(), s.head.GetRootRef(), nil)
	tx, err := kvtx_block.BuildKvTransaction(ctx, cursor, false)
	if err != nil {
		s.t.Fatal(err)
	}
	defer tx.Discard()

	// Each key of the model reads its value.
	for key, want := range s.model {
		got, found, err := tx.Get(ctx, []byte(key))
		if err != nil || !found || !bytes.Equal(got, want) {
			s.t.Fatalf("get %s: found %t, %d bytes, want %d: %v", key, found, len(got), len(want), err)
		}
	}

	// A scan returns the model's keys and nothing else.
	var count int
	err = tx.ScanPrefix(ctx, nil, func(key, value []byte) error {
		count++
		if want, ok := s.model[string(key)]; !ok || !bytes.Equal(value, want) {
			return fmt.Errorf("scan %s: in model %t, %d bytes", key, ok, len(value))
		}
		return nil
	})
	if err != nil {
		s.t.Fatal(err)
	}
	if count != len(s.model) {
		s.t.Fatalf("scan returned %d keys, want %d", count, len(s.model))
	}
}

// census walks every block the head reaches, decoding each under the conf
// its ref names among those of the block that holds it, and returns the
// number of blocks each conf id wrote. It fails on a block that does not
// decode under that conf and on a stored child list that carries a transform
// id.
func (s *switchTree) census() map[uint32]int {
	// Start at the root, which the head's confs resolve.
	s.t.Helper()
	ctx := context.Background()
	type item struct {
		ref    *block.BlockRef
		holder block.Transformer
	}
	queue := []item{{ref: s.head.GetRootRef(), holder: s.transformer()}}
	seen := map[string]struct{}{s.head.GetRootRef().MarshalString(): {}}
	counts := make(map[uint32]int)

	// Read each block once under its own conf and queue its children.
	for len(queue) != 0 {
		it := queue[0]
		queue = queue[1:]
		xfrm, err := block.ResolveRefTransformer(it.holder, it.ref)
		if err != nil {
			s.t.Fatal(err)
		}
		data, found, err := s.store.GetBlock(ctx, it.ref)
		if err != nil || !found {
			s.t.Fatalf("block %s: found %t: %v", it.ref.MarshalString(), found, err)
		}
		hits, _, err := refscan.Read(xfrm, slices.Clone(data))
		if err != nil {
			s.t.Fatalf("block %s under conf %d: %v", it.ref.MarshalString(), block.TransformID(xfrm), err)
		}
		counts[block.TransformID(xfrm)]++
		listed, _ := s.store.GetRefs(it.ref)
		for _, ref := range listed {
			if ref.GetTransformId() != 0 {
				s.t.Fatalf("stored child list of %s carries transform id %d", it.ref.MarshalString(), ref.GetTransformId())
			}
		}
		for _, hit := range hits {
			if _, ok := seen[hit.Ref.MarshalString()]; ok {
				continue
			}
			seen[hit.Ref.MarshalString()] = struct{}{}
			queue = append(queue, item{ref: hit.Ref, holder: xfrm})
		}
	}
	return counts
}

// switchKey returns the key of index i, in index order.
func switchKey(i int) []byte {
	return fmt.Appendf(nil, "key-%08d", i)
}

// switchValue returns the value generation gen stores at index i. Every
// seventh value is large enough to live in blocks of its own.
func switchValue(i, gen int) []byte {
	size := 40 + i%90
	if i%7 == 0 {
		size = 5000 + i%1000
	}
	unit := fmt.Appendf(nil, "v%d.%d;", gen, i)
	return bytes.Repeat(unit, size/len(unit)+1)[:size]
}

// switchRange returns the indexes from lo up to hi by step.
func switchRange(lo, hi, step int) []int {
	var out []int
	for i := lo; i < hi; i += step {
		out = append(out, i)
	}
	return out
}

// TestTransformSwitchKeepsOldSubtrees checks that a tree whose head switches
// its transform conf twice, to another compression and key and then to a
// third key, reads every block an earlier conf wrote through the transform
// ids on its refs, and writes the pages a change touches under the current
// conf. The writes after each switch insert into and delete from the middle
// of pages an earlier conf wrote, so splits and merges move old entries and
// child refs into new pages, whose subtrees must still read: a decode under
// an earlier conf stamps that conf's id on the refs it returns.
func TestTransformSwitchKeepsOldSubtrees(t *testing.T) {
	for _, impl := range []kvtx_block.KVImplType{
		kvtx_block.KVImplType_KV_IMPL_TYPE_IAVL,
		kvtx_block.KVImplType_KV_IMPL_TYPE_OKRA,
		kvtx_block.KVImplType_KV_IMPL_TYPE_OKRA_INLINE,
		kvtx_block.KVImplType_KV_IMPL_TYPE_OKRA_MULTI_LEVEL,
		kvtx_block.KVImplType_KV_IMPL_TYPE_PAGE_TREE,
	} {
		t.Run(impl.String(), func(t *testing.T) {
			// Fill a tree under gzip and the first key.
			tree := newSwitchTree(t, impl, switchConf(t, &transform_gzip.Config{}, 1))
			tree.set(switchRange(0, 6000, 2), 0)
			tree.check()
			if counts := tree.census(); len(counts) != 1 || counts[0] == 0 {
				t.Fatalf("census before a switch: %v", counts)
			}

			// Switch to s2 and a second key. Nothing is rewritten, the root
			// names the first conf, and every block still reads.
			before := tree.head.GetRootRef()
			tree.switchTo(switchConf(t, &transform_s2.Config{}, 2))
			if !tree.head.GetRootRef().EqualsRef(before) || tree.head.GetRootRef().GetTransformId() != 1 {
				t.Fatalf("switched root %s id %d", tree.head.GetRootRef().MarshalString(), tree.head.GetRootRef().GetTransformId())
			}
			tree.check()
			if counts := tree.census(); len(counts) != 1 || counts[1] == 0 {
				t.Fatalf("census after the first switch: %v", counts)
			}

			// Split old pages with inserts between their keys, merge others
			// with a run of deletes, and replace a few values.
			tree.set(switchRange(1001, 1800, 2), 1)
			tree.del(switchRange(3000, 4200, 2))
			tree.set(switchRange(0, 6000, 500), 1)
			tree.check()
			counts := tree.census()
			if counts[1] == 0 || counts[2] == 0 || len(counts) != 2 {
				t.Fatalf("census after writes under the second conf: %v", counts)
			}

			// Rotate the key again. Blocks of both earlier confs still read.
			tree.switchTo(switchConf(t, &transform_s2.Config{}, 3))
			if id := tree.head.GetTransformConfId(); id != 3 || len(tree.head.GetEarlierTransformConfs()) != 2 {
				t.Fatalf("head after the second switch: id %d, %d earlier confs", id, len(tree.head.GetEarlierTransformConfs()))
			}
			tree.check()

			// Move entries of both earlier confs into pages the third conf
			// writes, by splits and merges across their boundaries.
			tree.set(switchRange(1401, 2600, 2), 2)
			tree.del(switchRange(900, 1500, 1))
			tree.del(switchRange(4200, 5000, 2))
			tree.set(switchRange(3001, 3400, 2), 2)
			tree.check()
			counts = tree.census()
			if counts[1] == 0 || counts[2] == 0 || counts[3] == 0 || len(counts) != 3 {
				t.Fatalf("census after writes under the third conf: %v", counts)
			}

			// Return to the first conf, which takes its id back, and rewrite
			// every key: no block of another conf stays reachable.
			tree.switchTo(switchConf(t, &transform_gzip.Config{}, 1))
			if id := tree.head.GetTransformConfId(); id != 1 {
				t.Fatalf("head back on the first conf has id %d", id)
			}
			tree.check()
			tree.del(switchRange(0, 6000, 1))
			tree.set(switchRange(0, 3000, 1), 3)
			tree.check()
			if counts := tree.census(); len(counts) != 1 || counts[1] == 0 {
				t.Fatalf("census after a full rewrite: %v", counts)
			}
		})
	}
}

// TestTransformSwitchDiffIgnoresTransformID checks that a diff of a tree
// against itself read through a switched head, whose refs carry transform
// ids, finds no changed key without reading below the root, and that a diff
// after a write under the new conf finds exactly the keys written.
func TestTransformSwitchDiffIgnoresTransformID(t *testing.T) {
	for _, impl := range []kvtx_block.KVImplType{
		kvtx_block.KVImplType_KV_IMPL_TYPE_IAVL,
		kvtx_block.KVImplType_KV_IMPL_TYPE_OKRA,
		kvtx_block.KVImplType_KV_IMPL_TYPE_PAGE_TREE,
	} {
		t.Run(impl.String(), func(t *testing.T) {
			// Fill a tree under the first conf and keep a cursor at its root.
			ctx := context.Background()
			tree := newSwitchTree(t, impl, switchConf(t, &transform_gzip.Config{}, 1))
			tree.set(switchRange(0, 2000, 1), 0)
			_, before := block.NewTransaction(tree.store, tree.transformer(), tree.head.GetRootRef(), nil)

			// The same root through the switched head is the same tree.
			tree.switchTo(switchConf(t, &transform_s2.Config{}, 2))
			_, same := block.NewTransaction(tree.store, tree.transformer(), tree.head.GetRootRef(), nil)
			keys, complete, err := kvtx_block.ChangedKeys(ctx, before, same, 1000)
			if err != nil || !complete || len(keys) != 0 {
				t.Fatalf("diff of a tree against itself: %d keys, complete %t: %v", len(keys), complete, err)
			}

			// A write under the new conf changes only its keys.
			changed := []int{3, 700, 1999}
			tree.set(changed, 1)
			_, after := block.NewTransaction(tree.store, tree.transformer(), tree.head.GetRootRef(), nil)
			keys, complete, err = kvtx_block.ChangedKeys(ctx, before, after, 1000)
			if err != nil || !complete || len(keys) != len(changed) {
				t.Fatalf("diff after a write: %d keys, complete %t: %v", len(keys), complete, err)
			}
			for i, idx := range changed {
				if !bytes.Equal(keys[i], switchKey(idx)) {
					t.Fatalf("changed key %d is %s, want %s", i, keys[i], switchKey(idx))
				}
			}
		})
	}
}
