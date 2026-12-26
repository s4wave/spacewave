package block_store_writeback

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/packahead"
)

// TestPackedStore writes a rooted tree and loose blocks through a Store that
// diverts new values to a packahead Log: the Log holds the values and the
// Volume holds their child lists and roots without the bytes or any marker.
// Reads come back with their refs through every step of the read chain.
// A block the Volume held before and a cache fill stay in the Volume.
// A write through a stage it opens diverts as every write does.
// With the switch off, writes go to the Volume and mark again while the packed
// blocks still read. After a restart every block still reads.
func TestPackedStore(t *testing.T) {
	ctx := t.Context()
	env := newTestEnv(t)
	dir := t.TempDir()
	log, err := packahead.Open(ctx, dir, packahead.Options{})
	if err != nil {
		t.Fatal(err)
	}
	open := func(divert bool) *Store {
		s, err := NewStoreWithPacks(ctx, NewPackedStore(log, ownedStore{env.vol}, divert), env.vol, env.markers(t), testMarkersID, true)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open(true)

	// Land a two-block tree under a root, and a loose block.
	leaf := []byte("packed leaf")
	leafRef, _ := block.BuildBlockRef(leaf, nil)
	parent := []byte("packed parent")
	parentRef, _ := block.BuildBlockRef(parent, nil)
	err = s.SetRoots(ctx, []*block.PutBatchEntry{
		{Ref: leafRef, Data: leaf, RefsKnown: true},
		{Ref: parentRef, Data: parent, Refs: []*block.BlockRef{leafRef}, RefsKnown: true},
	}, []block.NamedRoot{{Name: "main", Ref: parentRef}})
	if err != nil {
		t.Fatal(err)
	}
	loose, _, err := s.PutBlock(ctx, []byte("packed loose"), leafOpts)
	if err != nil {
		t.Fatal(err)
	}
	packed := []*block.BlockRef{leafRef, parentRef, loose}

	// The Log holds the values. The Volume holds no bytes and no marker, and
	// its root references the tree.
	for _, ref := range packed {
		if !logHas(t, log, packfile.BlockKey(ref.GetHash())) {
			t.Fatalf("block %s not in the Log", ref.MarshalString())
		}
		if _, found, err := env.vol.GetBlock(ctx, ref); err != nil || found {
			t.Fatalf("Volume holds the bytes of %s: %v %v", ref.MarshalString(), found, err)
		}
		if env.isMarked(t, ref) {
			t.Fatalf("diverted block %s has a marker", ref.MarshalString())
		}
	}
	if root, err := s.GetRoot(ctx, "main"); err != nil || !root.EqualsRef(parentRef) {
		t.Fatalf("root = %v, %v", root, err)
	}

	// Every block reads back with its refs, and exists.
	checkRead := func(s *Store, ref *block.BlockRef, data []byte, refs int) {
		t.Helper()
		stored, err := s.GetStoredBlock(ctx, ref)
		if err != nil || stored == nil || !bytes.Equal(stored.Data, data) || len(stored.Refs) != refs || !stored.RefsSource.Recorded() {
			t.Fatalf("read %s: %v, %v", ref.MarshalString(), stored, err)
		}
		if found, err := s.GetBlockExists(ctx, ref); err != nil || !found {
			t.Fatalf("exists %s: %v, %v", ref.MarshalString(), found, err)
		}
	}
	checkRead(s, leafRef, leaf, 0)
	checkRead(s, parentRef, parent, 1)
	checkRead(s, loose, []byte("packed loose"), 0)

	// A write through a stage the PackedStore opens diverts to the Log too.
	stage, release, err := NewPackedStore(log, ownedStore{env.vol}, true).OpenStage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	staged, _, err := stage.PutBlock(ctx, []byte("packed staged"), leafOpts)
	release()
	if err != nil || !logHas(t, log, packfile.BlockKey(staged.GetHash())) {
		t.Fatalf("staged write did not reach the Log: %v", err)
	}

	// A repeated write reports the block stored and appends nothing.
	before := log.GetStats().LocalBytes
	existed, err := s.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: leafRef, Data: leaf, RefsKnown: true}})
	if err != nil || !existed[0] || log.GetStats().LocalBytes != before {
		t.Fatalf("repeated write: existed %v err %v, %d to %d bytes", existed, err, before, log.GetStats().LocalBytes)
	}

	// A block the Volume held before reports stored, and a cache fill stays in
	// the Volume alone.
	old := []byte("volume block")
	oldRef, _ := block.BuildBlockRef(old, nil)
	if _, err := env.vol.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: oldRef, Data: old, RefsKnown: true}}); err != nil {
		t.Fatal(err)
	}
	existed, err = s.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: oldRef, Data: old, RefsKnown: true}})
	if err != nil || !existed[0] {
		t.Fatalf("write of a Volume block: existed %v err %v", existed, err)
	}
	fill, _, err := s.PutBlock(ctx, []byte("filled from the remote"), &block.PutOpts{RefsKnown: true, CacheFill: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := env.vol.GetBlock(ctx, fill); !found || logHas(t, log, packfile.BlockKey(fill.GetHash())) {
		t.Fatalf("cache fill: in Volume %v, in Log %v", found, logHas(t, log, packfile.BlockKey(fill.GetHash())))
	}
	checkRead(s, oldRef, old, 0)

	// With the switch off, a write goes to the Volume and marks, and the
	// packed blocks still read.
	off := open(false)
	plain, _, err := off.PutBlock(ctx, []byte("written with the switch off"), leafOpts)
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := env.vol.GetBlock(ctx, plain); !found || !env.isMarked(t, plain) {
		t.Fatalf("switched-off write: in Volume %v, marked %v", found, env.isMarked(t, plain))
	}
	checkRead(off, parentRef, parent, 1)

	// After a restart of the Volume and the Log, every block reads.
	log.Close()
	env.open(t)
	log, err = packahead.Open(ctx, dir, packahead.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	s = open(true)
	checkRead(s, leafRef, leaf, 0)
	checkRead(s, parentRef, parent, 1)
	checkRead(s, loose, []byte("packed loose"), 0)
	checkRead(s, plain, []byte("written with the switch off"), 0)
}

// leasedOwnedStore exposes the Volume's leased-root methods as block.LeasedRoots.
type leasedOwnedStore struct {
	ownedStore
	stage string
}

// PinRoot pins ref on the underlying Volume.
func (s leasedOwnedStore) PinRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	return s.PinBucketRoot(ctx, ref)
}

// OpenStage opens a Volume stage whose writes land under that stage.
func (s leasedOwnedStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	stage, release, err := s.Volume.OpenStage(ctx)
	if err != nil {
		return nil, nil, err
	}
	return leasedOwnedStore{ownedStore: s.ownedStore, stage: stage}, release, nil
}

// ReleaseRoots releases refs held by this stage.
func (s leasedOwnedStore) ReleaseRoots(ctx context.Context, refs []*block.BlockRef) error {
	if s.stage == "" {
		return nil
	}
	return s.ReleaseStageRoots(ctx, s.stage, refs)
}

// PutBlockBatch writes through the open stage when staged, else owned by the bucket.
func (s leasedOwnedStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	if s.stage != "" {
		return s.PrepareStagedBlockBatch(ctx, s.stage, entries)
	}
	return s.ownedStore.PutBlockBatch(ctx, entries)
}

// _ asserts leasedOwnedStore implements block.LeasedRoots.
var _ block.LeasedRoots = leasedOwnedStore{}

// TestPackedStorePinAndSetRootsFromLog checks that PinRoot and SetRoots
// succeed on blocks held only in the packahead Log without a local Volume
// record, as occurs when upgrading a packahead-diverted store from an earlier
// format before external child lists existed, while still refusing blocks
// absent from both the Log and the Volume.
func TestPackedStorePinAndSetRootsFromLog(t *testing.T) {
	// Open a fresh Volume and packahead Log with two Log-only blocks.
	ctx := t.Context()
	env := newTestEnv(t)
	log, err := packahead.Open(ctx, t.TempDir(), packahead.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()

	// Append two blocks directly to the Log so the Volume has no record of them.
	appendLogOnly := func(data []byte) *block.BlockRef {
		t.Helper()
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		val, err := block.EncodeBlockObject(data, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := log.Append(ctx, []packahead.Block{{Key: packfile.BlockKey(ref.GetHash()), Value: val}}); err != nil {
			t.Fatal(err)
		}
		return ref
	}
	pinRef := appendLogOnly([]byte("log-only pin root"))
	rootRef := appendLogOnly([]byte("log-only named root"))
	plainRef := appendLogOnly([]byte("log-only undiverted root"))
	missingRef, _ := block.BuildBlockRef([]byte("absent everywhere"), nil)

	// Confirm the Volume alone rejects PinRoot for the Log-only block.
	local := leasedOwnedStore{ownedStore: ownedStore{env.vol}}
	if _, err := block.PinRoot(ctx, local, pinRef); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("local PinRoot = %v, want ErrNotFound", err)
	}

	// PinRoot through a diverting PackedStore lands an external record and pins without copying bytes.
	packed := NewPackedStore(log, local, true)
	release, err := packed.PinRoot(ctx, pinRef)
	if err != nil {
		t.Fatalf("PackedStore.PinRoot(log-only): %v", err)
	}
	release()
	if _, found, err := env.vol.GetBlock(ctx, pinRef); err != nil || found {
		t.Fatalf("diverted PinRoot copied bytes to Volume: found=%v err=%v", found, err)
	}

	// SetRoots through a diverting PackedStore lands an external record and moves the root without copying bytes.
	if err := packed.SetRoots(ctx, nil, []block.NamedRoot{{Name: "head", Ref: rootRef}}); err != nil {
		t.Fatalf("PackedStore.SetRoots(log-only): %v", err)
	}
	if got, err := packed.GetRoot(ctx, "head"); err != nil || !got.EqualsRef(rootRef) {
		t.Fatalf("GetRoot(head) = %v, %v", got, err)
	}
	if _, found, err := env.vol.GetBlock(ctx, rootRef); err != nil || found {
		t.Fatalf("diverted SetRoots copied bytes to Volume: found=%v err=%v", found, err)
	}

	// With divert off, SetRoots copies the Log block's bytes into the Volume as it moves the root.
	off := NewPackedStore(log, local, false)
	if err := off.SetRoots(ctx, nil, []block.NamedRoot{{Name: "plain", Ref: plainRef}}); err != nil {
		t.Fatalf("undiverted PackedStore.SetRoots(log-only): %v", err)
	}
	if _, found, err := env.vol.GetBlock(ctx, plainRef); err != nil || !found {
		t.Fatalf("undiverted SetRoots did not store bytes in Volume: found=%v err=%v", found, err)
	}

	// Both PinRoot and SetRoots still fail with ErrNotFound for a block absent from Log and Volume.
	if _, err := packed.PinRoot(ctx, missingRef); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("PackedStore.PinRoot(missing) = %v, want ErrNotFound", err)
	}
	if err := packed.SetRoots(ctx, nil, []block.NamedRoot{{Name: "missing", Ref: missingRef}}); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("PackedStore.SetRoots(missing) = %v, want ErrNotFound", err)
	}
}

// logHas reports whether l holds a value under key.
func logHas(t testing.TB, l *packahead.Log, key []byte) bool {
	t.Helper()
	held, err := l.Has(key)
	if err != nil {
		t.Fatal(err)
	}
	return held
}
