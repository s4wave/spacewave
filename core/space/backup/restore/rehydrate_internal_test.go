package space_backup_restore

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	"github.com/s4wave/spacewave/db/block/store/gdrive/gdrivetest"
	block_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// capturingBlockStore wraps a block.StoreOps and records every PutBlock call's
// PutOpts so tests can inspect Refs and HeldRefs separation.
type capturingBlockStore struct {
	// StoreOps is the underlying block store.
	block.StoreOps
	// puts maps each stored block's ref key to the PutOpts passed to PutBlock.
	puts map[block.RefKey]*block.PutOpts
}

// PutBlock delegates to the underlying store and records a clone of opts.
func (c *capturingBlockStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, existed, err := c.StoreOps.PutBlock(ctx, data, opts)
	if err == nil && ref != nil {
		c.puts[ref.Key()] = opts.CloneVT()
	}
	return ref, existed, err
}

// heldEdgesBlock is a minimal test block carrying one walk child ref and one
// cross-bucket held-only ref to verify reencryptBlockDAG keeps them disjoint.
type heldEdgesBlock struct {
	// walkRef is the in-bucket walk edge.
	walkRef *block.BlockRef
	// heldRef is the cross-bucket held-only edge.
	heldRef *block.BlockRef
}

// MarshalVT encodes walkRef and heldRef as newline-separated b58 refs.
func (b *heldEdgesBlock) MarshalVT() ([]byte, error) {
	var w, h string
	if b.walkRef != nil {
		w = b.walkRef.MarshalString()
	}
	if b.heldRef != nil {
		h = b.heldRef.MarshalString()
	}
	return []byte(w + "\n" + h), nil
}

// UnmarshalVT decodes walkRef and heldRef from newline-separated b58 refs.
func (b *heldEdgesBlock) UnmarshalVT(data []byte) error {
	parts := strings.SplitN(string(data), "\n", 2)
	if len(parts) != 2 {
		return errors.New("invalid heldEdgesBlock encoding")
	}
	if parts[0] != "" {
		ref, err := block.UnmarshalBlockRefB58(parts[0])
		if err != nil {
			return err
		}
		b.walkRef = ref
	}
	if parts[1] != "" {
		ref, err := block.UnmarshalBlockRefB58(parts[1])
		if err != nil {
			return err
		}
		b.heldRef = ref
	}
	return nil
}

// ApplyBlockRef updates the walkRef field when id == 1.
func (b *heldEdgesBlock) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	if id == 1 {
		b.walkRef = ptr.Clone()
	}
	return nil
}

// GetBlockRefs returns the single walk edge at field ID 1.
func (b *heldEdgesBlock) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	if b.walkRef == nil {
		return nil, nil
	}
	return map[uint32]*block.BlockRef{1: b.walkRef}, nil
}

// GetBlockRefCtor returns nil so the walk child is treated as a raw leaf block.
func (b *heldEdgesBlock) GetBlockRefCtor(uint32) block.Ctor {
	return nil
}

// GetHeldBlockRefs returns the single held-only edge at field ID 2.
func (b *heldEdgesBlock) GetHeldBlockRefs() (map[uint32]*block.BlockRef, error) {
	if b.heldRef == nil {
		return nil, nil
	}
	return map[uint32]*block.BlockRef{2: b.heldRef}, nil
}

// newTestInmemBlockStore creates a standalone in-memory block.StoreOps.
func newTestInmemBlockStore(t *testing.T) block.StoreOps {
	t.Helper()
	kvk, err := kvkey.NewKVKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return block_inmem.NewInmemBlock(kvk, kvtx_inmem.NewStore(), hash.HashType_HashType_BLAKE3)
}

// newTestGDriveObjectStore creates a fake Google Drive ObjectStore for unit tests.
func newTestGDriveObjectStore(t *testing.T) block_store_s3.ObjectStore {
	t.Helper()
	srv := gdrivetest.New(t)
	client, err := block_store_gdrive.NewClient(block_store_gdrive.Config{
		RootFolderID: srv.RootID(),
		Endpoint:     srv.URL(),
		HTTPClient:   srv.HTTPClient(),
		MinBackoff:   time.Millisecond,
		MaxBackoff:   4 * time.Millisecond,
		MaxAttempts:  3,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// newTestPackStore builds a PackStore backed by objStore.
func newTestPackStore(objStore block_store_s3.ObjectStore, readOnly bool) *block_store_s3.PackStore {
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.WarnLevel)
	return block_store_s3.NewPackStore(le, objStore, "", "pack-test", &block_store_s3.PackStoreOptions{
		KeepPacks:     true,
		SoleWriter:    true,
		Index:         kvtx_inmem.NewStore(),
		ReadOnlyIndex: readOnly,
	})
}

// newTestXChaChaTransformer constructs a single-step XChaCha20-Poly1305 transformer.
func newTestXChaChaTransformer(t *testing.T, key []byte) *block_transform.Transformer {
	t.Helper()
	step, err := transform_blockenc.NewBlockEnc(&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      key,
	})
	if err != nil {
		t.Fatal(err)
	}
	return block_transform.NewTransformerWithSteps([]block_transform.Step{step})
}

// TestCopyUntypedBlockClosureNotFound verifies that copyUntypedBlockClosure
// returns block.ErrNotFound instead of panicking when PackStore.GetStoredBlock
// reports (nil, nil) for a missing block.
func TestCopyUntypedBlockClosureNotFound(t *testing.T) {
	// Open an empty read-only PackStore and construct a valid missing ref.
	ctx := context.Background()
	objStore := newTestGDriveObjectStore(t)
	srcPack := newTestPackStore(objStore, true)
	defer srcPack.Close()
	missingRef, err := block.BuildBlockRef([]byte("not-present"), &block.PutOpts{HashType: hash.HashType_HashType_BLAKE3})
	if err != nil {
		t.Fatal(err)
	}

	// Copy must return block.ErrNotFound cleanly with no nil-pointer dereference.
	dstStore := newTestInmemBlockStore(t)
	err = copyUntypedBlockClosure(ctx, srcPack, nil, dstStore, missingRef, newVerbatimCopy(logrus.NewEntry(logrus.New())))
	if !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("copyUntypedBlockClosure(missing) err = %v, want block.ErrNotFound", err)
	}
}

// TestCopyUntypedBlockClosureUnknownRefsError verifies that
// copyUntypedBlockClosure fails explicitly when a stored pack block has
// RefsSource == block.RefsUnknown instead of silently truncating children.
func TestCopyUntypedBlockClosureUnknownRefsError(t *testing.T) {
	// Write a block with unknown refs into a PackStore and flush it.
	ctx := context.Background()
	objStore := newTestGDriveObjectStore(t)
	writer := newTestPackStore(objStore, false)
	ref, _, err := writer.PutBlock(ctx, []byte("unknown-refs-block"), &block.PutOpts{
		HashType:  hash.HashType_HashType_BLAKE3,
		RefsKnown: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	writer.Close()

	// Reopen read-only and verify copyUntypedBlockClosure refuses RefsUnknown.
	srcPack := newTestPackStore(objStore, true)
	defer srcPack.Close()
	dstStore := newTestInmemBlockStore(t)
	err = copyUntypedBlockClosure(ctx, srcPack, nil, dstStore, ref, newVerbatimCopy(logrus.NewEntry(logrus.New())))
	if err == nil || !strings.Contains(err.Error(), "unknown outgoing references") {
		t.Fatalf("copyUntypedBlockClosure(RefsUnknown) err = %v, want unknown outgoing references error", err)
	}
}

// stubStoredBlockStore serves fixed StoredBlock entries from memory so tests
// can verify Refs and HeldRefs forwarding directly.
type stubStoredBlockStore struct {
	// StoreOps embeds an in-memory store for unused interface methods.
	block.StoreOps
	// entries maps ref keys to StoredBlock values returned by GetStoredBlock.
	entries map[block.RefKey]*block.StoredBlock
}

// GetStoredBlock returns the configured StoredBlock for ref, or nil, nil.
func (s *stubStoredBlockStore) GetStoredBlock(_ context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return s.entries[ref.Key()], nil
}

// GetBlockExists reports whether an entry is configured for ref.
func (s *stubStoredBlockStore) GetBlockExists(_ context.Context, ref *block.BlockRef) (bool, error) {
	return s.entries[ref.Key()] != nil, nil
}

// TestCopyUntypedBlockClosurePreservesRefsAndHeldRefs verifies that
// copyUntypedBlockClosure copies walk children and passes Refs and HeldRefs
// separately to dstStore.PutBlock without concatenating HeldRefs into Refs.
func TestCopyUntypedBlockClosurePreservesRefsAndHeldRefs(t *testing.T) {
	// Build a child block and a parent referencing child (walk) and foreign (held).
	ctx := context.Background()
	childData := []byte("untyped-child")
	childRef, err := block.BuildBlockRef(childData, &block.PutOpts{HashType: hash.HashType_HashType_BLAKE3})
	if err != nil {
		t.Fatal(err)
	}
	foreignHeld, err := block.BuildBlockRef([]byte("cross-bucket-held"), &block.PutOpts{
		HashType: hash.HashType_HashType_BLAKE3,
	})
	if err != nil {
		t.Fatal(err)
	}
	parentData := []byte("untyped-parent")
	parentRef, err := block.BuildBlockRef(parentData, &block.PutOpts{HashType: hash.HashType_HashType_BLAKE3})
	if err != nil {
		t.Fatal(err)
	}
	src := &stubStoredBlockStore{
		StoreOps: newTestInmemBlockStore(t),
		entries: map[block.RefKey]*block.StoredBlock{
			childRef.Key(): {
				Data:       childData,
				RefsSource: block.RefsAsserted,
			},
			parentRef.Key(): {
				Data:       parentData,
				Refs:       []*block.BlockRef{childRef},
				HeldRefs:   []*block.BlockRef{foreignHeld},
				RefsSource: block.RefsAsserted,
			},
		},
	}

	// Copy the untyped closure into a capturing store and check Refs vs HeldRefs.
	dst := &capturingBlockStore{
		StoreOps: newTestInmemBlockStore(t),
		puts:     make(map[block.RefKey]*block.PutOpts),
	}
	if err := copyUntypedBlockClosure(ctx, src, nil, dst, parentRef, newVerbatimCopy(logrus.NewEntry(logrus.New()))); err != nil {
		t.Fatalf("copyUntypedBlockClosure failed: %v", err)
	}
	gotOpts := dst.puts[parentRef.Key()]
	if gotOpts == nil {
		t.Fatalf("parent block %s was not written to dstStore", parentRef.MarshalString())
	}
	if len(gotOpts.GetRefs()) != 1 || !gotOpts.GetRefs()[0].EqualsRef(childRef) {
		t.Fatalf("parent PutOpts.Refs = %v, want only [%s]", gotOpts.GetRefs(), childRef.MarshalString())
	}
	if len(gotOpts.GetHeldRefs()) != 1 || !gotOpts.GetHeldRefs()[0].EqualsRef(foreignHeld) {
		t.Fatalf("parent PutOpts.HeldRefs = %v, want only [%s]", gotOpts.GetHeldRefs(), foreignHeld.MarshalString())
	}
	if !gotOpts.GetRefsKnown() {
		t.Fatal("parent PutOpts.RefsKnown = false, want true")
	}
}

// TestCopyUntypedBlockClosureDropsGitObjectIDs checks that a restore drops a
// Git object ID the backup holds no block for, and restores a block it does
// hold under a SHA-1 ref.
func TestCopyUntypedBlockClosureDropsGitObjectIDs(t *testing.T) {
	// List an absent Git object ID and a stored SHA-1 block under one parent.
	ctx := t.Context()
	gitID := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA1, make([]byte, 20)))
	storedData := []byte("stored under sha-1")
	storedRef, err := block.BuildBlockRef(storedData, &block.PutOpts{HashType: hash.HashType_HashType_SHA1})
	if err != nil {
		t.Fatal(err)
	}
	parentData := []byte("parent")
	parentRef, err := block.BuildBlockRef(parentData, nil)
	if err != nil {
		t.Fatal(err)
	}
	src := &stubStoredBlockStore{
		StoreOps: newTestInmemBlockStore(t),
		entries: map[block.RefKey]*block.StoredBlock{
			storedRef.Key(): {Data: storedData, RefsSource: block.RefsAsserted},
			parentRef.Key(): {Data: parentData, Refs: []*block.BlockRef{gitID, storedRef}, RefsSource: block.RefsAsserted},
		},
	}

	// Restore the parent and read back the child list it was written with.
	dst := &capturingBlockStore{StoreOps: newTestInmemBlockStore(t), puts: make(map[block.RefKey]*block.PutOpts)}
	if err := copyUntypedBlockClosure(ctx, src, nil, dst, parentRef, newVerbatimCopy(logrus.NewEntry(logrus.New()))); err != nil {
		t.Fatal(err)
	}
	refs := dst.puts[parentRef.Key()].GetRefs()
	if len(refs) != 1 || !refs[0].EqualsRef(storedRef) || dst.puts[storedRef.Key()] == nil {
		t.Fatalf("restored refs = %v, want only the stored block", refs)
	}
}

// TestReencryptBlockDAGPreservesHeldRefsSeparately verifies that
// reencryptBlockDAG passes walk edges in PutOpts.Refs and held-only edges in
// PutOpts.HeldRefs separately, never merging HeldRefs into Refs.
func TestReencryptBlockDAGPreservesHeldRefsSeparately(t *testing.T) {
	// Create distinct source and destination block transformers.
	ctx := context.Background()
	srcXfrm := newTestXChaChaTransformer(t, []byte("0123456789abcdef0123456789abcdef"))
	dstXfrm := newTestXChaChaTransformer(t, []byte("fedcba9876543210fedcba9876543210"))

	// Store an encrypted leaf and parent block with both a walk ref and a held ref.
	srcStore := newTestInmemBlockStore(t)
	leafEnc, err := srcXfrm.EncodeBlock([]byte("leaf-payload"))
	if err != nil {
		t.Fatal(err)
	}
	leafRef, _, err := srcStore.PutBlock(ctx, leafEnc, &block.PutOpts{
		HashType:  hash.HashType_HashType_BLAKE3,
		RefsKnown: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	foreignHeld, err := block.BuildBlockRef([]byte("foreign-bucket-root"), &block.PutOpts{
		HashType: hash.HashType_HashType_BLAKE3,
	})
	if err != nil {
		t.Fatal(err)
	}
	foreignHeld.TransformId = 99
	parentBlk := &heldEdgesBlock{walkRef: leafRef, heldRef: foreignHeld}
	parentPlain, err := parentBlk.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	parentEnc, err := srcXfrm.EncodeBlock(parentPlain)
	if err != nil {
		t.Fatal(err)
	}
	parentRef, _, err := srcStore.PutBlock(ctx, parentEnc, &block.PutOpts{
		HashType:  hash.HashType_HashType_BLAKE3,
		Refs:      []*block.BlockRef{leafRef},
		HeldRefs:  []*block.BlockRef{block.IdentityRef(foreignHeld)},
		RefsKnown: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Serve both with the lists a pack records, which the in-memory store drops.
	src := &stubStoredBlockStore{StoreOps: srcStore, entries: map[block.RefKey]*block.StoredBlock{
		leafRef.Key():   {Data: leafEnc, RefsSource: block.RefsAsserted},
		parentRef.Key(): {Data: parentEnc, Refs: []*block.BlockRef{leafRef}, RefsSource: block.RefsAsserted},
	}}

	// Re-encrypt the DAG under dstXfrm and inspect the recorded PutOpts.
	dst := &capturingBlockStore{
		StoreOps: newTestInmemBlockStore(t),
		puts:     make(map[block.RefKey]*block.PutOpts),
	}
	ctor := func() block.Block { return &heldEdgesBlock{} }
	memo := newReencryptMemo()
	newParentRef, err := reencryptBlockDAG(
		ctx, src, srcXfrm, dst, dstXfrm, hash.HashType_HashType_BLAKE3,
		parentRef, ctor, nil, memo,
	)
	if err != nil {
		t.Fatalf("reencryptBlockDAG failed: %v", err)
	}
	newLeafRef := memo.refs[leafRef.Key()]
	if newLeafRef == nil {
		t.Fatal("expected leaf block to be re-encrypted and memoized")
	}
	gotOpts := dst.puts[newParentRef.Key()]
	if gotOpts == nil {
		t.Fatalf("re-encrypted parent %s not recorded in dst", newParentRef.MarshalString())
	}
	wantWalk := block.IdentityRef(newLeafRef)
	wantHeld := block.IdentityRef(foreignHeld)
	if len(gotOpts.GetRefs()) != 1 || !gotOpts.GetRefs()[0].EqualVT(wantWalk) {
		t.Fatalf("parent PutOpts.Refs = %v, want only identity walk ref [%s]", gotOpts.GetRefs(), wantWalk.MarshalString())
	}
	if len(gotOpts.GetHeldRefs()) != 1 || !gotOpts.GetHeldRefs()[0].EqualVT(wantHeld) {
		t.Fatalf("parent PutOpts.HeldRefs = %v, want only identity held ref [%s]", gotOpts.GetHeldRefs(), wantHeld.MarshalString())
	}
}

// TestCopyUntypedBlockClosureReadsBytes checks that a restore takes a block's
// children from its bytes when the pack's list is wrong: it follows a child the
// list lacks, drops a content hash the list names, keeps a child the bytes do
// not show, and reports or refuses a child the packs lack.
func TestCopyUntypedBlockClosureReadsBytes(t *testing.T) {
	// Store a parent that names one child and one content hash.
	ctx := t.Context()
	put := func(data []byte) *block.BlockRef {
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	child, beside, digest := put([]byte("child")), put([]byte("beside")), put([]byte("a file"))
	childField, err := child.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	digestField, err := digest.GetHash().MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	plain := append([]byte{0x0a, byte(len(childField))}, childField...)
	plain = append(append(plain, 0x12, byte(len(digestField))), digestField...)
	xfrm := newTestXChaChaTransformer(t, bytes.Repeat([]byte{7}, 32))
	parentData, err := xfrm.EncodeBlock(plain)
	if err != nil {
		t.Fatal(err)
	}
	parent := put(parentData)
	entries := map[block.RefKey]*block.StoredBlock{
		child.Key():  {Data: []byte("child"), RefsSource: block.RefsAsserted},
		beside.Key(): {Data: []byte("beside"), RefsSource: block.RefsAsserted},
		parent.Key(): {Data: parentData, Refs: []*block.BlockRef{digest, beside}, RefsSource: block.RefsAsserted},
	}
	src := &stubStoredBlockStore{StoreOps: newTestInmemBlockStore(t), entries: entries}

	// Restore it with the children its bytes name.
	dst := &capturingBlockStore{StoreOps: newTestInmemBlockStore(t), puts: make(map[block.RefKey]*block.PutOpts)}
	if err := copyUntypedBlockClosure(ctx, src, xfrm, dst, parent, newVerbatimCopy(logrus.NewEntry(logrus.New()))); err != nil {
		t.Fatal(err)
	}
	refs := dst.puts[parent.Key()].GetRefs()
	if len(refs) != 2 || !refs[0].EqualsRef(beside) || !refs[1].EqualsRef(child) || dst.puts[child.Key()] == nil {
		t.Fatalf("restored with refs %v", refs)
	}

	// Report the child the list does not name once the packs lack it, and refuse
	// the restore without one the list names.
	delete(entries, child.Key())
	state := newVerbatimCopy(logrus.NewEntry(logrus.New()))
	if err := copyUntypedBlockClosure(ctx, src, xfrm, dst, parent, state); err != nil {
		t.Fatal(err)
	}
	_, named := state.unresolved[child.MarshalString()]
	if refs := dst.puts[parent.Key()].GetRefs(); len(refs) != 1 || len(state.unresolved) != 1 || !named {
		t.Fatalf("restored with refs %v, unresolved %v", refs, state.unresolved)
	}
	other, err := xfrm.EncodeBlock(append([]byte{0x18, 1}, plain...))
	if err != nil {
		t.Fatal(err)
	}
	second := put(other)
	entries[second.Key()] = &block.StoredBlock{Data: other, RefsSource: block.RefsAsserted}
	if err := copyUntypedBlockClosure(ctx, src, xfrm, dst, second, state); err != nil || len(state.unresolved) != 1 {
		t.Fatalf("second holder of the lost child: unresolved %v, %v", state.unresolved, err)
	}
	delete(entries, beside.Key())
	if err := copyUntypedBlockClosure(ctx, src, xfrm, dst, parent, newVerbatimCopy(logrus.NewEntry(logrus.New()))); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("restore without a listed child: %v", err)
	}
}

// TestReencryptRefusesUndeclaredChildren checks that a re-encryption refuses a
// block whose children no type declares, which it would otherwise lose, and still
// takes a block without children and a user's bytes that look like a ref.
func TestReencryptRefusesUndeclaredChildren(t *testing.T) {
	// Build a block that holds a ref in a field no type here knows.
	child, err := block.BuildBlockRef([]byte("child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	field, err := child.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	holder := append([]byte{15<<3 | 2, byte(len(field))}, field...)
	message := []byte{0x08, 1}
	conf, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      bytes.Repeat([]byte{9}, 32),
	}})
	if err != nil {
		t.Fatal(err)
	}
	nested, err := (&bucket.ObjectRef{RootRef: child, TransformConf: conf}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := (&bucket.ObjectRef{BucketId: "other", RootRef: child, TransformConf: conf}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	inline, err := blob.NewRawBlob(field).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		ctor   block.Ctor
		stored *block.StoredBlock
		refuse bool
	}{
		{name: "untyped block naming a child", stored: &block.StoredBlock{Data: holder, RefsSource: block.RefsAsserted}, refuse: true},
		{name: "untyped block listing a child", stored: &block.StoredBlock{Data: message, Refs: []*block.BlockRef{child}, RefsSource: block.RefsAsserted}, refuse: true},
		{name: "untyped block without a list", stored: &block.StoredBlock{Data: message}, refuse: true},
		{name: "untyped leaf", stored: &block.StoredBlock{Data: message, RefsSource: block.RefsAsserted}},
		{name: "typed block with a ref its type lacks", ctor: blob.NewBlobBlock, stored: &block.StoredBlock{Data: holder, RefsSource: block.RefsAsserted}, refuse: true},
		{name: "inline file that looks like a ref", ctor: blob.NewBlobBlock, stored: &block.StoredBlock{Data: inline, RefsSource: block.RefsAsserted}},
		{name: "ref with its own transform", ctor: func() block.Block { return &bucket.ObjectRef{} }, stored: &block.StoredBlock{Data: nested, Refs: []*block.BlockRef{child}, RefsSource: block.RefsAsserted}, refuse: true},
		{name: "ref to another bucket", ctor: func() block.Block { return &bucket.ObjectRef{} }, stored: &block.StoredBlock{Data: foreign, RefsSource: block.RefsAsserted}},
		{name: "user bytes", ctor: byteslice.NewByteSliceBlock, stored: &block.StoredBlock{Data: holder, RefsSource: block.RefsAsserted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref, err := block.BuildBlockRef(tc.stored.Data, nil)
			if err != nil {
				t.Fatal(err)
			}
			src := &stubStoredBlockStore{StoreOps: newTestInmemBlockStore(t), entries: map[block.RefKey]*block.StoredBlock{ref.Key(): tc.stored}}
			_, err = reencryptBlockDAG(t.Context(), src, nil, newTestInmemBlockStore(t), nil, hash.HashType_HashType_BLAKE3, ref, tc.ctor, nil, newReencryptMemo())
			if errors.Is(err, errUndeclaredChildren) != tc.refuse || (err != nil && !tc.refuse) {
				t.Fatalf("err = %v, want refusal %t", err, tc.refuse)
			}
		})
	}
}

// TestCopyUntypedBlockClosureNestedTransform checks that a verbatim copy reads the
// root of a nested ObjectRef under the transform the ref carries, and so finds a
// child that the root's recorded list lacks.
func TestCopyUntypedBlockClosureNestedTransform(t *testing.T) {
	// Encode a root that names a child under a transform of its own.
	key := bytes.Repeat([]byte{9}, 32)
	conf, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      key,
	}})
	if err != nil {
		t.Fatal(err)
	}
	own, outer := newTestXChaChaTransformer(t, key), newTestXChaChaTransformer(t, bytes.Repeat([]byte{7}, 32))
	entries := make(map[block.RefKey]*block.StoredBlock)
	put := func(xfrm block.Transformer, plain []byte, refs ...*block.BlockRef) *block.BlockRef {
		data, err := xfrm.EncodeBlock(plain)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries[ref.Key()] = &block.StoredBlock{Data: data, Refs: refs, RefsSource: block.RefsAsserted}
		return ref
	}
	field := func(msg interface{ MarshalVT() ([]byte, error) }) []byte {
		data, err := msg.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), data)
	}
	child := put(own, []byte("child"))
	root := put(own, field(child))
	top := put(outer, field(&bucket.ObjectRef{RootRef: root, TransformConf: conf}), root)

	// Copy the closure, which must reach the child.
	src := &stubStoredBlockStore{StoreOps: newTestInmemBlockStore(t), entries: entries}
	dst := &capturingBlockStore{StoreOps: newTestInmemBlockStore(t), puts: make(map[block.RefKey]*block.PutOpts)}
	if err := copyUntypedBlockClosure(t.Context(), src, outer, dst, top, newVerbatimCopy(logrus.NewEntry(logrus.New()))); err != nil {
		t.Fatal(err)
	}
	if dst.puts[child.Key()] == nil {
		t.Fatal("the copy lacks the child below the nested ref")
	}
}

// TestReencryptMemoGiveUp checks that giving up an object forgets its blocks and
// keeps those of the objects before it.
func TestReencryptMemoGiveUp(t *testing.T) {
	// Keep one object's block, then give up another's.
	ref := func(data string) *block.BlockRef {
		out, err := block.BuildBlockRef([]byte(data), nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	kept, dropped := ref("kept"), ref("dropped")
	memo := newReencryptMemo()
	memo.add(kept.Key(), ref("new kept"))
	memo.keep()
	memo.add(dropped.Key(), ref("new dropped"))
	memo.giveUp()
	if memo.refs[kept.Key()] == nil || memo.refs[dropped.Key()] != nil || len(memo.added) != 0 {
		t.Fatalf("memo = %+v", memo)
	}
}
