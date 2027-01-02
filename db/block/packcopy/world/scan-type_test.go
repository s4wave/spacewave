package packcopy_world

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/protobuf-go-lite/encoding/protowire"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	"github.com/s4wave/spacewave/db/block/packcopy"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	transform_blockenc "github.com/s4wave/spacewave/db/block/transform/blockenc"
	"github.com/s4wave/spacewave/db/bucket"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/db/util/blockenc"
	"github.com/sirupsen/logrus"
)

// listedBlocks serves blocks with the lists a test gives them.
type listedBlocks map[block.RefKey]*block.StoredBlock

// GetStoredBlock returns the block, or nil when the store lacks it.
func (l listedBlocks) GetStoredBlock(_ context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return l[ref.Key()], nil
}

// put stores data with the recorded list refs.
func (l listedBlocks) put(t *testing.T, data []byte, refs ...*block.BlockRef) *block.BlockRef {
	t.Helper()
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	l[ref.Key()] = &block.StoredBlock{Data: data, Refs: refs, RefsSource: block.RefsAsserted}
	return ref
}

// oneRootTyper gives the root of a copy one type.
type oneRootTyper struct {
	*Typer
	// root is the type.
	root any
}

// RootType returns the type.
func (o oneRootTyper) RootType(*block.BlockRef) any { return o.root }

// TestScanFindsUnlistedChildren copies blocks whose lists are wrong, and checks
// that the copy has or reports each child the bytes name, whatever the type of
// its holder, and that a plain digest stops none.
func TestScanFindsUnlistedChildren(t *testing.T) {
	// field encodes msg as the one-byte-tagged field num.
	field := func(num byte, msg interface{ MarshalVT() ([]byte, error) }) []byte {
		data, err := msg.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return append([]byte{num<<3 | 2, byte(len(data))}, data...)
	}
	chunk := &nodeType{ctor: byteslice.NewByteSliceBlock}
	conf, err := block_transform.NewConfig([]config.Config{&transform_blockenc.Config{
		BlockEnc: blockenc.BlockEnc_BlockEnc_XCHACHA20_POLY1305,
		Key:      bytes.Repeat([]byte{7}, 32),
	}})
	if err != nil {
		t.Fatal(err)
	}
	le := logrus.NewEntry(logrus.New())
	xfrm, err := block_transform.NewTransformer(controller.ConstructOpts{Logger: le}, transform_all.BuildFactorySet(), conf)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		typ  any
		// root stores the blocks above child and returns the root.
		root func(l listedBlocks, child *block.BlockRef) *block.BlockRef
		// plain is set when the root's bytes do not name child as a ref.
		plain bool
	}{
		{name: "below a raw block", typ: &scanType{}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, []byte("raw bytes"), l.put(t, field(3, child)))
		}},
		{name: "below a block its holder does not show", typ: &scanType{}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, []byte{0x08, 1}, l.put(t, field(3, child)))
		}},
		{name: "below a leaf's listed block", typ: chunk, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, []byte("raw bytes"), l.put(t, field(3, child)))
		}},
		{name: "in a field the type does not know", typ: &nodeType{ctor: blob.NewBlobBlock}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, field(15, child))
		}},
		{name: "in a block its type does not decode", typ: &nodeType{ctor: blob.NewBlobBlock}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, field(1, child))
		}},
		{name: "below an object ref with its own transform", typ: &nodeType{ctor: func() block.Block { return &bucket.ObjectRef{} }}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			data, err := xfrm.EncodeBlock(field(3, child))
			if err != nil {
				t.Fatal(err)
			}
			data, err = (&bucket.ObjectRef{RootRef: l.put(t, data), TransformConf: conf}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			return l.put(t, data)
		}},
		{name: "below an untyped holder's object ref with its own transform", typ: &scanType{}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			data, err := xfrm.EncodeBlock(field(3, child))
			if err != nil {
				t.Fatal(err)
			}
			head, err := (&bucket.ObjectRef{RootRef: l.put(t, data), TransformConf: conf}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			return l.put(t, protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), head))
		}},
		{name: "below a block a later holder names without its transform", typ: &scanType{}, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			data, err := xfrm.EncodeBlock(field(3, child))
			if err != nil {
				t.Fatal(err)
			}
			shared := l.put(t, data)
			head, err := (&bucket.ObjectRef{RootRef: shared, TransformConf: conf}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			beside := l.put(t, field(3, shared), shared)
			return l.put(t, protowire.AppendBytes(protowire.AppendTag(nil, 3, protowire.BytesType), head), shared, beside)
		}},
		{name: "listed digest in a chunk", typ: chunk, plain: true, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, field(3, child.GetHash()), child)
		}},
		{name: "ref in an inline blob", typ: &nodeType{ctor: blob.NewBlobBlock}, plain: true, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			data, err := blob.NewRawBlob(field(3, child)).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			return l.put(t, data)
		}},
		{name: "ref in a user's bytes", typ: chunk, plain: true, root: func(l listedBlocks, child *block.BlockRef) *block.BlockRef {
			return l.put(t, field(3, child))
		}},
	} {
		for _, stored := range []bool{true, false} {
			t.Run(tc.name+map[bool]string{true: ", stored", false: ", lost"}[stored], func(t *testing.T) {
				// Store the blocks, with or without the child.
				l := make(listedBlocks)
				child := l.put(t, []byte("the child"))
				root := tc.root(l, child)
				if !stored {
					delete(l, child.Key())
				}

				// Copy them.
				_, client := s3test.New(t)
				target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
				defer target.Close()
				typer := oneRootTyper{root: tc.typ, Typer: &Typer{
					le: le, scanUntyped: true, untyped: make(map[string]uint64), xfrms: make(map[string]block.Transformer),
				}}
				h := &holes{reasons: make(map[string]string)}
				result, err := packcopy.Copy(t.Context(), &packcopy.Options{
					Roots: []*block.BlockRef{root}, Target: target, Sources: []packcopy.Source{l},
					Proofs: store_kvtx_inmem.NewStore(), Holes: h.add, Typer: typer, Reads: 1,
				})
				if err != nil {
					t.Fatal(err)
				}

				// A named child is copied with its holder's list, or is the one hole.
				if _, hole := h.reasons[child.MarshalString()]; hole != (!stored && !tc.plain) || len(h.reasons) > 1 {
					t.Fatalf("holes %v, child %s", h.reasons, child.MarshalString())
				}
				if result.Complete != (stored || tc.plain) {
					t.Fatalf("complete = %t", result.Complete)
				}
				held, err := target.GetBlockExists(t.Context(), child)
				if err != nil || held != (stored && !tc.plain) {
					t.Fatalf("child copied = %t, %v", held, err)
				}
				if tc.plain {
					got, err := target.GetStoredBlock(t.Context(), root)
					if err != nil || got == nil || slices.ContainsFunc(got.Refs, child.EqualsRef) {
						t.Fatalf("copied root lists the digest: %+v, %v", got, err)
					}
				}
			})
		}
	}
}

// TestScanKeepsUnknownRefsAHole checks that a scan does not stand in for a child
// list that no store recorded, since the bytes may not show every child.
func TestScanKeepsUnknownRefsAHole(t *testing.T) {
	// Store an untyped message without a recorded list.
	l := make(listedBlocks)
	root := l.put(t, []byte{0x08, 1})
	l[root.Key()].RefsSource = block.RefsUnknown

	// Copy it.
	le := logrus.NewEntry(logrus.New())
	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	h := &holes{reasons: make(map[string]string)}
	result, err := packcopy.Copy(t.Context(), &packcopy.Options{
		Roots: []*block.BlockRef{root}, Target: target, Sources: []packcopy.Source{l},
		Proofs: store_kvtx_inmem.NewStore(), Holes: h.add,
		Typer: oneRootTyper{root: &scanType{}, Typer: &Typer{le: le, scanUntyped: true, untyped: make(map[string]uint64)}},
	})
	if err != nil || result.Complete || h.reasons[root.MarshalString()] != packcopy.ReasonRefsUnknown {
		t.Fatalf("result %+v, holes %v, %v", result, h.reasons, err)
	}
}
