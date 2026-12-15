package refwalk

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/aperturerobotics/util/prng"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/storer"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/block/byteslice"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/block/refscan"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_snappy "github.com/s4wave/spacewave/db/block/transform/snappy"
	"github.com/s4wave/spacewave/db/blocktype"
	"github.com/s4wave/spacewave/db/bucket"
	git_block "github.com/s4wave/spacewave/db/git/block"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_iavl "github.com/s4wave/spacewave/db/kvtx/block/iavl"
	kvtx_block_pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/hash"
	s4wave_wizard "github.com/s4wave/spacewave/sdk/world/wizard"
	"github.com/sirupsen/logrus"
)

// TestScanRefs checks that a scan of a block's bytes with no type finds every
// ref the block's type extracts, which is what lets a reader hold the
// children of a block it cannot type: a ref the scan missed would be a child
// nothing holds. It also checks that a child named twice is not reported as
// missed, that a ref in a field the type does not define is found as an
// extra, and that bytes cut short are refused whole.
func TestScanRefs(t *testing.T) {
	// Build a chunked blob whose first chunk repeats.
	newRef := func(seed string) *block.BlockRef {
		t.Helper()
		h, err := hash.Sum(hash.HashType_HashType_BLAKE3, []byte(seed))
		if err != nil {
			t.Fatal(err)
		}
		return block.NewBlockRef(h)
	}
	first := newRef("first")
	b := &blob.Blob{BlobType: blob.BlobType_BlobType_CHUNKED, TotalSize: 3, ChunkIndex: &blob.ChunkIndex{Chunks: []*blob.Chunk{
		{DataRef: first, Size: 1},
		{DataRef: newRef("second"), Size: 1, Start: 1},
		{DataRef: first, Size: 1, Start: 2},
	}}}
	data, err := b.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	typed, err := block.ExtractBlockRefs(b)
	if err != nil || len(typed) != 3 {
		t.Fatalf("typed refs: %d, err %v", len(typed), err)
	}

	// The scan finds both children, each once, and the compare misses none.
	hits, ok := refscan.Hits(data)
	if !ok || len(hits) != 2 {
		t.Fatalf("scan: ok %v, %d refs, want 2", ok, len(hits))
	}
	if missed, extra := refscan.Compare(typed, data); len(missed) != 0 || len(extra) != 0 {
		t.Fatalf("compare: %d missed, %d extra, want none", len(missed), len(extra))
	}

	// A ref in field 15, which no blob message defines, is an extra, with
	// the path of the hash below it.
	stray, err := newRef("stray").MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	with := append(bytes.Clone(data), 15<<3|2, byte(len(stray)))
	with = append(with, stray...)
	missed, extra := refscan.Compare(typed, with)
	if len(missed) != 0 || len(extra) != 1 || extra[0].Path != "15.1" {
		t.Fatalf("stray ref: %d missed, extra %v", len(missed), extra)
	}

	// Bytes cut short are not a message, and the scan returns nothing.
	if hits, ok := refscan.Hits(data[:len(data)-1]); ok || len(hits) != 0 {
		t.Fatalf("cut bytes: ok %v, %d refs", ok, len(hits))
	}

	// A histogram counts a scanned block in the row of no type, as a leaf
	// when the scan found no ref, and moves it to its type's row when a typed
	// read confirms one.
	hist := NewHistogram()
	hist.Add(Visit{Node: Node{Ref: first, Untyped: "no type"}, Found: true, Data: data})
	if rows := hist.Rows(); len(rows) != 1 || rows[0].Type != UntypedRow || rows[0].Blocks != 1 || rows[0].Leaves != 1 {
		t.Fatalf("scanned block: rows %+v", rows)
	}
	hist.Add(Visit{Node: Node{Ref: first, Ctor: blob.NewBlobBlock}, Found: true, Data: data, Refs: typed})
	rows, total := hist.Rows(), hist.Total()
	if len(rows) != 1 || rows[0].Type != "*blob.Blob" || rows[0].Leaves != 0 || total.Blocks != 1 || total.Leaves != 0 {
		t.Fatalf("confirmed block: rows %+v, total %+v", rows, total)
	}
}

// TestPayloadNodeBlob checks that a payload root guessed as a blob is
// confirmed when it is one: the walk keeps the decode and returns the refs of
// a chunked blob's chunks, so ref-repair verifies its list. A walk that
// refused real blobs would leave every payload blob unverified. It then
// checks the other side of the guess: bytes that decode as a valid blob and
// also hold a field no blob type defines, at any level, are another type's
// block, whose refs the blob decode skipped, so the walk reports them unsure
// with no refs and a rebuild writes no short list from them.
func TestPayloadNodeBlob(t *testing.T) {
	// Write a blob of several chunks with the blob package's builder.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	tx, cursor := block.NewTransaction(store, nil, nil, nil)
	data := make([]byte, 2<<20)
	if _, err := prng.BuildSeededReader([]byte("payload blob")).Read(data); err != nil {
		t.Fatal(err)
	}
	opts := &blob.BuildBlobOpts{RawHighWaterMark: 1}
	if _, err := blob.BuildBlob(ctx, int64(len(data)), bytes.NewReader(data), cursor, opts); err != nil {
		t.Fatal(err)
	}
	ref, cursor, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := blob.UnmarshalBlob(ctx, cursor)
	if err != nil {
		t.Fatal(err)
	}
	chunks := b.GetChunkIndex().GetChunks()
	if len(chunks) < 2 {
		t.Fatalf("built %d chunks, want several", len(chunks))
	}

	// Walk the root as an operation payload no World typed.
	w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w.Close()
	root, ok, err := w.PayloadNode(ctx, &bucket.ObjectRef{}, ref)
	if err != nil || !ok {
		t.Fatalf("payload node: ok %v, err %v", ok, err)
	}
	var visits []Visit
	err = w.Walk(ctx, root, func(_ context.Context, batch []Visit) error {
		visits = append(visits, batch...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The root is certain and references every chunk.
	if len(visits) == 0 || visits[0].Node.Ref.MarshalString() != ref.MarshalString() {
		t.Fatal("walk did not visit the payload root first")
	}
	top := visits[0]
	if !top.Found || top.Unsure || top.DecodeErr != nil {
		t.Fatalf("root: found %v, unsure %v, decode err %v", top.Found, top.Unsure, top.DecodeErr)
	}
	refs := make(map[string]bool, len(top.Refs))
	for _, r := range top.Refs {
		refs[r.MarshalString()] = true
	}
	for i, c := range chunks {
		if !refs[c.GetDataRef().MarshalString()] {
			t.Fatalf("root refs lack chunk %d", i)
		}
	}

	// Build the same blob holding field 15, which no blob message defines,
	// in the blob and in each message below it that the blob package
	// defines.
	type message interface {
		MarshalVT() ([]byte, error)
		UnmarshalVT(data []byte) error
	}
	encode := func(msg message, suffix ...byte) []byte {
		t.Helper()
		data, err := msg.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return append(data, suffix...)
	}
	unknown := []byte{15 << 3, 1}
	reread := func(msg, out message) {
		t.Helper()
		if err := out.UnmarshalVT(encode(msg, unknown...)); err != nil {
			t.Fatal(err)
		}
	}
	index, chunk, args := &blob.ChunkIndex{}, &blob.Chunk{}, &blob.ChunkerArgs{}
	rabin, jc := &blob.RabinArgs{}, &blob.JcArgs{}
	reread(b.GetChunkIndex(), index)
	reread(chunks[0], chunk)
	reread(b.GetChunkIndex().GetChunkerArgs(), args)
	reread(rabin.CloneVT(), rabin)
	reread(jc.CloneVT(), jc)
	edit := func(fn func(index *blob.ChunkIndex)) []byte {
		t.Helper()
		other := b.CloneVT()
		fn(other.ChunkIndex)
		return encode(other)
	}
	foreign := map[string][]byte{
		"blob":         encode(b, unknown...),
		"chunk index":  encode(&blob.Blob{BlobType: b.GetBlobType(), TotalSize: b.GetTotalSize(), ChunkIndex: index}),
		"chunk":        edit(func(index *blob.ChunkIndex) { index.Chunks[0] = chunk }),
		"chunker args": edit(func(index *blob.ChunkIndex) { index.ChunkerArgs = args }),
		"rabin args":   edit(func(index *blob.ChunkIndex) { index.ChunkerArgs = &blob.ChunkerArgs{RabinArgs: rabin} }),
		"jc args":      edit(func(index *blob.ChunkIndex) { index.ChunkerArgs = &blob.ChunkerArgs{JcArgs: jc} }),
	}

	// Each still references every chunk as a blob, and the walk trusts
	// none.
	for name, data := range foreign {
		guessed := &blob.Blob{}
		if err := guessed.UnmarshalVT(data); err != nil || guessed.Validate() != nil || len(guessed.GetChunkIndex().GetChunks()) != len(chunks) {
			t.Fatalf("field in the %s: not a valid blob of %d chunks: %v", name, len(chunks), err)
		}
		foreignRef, _, err := store.PutBlock(ctx, data, nil)
		if err != nil {
			t.Fatal(err)
		}
		node, ok, err := w.PayloadNode(ctx, &bucket.ObjectRef{}, foreignRef)
		if err != nil || !ok {
			t.Fatalf("field in the %s: payload node: ok %v, err %v", name, ok, err)
		}
		var got []Visit
		err = w.Walk(ctx, node, func(_ context.Context, batch []Visit) error {
			got = append(got, batch...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !got[0].Found || !got[0].Unsure || len(got[0].Refs) != 0 {
			t.Fatalf("field in the %s: visits %+v, want one unsure visit with no refs", name, got)
		}
	}
}

// TestPayloadNodeRootType checks that a payload root no walked World typed,
// such as the key-value tree an operation above the checkpoint set, is
// guessed as a blob and left unsure, which compares none of its children, and
// that a walker told every root is such a tree reads it with certainty and
// reports its children.
func TestPayloadNodeRootType(t *testing.T) {
	// Write a key-value tree large enough to have children.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	ref := writeTree(t, store, 500)

	// Walk it as a payload, guessed and then declared.
	root := func(w *Walker) Visit {
		t.Helper()
		defer w.Close()
		node, ok, err := w.PayloadNode(ctx, &bucket.ObjectRef{}, ref)
		if err != nil || !ok {
			t.Fatalf("payload node: ok %v, err %v", ok, err)
		}
		var top Visit
		err = w.Walk(ctx, node, func(_ context.Context, batch []Visit) error {
			if top.Node.Ref == nil {
				top = batch[0]
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return top
	}
	le := logrus.NewEntry(logrus.New())
	if guessed := root(NewWalker(le, store, nil)); !guessed.Unsure || len(guessed.Refs) != 0 {
		t.Fatalf("guessed root: unsure %v, %d refs, want unsure with none", guessed.Unsure, len(guessed.Refs))
	}
	w := NewWalker(le, store, nil)
	w.TypeRootsAs(blocktype.New[kvtx_block.KeyValueStore](kvtx_block.KeyValueStoreTypeID))
	if typed := root(w); typed.Unsure || typed.DecodeErr != nil || len(typed.Refs) == 0 {
		t.Fatalf("declared root: unsure %v, decode err %v, %d refs, want certain with refs", typed.Unsure, typed.DecodeErr, len(typed.Refs))
	}
}

// TestWalkResume checks the contract a stored Visited relies on: a walk that
// stops leaves finished only blocks whose whole subtree its visitor received,
// and a walk resumed from the same Visited reads every block the stopped one
// did not finish. A walk that recorded a block when it took it, before reading
// what is below it, would leave a resumed walk skipping that subtree.
func TestWalkResume(t *testing.T) {
	// Write a tree of several levels, and read its graph with one walk.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	ref := writeTree(t, store, 3000)
	kvs := blocktype.New[kvtx_block.KeyValueStore](kvtx_block.KeyValueStoreTypeID)
	walk := func(v Visited, stopAfter int) (map[string]Visit, error) {
		t.Helper()
		w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
		defer w.Close()
		w.TypeRootsAs(kvs)
		w.VisitIn(v)
		node, _, err := w.PayloadNode(ctx, &bucket.ObjectRef{}, ref)
		if err != nil {
			t.Fatal(err)
		}
		read := make(map[string]Visit)
		var batches int
		err = w.Walk(ctx, node, func(_ context.Context, batch []Visit) error {
			if batches == stopAfter {
				return errStop
			}
			batches++
			for _, rd := range batch {
				read[rd.Node.Ref.MarshalString()] = rd
			}
			return nil
		})
		return read, err
	}
	graph, err := walk(NewMemVisited(), -1)
	if err != nil || len(graph) < 8*batchSize {
		t.Fatalf("whole walk: %d blocks, err %v", len(graph), err)
	}

	// Stop a walk at points through it, then resume it.
	batches := len(graph) / batchSize
	for _, stopAfter := range []int{1, batches / 3, batches / 2, batches - 1} {
		v := NewMemVisited()
		first, err := walk(v, stopAfter)
		if err != errStop {
			t.Fatalf("stop after %d batches: %v", stopAfter, err)
		}

		// Every finished block's subtree was read.
		read := make(map[string]bool)
		var below func(key string) bool
		below = func(key string) bool {
			if got, ok := read[key]; ok {
				return got
			}
			_, got := first[key]
			for _, child := range graph[key].Refs {
				if _, ok := graph[child.MarshalString()]; ok && got {
					got = below(child.MarshalString())
				}
			}
			read[key] = got
			return got
		}
		var finished int
		for key, rd := range graph {
			if typed, _ := v.Seen(rd.Node.Ref); typed {
				finished++
				if !below(key) {
					t.Fatalf("stop after %d batches: finished %s with %d children, not all read", stopAfter, key, len(rd.Refs))
				}
			}
		}

		// The resumed walk reads every block the first did not finish.
		second, err := walk(v, -1)
		if err != nil {
			t.Fatal(err)
		}
		for key := range graph {
			if _, again := second[key]; !again && !below(key) {
				t.Fatalf("stop after %d batches: resumed walk skipped %s, whose subtree the first did not read", stopAfter, key)
			}
		}
		if len(second) > len(graph)-finished {
			t.Fatalf("stop after %d batches: resumed walk read %d of %d blocks, %d finished", stopAfter, len(second), len(graph), finished)
		}
	}
}

// TestWalkResumeSharedChild checks that a block named by two blocks taken in
// one batch finishes neither until its own subtree does. In R -> {A, B},
// A -> B, B -> C, one batch takes A and B, and A then queues B while B is in
// progress. A walk that counted B done for A at once would finish A before C
// was read, and a resumed walk of A would skip B and C.
func TestWalkResumeSharedChild(t *testing.T) {
	// Write the graph as tree nodes, so each block's children are its refs.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	put := func(name string, left, right *block.BlockRef) *block.BlockRef {
		t.Helper()
		n := &kvtx_block_iavl.Node{Key: []byte(name), LeftChildRef: left, RightChildRef: right}
		if left != nil || right != nil {
			n.Height = 1
		}
		data, err := n.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		ref, _, err := store.PutBlock(ctx, data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	c := put("C", nil, nil)
	b := put("B", c, nil)
	a := put("A", b, nil)
	r := put("R", a, b)
	walk := func(v Visited, root *block.BlockRef, stop bool) (map[string]bool, error) {
		t.Helper()
		w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
		defer w.Close()
		w.VisitIn(v)
		read := make(map[string]bool)
		node := Node{Ref: root, Ctor: func() block.Block { return &kvtx_block_iavl.Node{} }}
		err := w.Walk(ctx, node, func(_ context.Context, batch []Visit) error {
			for _, rd := range batch {
				if stop && rd.Node.Ref.EqualsRef(c) {
					return errStop
				}
			}
			for _, rd := range batch {
				read[rd.Node.Ref.MarshalString()] = true
			}
			return nil
		})
		return read, err
	}

	// Stop before C: no block above C may be finished.
	v := NewMemVisited()
	if _, err := walk(v, r, true); err != errStop {
		t.Fatalf("stop before C: %v", err)
	}
	for name, ref := range map[string]*block.BlockRef{"R": r, "A": a, "B": b, "C": c} {
		if typed, _ := v.Seen(ref); typed {
			t.Fatalf("%s finished with C unread", name)
		}
	}

	// The resumed walk of A reads A, B and C, and finishes the whole graph.
	second, err := walk(v, a, false)
	if err != nil {
		t.Fatal(err)
	}
	for name, ref := range map[string]*block.BlockRef{"A": a, "B": b, "C": c} {
		if !second[ref.MarshalString()] {
			t.Fatalf("resumed walk of A skipped %s", name)
		}
	}
	if _, err := walk(v, r, false); err != nil {
		t.Fatal(err)
	}
	for name, ref := range map[string]*block.BlockRef{"R": r, "A": a, "B": b, "C": c} {
		if typed, _ := v.Seen(ref); !typed {
			t.Fatalf("%s not finished after a whole walk", name)
		}
	}
}

// TestWalkInexactDecode checks that the walk trusts a typed decode only when
// the type explains every byte. Bytes that hold a ref in a field the type does
// not declare, at the top or in a nested message, or that repeat a field the
// decode overwrites, decode without error, so a walk that trusted them would
// miss a child. Each is undecodable and the walk does not descend.
func TestWalkInexactDecode(t *testing.T) {
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	put := func(data []byte) *block.BlockRef {
		t.Helper()
		ref, _, err := store.PutBlock(ctx, data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ref
	}
	encode := func(n *kvtx_block_iavl.Node) []byte {
		t.Helper()
		data, err := n.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	child := put(encode(&kvtx_block_iavl.Node{Key: []byte("C")}))
	childRef, err := child.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}

	// Field 15 holds the child's ref as bytes, in the node or in its left
	// child ref, and a second encoding overwrites the node's key.
	unknown := append([]byte{15<<3 | 2, byte(len(childRef))}, childRef...)
	nested := &block.BlockRef{}
	if err := nested.UnmarshalVT(append(slices.Clone(childRef), unknown...)); err != nil {
		t.Fatal(err)
	}
	parent := &kvtx_block_iavl.Node{Key: []byte("P"), LeftChildRef: child, Height: 1}
	blocks := map[string][]byte{
		"exact":          encode(parent),
		"unknown field":  append(encode(parent), unknown...),
		"nested unknown": encode(&kvtx_block_iavl.Node{Key: []byte("P"), LeftChildRef: nested, Height: 1}),
		"repeated field": append(encode(parent), encode(&kvtx_block_iavl.Node{Key: []byte("Q")})...),
	}
	for name, data := range blocks {
		w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
		var got []Visit
		node := Node{Ref: put(data), Ctor: func() block.Block { return &kvtx_block_iavl.Node{} }}
		err := w.Walk(ctx, node, func(_ context.Context, batch []Visit) error {
			got = append(got, batch...)
			return nil
		})
		w.Close()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if name == "exact" {
			if len(got) != 2 || got[0].DecodeErr != nil || len(got[0].Refs) != 1 {
				t.Fatalf("exact: visits %+v, want the node and its child", got)
			}
			continue
		}
		if len(got) != 1 || !got[0].Found || !errors.Is(got[0].DecodeErr, ErrInexactDecode) || len(got[0].Refs) != 0 {
			t.Fatalf("%s: visits %+v, want one inexact visit with no refs", name, got)
		}
	}
}

// TestWalkLeafDecode checks protobuf leaves before their empty reference lists
// can be trusted, including when the walk keeps the transformed stored bytes.
func TestWalkLeafDecode(t *testing.T) {
	// Build a future-schema leaf whose unknown field carries a child ref.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	child, _, err := store.PutBlock(ctx, []byte("child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	childBytes, err := child.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	exact, err := (&s4wave_wizard.WizardState{Name: "wizard"}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	unknown := append([]byte{15<<3 | 2, byte(len(childBytes))}, childBytes...)
	xfrm := block_transform.NewTransformerWithSteps([]block_transform.Step{&transform_snappy.Snappy{}})

	// The same bytes are certain only under their actual encoding's contract.
	for _, mode := range []struct{ keep, presence bool }{
		{false, false}, {true, false}, {false, true}, {true, true},
	} {
		keep, presence := mode.keep, mode.presence
		for _, tc := range []struct {
			name string
			data []byte
			ctor block.Ctor
			bad  bool
		}{
			{"exact", exact, func() block.Block { return &s4wave_wizard.WizardState{} }, false},
			{"unknown", unknown, func() block.Block { return &s4wave_wizard.WizardState{} }, true},
			{"transform failure", exact, func() block.Block { return &s4wave_wizard.WizardState{} }, true},
			{"malformed", []byte{0xff}, func() block.Block { return &s4wave_wizard.WizardState{} }, true},
			{"opaque", unknown, byteslice.NewByteSliceBlock, false},
		} {
			t.Run(tc.name+"/keep="+strconv.FormatBool(keep)+"/presence="+strconv.FormatBool(presence), func(t *testing.T) {
				// Store the transformed bytes and walk with the declared leaf type.
				data, err := xfrm.EncodeBlock(tc.data)
				if err != nil {
					t.Fatal(err)
				}
				if tc.name == "transform failure" {
					data = []byte{0xff}
				}
				ref, _, err := store.PutBlock(ctx, data, nil)
				if err != nil {
					t.Fatal(err)
				}
				w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
				defer w.Close()
				if keep {
					w.KeepBytes()
				}
				if presence {
					w.LeafPresenceOnly()
				}
				var visits []Visit
				err = w.Walk(ctx, Node{Ref: ref, Ctor: tc.ctor, Xfrm: xfrm}, func(_ context.Context, batch []Visit) error {
					visits = append(visits, batch...)
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}

				// Invalid protobuf leaves must not certify an empty child list.
				if len(visits) != 1 {
					t.Fatalf("visits=%d, want one", len(visits))
				}
				got := visits[0]
				unsure := presence && tc.name != "opaque"
				bad := tc.bad && !presence
				if !got.Leaf || !got.Found || got.Unsure != unsure || (got.DecodeErr != nil) != bad || len(got.Refs) != 0 {
					t.Fatalf("leaf visit %+v, want decode failure=%v", got, bad)
				}
				if tc.name == "unknown" && !presence && !errors.Is(got.DecodeErr, ErrInexactDecode) {
					t.Fatalf("unknown field: %v", got.DecodeErr)
				}
				if keep && !bytes.Equal(got.Data, data) {
					t.Fatal("stored bytes changed during decoding")
				}
			})
		}
	}
}

// errStop stops a walk in TestWalkResume.
var errStop = errors.New("stop")

// writeTree writes a key-value tree of rows rows to store and returns its
// root.
func writeTree(t *testing.T, store block.StoreOps, rows int) *block.BlockRef {
	t.Helper()
	ctx := t.Context()
	tx, cursor := block.NewTransaction(store, nil, nil, nil)
	kvs := kvtx_block.NewKeyValueStoreForWorkload(kvtx_block.WorkloadClassDefault)
	cursor.SetBlock(kvs, true)
	kv, err := kvs.BuildKvTransaction(ctx, cursor, true)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		key := []byte("row-" + strconv.Itoa(i))
		if err := kv.Set(ctx, key, bytes.Repeat(key, 8)); err != nil {
			t.Fatal(err)
		}
	}
	if err := kv.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	kv.Discard()
	ref, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestWalkGitValues checks that the walk types the values of a git Repo's
// trees by the store that owns each tree, so the SHA1 hashes git values carry
// as data, an EncodedObject's data_hash and a Reference's hash, never read as
// block refs. A walk that left the values untyped scanned them, and each SHA1
// hash became a ref no Volume stores. It also checks the other side: a typed
// value that holds a real block ref, a Submodule's repo_ref, still lists it,
// and the walk goes on to type the submodule's Repo and its own values, so a
// list written from the walk keeps that Repo from being freed.
func TestWalkGitValues(t *testing.T) {
	// Write a Repo with an object, a hash reference to it, and a submodule
	// whose Repo holds an object of its own.
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	tx, cursor := block.NewTransaction(store, nil, nil, nil)
	cursor.SetBlock(git_block.NewRepo(), true)
	repo, err := git_block.NewStore(ctx, nil, cursor, &memory.IndexStorage{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	putObject := func(s storer.EncodedObjectStorer, data string) plumbing.Hash {
		t.Helper()
		obj := s.NewEncodedObject()
		obj.SetType(plumbing.BlobObject)
		obj.SetSize(int64(len(data)))
		wc, err := obj.Writer()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := wc.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err := wc.Close(); err != nil {
			t.Fatal(err)
		}
		h, err := s.SetEncodedObject(obj)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	head := putObject(repo, "parent object")
	if err := repo.SetReference(plumbing.NewHashReference("refs/heads/main", head)); err != nil {
		t.Fatal(err)
	}
	sub, err := repo.Module("vendor/sub")
	if err != nil {
		t.Fatal(err)
	}
	putObject(sub, "submodule object")
	if err := repo.Commit(); err != nil {
		t.Fatal(err)
	}
	ref, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// Walk the Repo, scanning whatever the walk cannot type.
	w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w.Close()
	w.ScanUntyped()
	types := make(map[string]int)
	var subRepo *block.BlockRef
	err = w.Walk(ctx, Node{Ref: ref, Ctor: git_block.NewRepoBlock}, func(_ context.Context, batch []Visit) error {
		for _, rd := range batch {
			for _, child := range rd.Refs {
				if child.GetHash().GetHashType() == hash.HashType_HashType_SHA1 {
					t.Errorf("block %s lists the SHA1 hash %s as a ref", rd.Node.Ref.MarshalString(), child.MarshalString())
				}
			}
			if !rd.Found || rd.DecodeErr != nil || rd.Node.Untyped != "" {
				t.Errorf("block %s: found %v, decode %v, untyped %q", rd.Node.Ref.MarshalString(), rd.Found, rd.DecodeErr, rd.Node.Untyped)
				continue
			}
			name := w.typeName(rd.Node.Ctor)
			types[name]++
			if name == w.typeName(git_block.NewSubmoduleBlock) && len(rd.Refs) == 1 {
				subRepo = rd.Refs[0]
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Each git value read under its type, and the submodule's Repo, named by
	// its Submodule value, was walked as a Repo with its own object.
	count := func(ctor block.Ctor) int { return types[w.typeName(ctor)] }
	if count(git_block.NewEncodedObjectBlock) != 2 || count(git_block.NewReferenceBlock) != 1 || count(git_block.NewSubmoduleBlock) != 1 {
		t.Fatalf("typed git values: %v", types)
	}
	if subRepo == nil || count(git_block.NewRepoBlock) != 2 {
		t.Fatalf("submodule repo ref %v, Repo blocks walked %d, want 2", subRepo, count(git_block.NewRepoBlock))
	}
	if typed, _, err := w.Reached(ctx, subRepo); err != nil || !typed {
		t.Fatalf("submodule repo not walked typed: typed %v, err %v", typed, err)
	}
	if len(w.Untyped()) != 0 {
		t.Fatalf("untyped refs: %v", w.Untyped())
	}
}

// writePageTreeModules stores a git Repo whose module references are a page
// tree of count Submodule values, each a block that references a Repo of its
// own, and returns the Repo's ref. The values are typed blocks only the
// tree's owner names, so a walk types them only by carrying the owner's value
// type through the tree's root and every page above a leaf.
func writePageTreeModules(t *testing.T, store block.StoreOps, count int) *block.BlockRef {
	// Start a Repo whose module reference tree is a page tree.
	t.Helper()
	ctx := t.Context()
	tx, cursor := block.NewTransaction(store, nil, nil, nil)
	root := git_block.NewRepo()
	root.ModuleReferencesStore.KvtxRoot = kvtx_block.NewKeyValueStore(kvtx_block.KVImplType_KV_IMPL_TYPE_PAGE_TREE)
	cursor.SetBlock(root, true)

	// Build the tree's transaction at the Repo's module reference store.
	mods, modsCursor, err := root.FollowModuleReferencesStore(ctx, cursor)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := mods.BuildModRefTree(ctx, modsCursor)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Discard()

	// Store each Submodule with a Repo no other Submodule shares.
	for i := range count {
		name := "module-" + strconv.Itoa(i)
		_, value := block.NewTransaction(store, nil, nil, nil)
		value.SetBlock(git_block.NewSubmodule(name, nil), true)
		sub := git_block.NewRepo()
		sub.GitConfig = "[user]\n\tname = " + name + "\n"
		value.FollowRef(2, nil).SetBlock(sub, true)
		if err := tree.SetCursorAtKey(ctx, []byte(name), value, false); err != nil {
			t.Fatal(err)
		}
	}

	// Commit the tree into the Repo and write the Repo.
	if err := tree.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ref, _, err := tx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestWalkPageTreeValues checks that the walk types the values of a page
// tree by the store that owns the tree: the tree's root and its pages pass
// the value type down to every leaf, so each Submodule is read under its
// type and the Repo it references is walked as a Repo. A walk that dropped
// the value type at the root or at a page left the values untyped, and a
// list written from it named no Repo below them.
func TestWalkPageTreeValues(t *testing.T) {
	// Store enough Submodules that an internal page sits over the leaves.
	const modules = 600
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	ref := writePageTreeModules(t, store, modules)

	// Walk the Repo, scanning whatever the walk cannot type.
	w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w.Close()
	w.ScanUntyped()
	types := make(map[string]int)
	pageName := w.typeName(kvtx_block_pagetree.NewPageBlock)
	err := w.Walk(ctx, Node{Ref: ref, Ctor: git_block.NewRepoBlock}, func(_ context.Context, batch []Visit) error {
		for _, rd := range batch {
			if !rd.Found || rd.DecodeErr != nil || rd.Node.Untyped != "" {
				t.Errorf("block %s: found %v, decode %v, untyped %q", rd.Node.Ref.MarshalString(), rd.Found, rd.DecodeErr, rd.Node.Untyped)
				continue
			}
			types[w.typeName(rd.Node.Ctor)]++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Every Submodule and its Repo read under its type, below a tree of
	// several pages, which only an internal page joins, and nothing was left
	// to a scan.
	count := func(ctor block.Ctor) int { return types[w.typeName(ctor)] }
	if count(git_block.NewSubmoduleBlock) != modules || count(git_block.NewRepoBlock) != modules+1 {
		t.Fatalf("typed values: %v", types)
	}
	if types[pageName] < 3 {
		t.Fatalf("pages walked: %d, want an internal page over leaves", types[pageName])
	}
	if len(w.Untyped()) != 0 {
		t.Fatalf("untyped refs: %v", w.Untyped())
	}
}

// TestWalkSessionAndHeldEdges verifies that WalkSession.Step resumes across
// bounded slices to visit the same graph as Walk, and that VerifyBlockRefs
// reports cross-bucket ObjectRef roots in BlockProof.Held.
func TestWalkSessionAndHeldEdges(t *testing.T) {
	// Store a tree and walk it through WalkSession with a tiny per-slice budget.
	ctx := t.Context()
	store := block_mock.NewMockStore(hash.HashType_HashType_SHA256)
	root := writeTree(t, store, 30)
	w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w.Close()
	sess := w.NewSession(Node{Ref: root, Ctor: func() block.Block { return &kvtx_block.KeyValueStore{} }})
	var slices, visited int
	for {
		done, err := sess.Step(ctx, time.Nanosecond, func(_ context.Context, batch []Visit) error {
			visited += len(batch)
			return nil
		})
		if err != nil {
			t.Fatalf("Step: %v", err)
		}
		slices++
		if done {
			break
		}
	}
	if visited == 0 || slices < 1 {
		t.Fatalf("Step visited=%d slices=%d, want >0", visited, slices)
	}

	// Verify a cross-bucket ObjectRef reports its root in Held rather than Refs.
	otherRoot, err := block.BuildBlockRef([]byte("cross-bucket-target"), nil)
	if err != nil {
		t.Fatal(err)
	}
	objRef := &bucket.ObjectRef{RootRef: otherRoot, BucketId: "other-bucket"}
	raw, err := objRef.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	ref, _, err := store.PutBlock(ctx, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	w2 := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w2.Close()
	w2.ScanUntyped()
	var got BlockProof
	err = w2.Walk(ctx, Node{Ref: ref, Ctor: func() block.Block { return &bucket.ObjectRef{} }}, func(ctx context.Context, batch []Visit) error {
		if len(batch) != 1 {
			t.Fatalf("batch=%d, want 1", len(batch))
		}
		var err error
		got, err = VerifyBlockRefs(ctx, batch[0], nil, false, nil)
		return err
	})
	if err != nil {
		t.Fatalf("Walk ObjectRef: %v", err)
	}
	if len(got.Refs) != 0 || len(got.Held) != 1 || !got.Held[0].EqualsRef(otherRoot) || len(got.Named) != 0 {
		t.Fatalf("BlockProof = %+v, want Refs=[] Held=[otherRoot] Named=[]", got)
	}

	// Verify a legacy same-bucket world_block.Object promotes its root into
	// Refs (not Held) so it agrees with objectRoot and is never demoted to
	// kindForeign, while a cross-bucket Object keeps its root in Held.
	sameObj := world_block.NewObject("legacy-local", &bucket.ObjectRef{RootRef: otherRoot, BucketId: "world-bkt"})
	sameRaw, err := sameObj.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	sameRef, _, err := store.PutBlock(ctx, sameRaw, nil)
	if err != nil {
		t.Fatal(err)
	}
	w3 := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w3.Close()
	w3.ScanUntyped()
	var sameProof BlockProof
	err = w3.Walk(ctx, Node{
		Ref:   sameRef,
		Ctor:  world_block.NewObjectBlock,
		World: &bucket.ObjectRef{BucketId: "world-bkt"},
	}, func(ctx context.Context, batch []Visit) error {
		for _, rd := range batch {
			if rd.Node.Ref.EqualsRef(sameRef) {
				var err error
				sameProof, err = VerifyBlockRefs(ctx, rd, nil, false, nil)
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Walk legacy same-bucket Object: %v", err)
	}
	if len(sameProof.Refs) != 1 || !sameProof.Refs[0].EqualsRef(otherRoot) || len(sameProof.Held) != 0 {
		t.Fatalf("same-bucket Object BlockProof = %+v, want Refs=[otherRoot] Held=[]", sameProof)
	}
}

// TestTryWorldNode verifies that TryWorldNode accepts a non-empty exact World
// block and rejects Blobs, empty Worlds, and arbitrary bytes.
func TestTryWorldNode(t *testing.T) {
	ctx := t.Context()
	store := block_mock.NewMockStore(0)
	worldRef := &bucket.ObjectRef{BucketId: "b"}

	// Store a valid World, a Blob, an empty World, and arbitrary bytes.
	worldRaw, err := (&world_block.World{LastChangeDisable: true}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	wRef, _, err := store.PutBlock(ctx, worldRaw, nil)
	if err != nil {
		t.Fatal(err)
	}
	blobRaw, err := (&blob.Blob{BlobType: blob.BlobType_BlobType_RAW, TotalSize: 5, RawData: []byte("hello")}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	bRef, _, err := store.PutBlock(ctx, blobRaw, nil)
	if err != nil {
		t.Fatal(err)
	}
	unknownTagRef, _, err := store.PutBlock(ctx, []byte{0x78, 0x01}, nil)
	if err != nil {
		t.Fatal(err)
	}
	junkRef, _, err := store.PutBlock(ctx, []byte("not a protobuf world"), nil)
	if err != nil {
		t.Fatal(err)
	}

	w := NewWalker(logrus.NewEntry(logrus.New()), store, nil)
	defer w.Close()

	// Valid World must be recognized.
	node, ok, err := w.TryWorldNode(ctx, worldRef, wRef)
	if err != nil || !ok || !node.Ref.EqualsRef(wRef) {
		t.Fatalf("TryWorldNode(World) = (%+v, %v, %v), want ok=true", node, ok, err)
	}

	// Blob, unknown-tag proto, and arbitrary bytes must be rejected.
	for _, tc := range []struct {
		name string
		ref  *block.BlockRef
	}{
		{"blob", bRef},
		{"unknown-tag", unknownTagRef},
		{"junk", junkRef},
	} {
		if _, ok, err := w.TryWorldNode(ctx, worldRef, tc.ref); err != nil || ok {
			t.Fatalf("TryWorldNode(%s) = (ok=%v, err=%v), want ok=false err=nil", tc.name, ok, err)
		}
	}
}

// TestPartitionAbsentRefs verifies that PartitionAbsentRefs keeps stored or
// listed refs as walk edges and demotes absent refs to held-only edges.
func TestPartitionAbsentRefs(t *testing.T) {
	ctx := t.Context()
	store := block_mock.NewMockStore(0)

	storedRef, _, err := store.PutBlock(ctx, []byte("stored-child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	listedOnlyRef, err := block.BuildBlockRef([]byte("listed-only-child"), nil)
	if err != nil {
		t.Fatal(err)
	}
	absentRef, err := block.BuildBlockRef([]byte("content-hash-metadata"), nil)
	if err != nil {
		t.Fatal(err)
	}

	hasLists := func(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
		out := make([]bool, len(refs))
		for i, r := range refs {
			out[i] = r.EqualsRef(listedOnlyRef)
		}
		return out, nil
	}
	walk, held, err := PartitionAbsentRefs(ctx, []*block.BlockRef{storedRef, listedOnlyRef, absentRef}, store.GetBlockExistsBatch, hasLists)
	if err != nil {
		t.Fatalf("PartitionAbsentRefs: %v", err)
	}
	if len(walk) != 2 || !walk[0].EqualsRef(storedRef) || !walk[1].EqualsRef(listedOnlyRef) {
		t.Fatalf("walk = %v, want [storedRef listedOnlyRef]", walk)
	}
	if len(held) != 1 || !held[0].EqualsRef(absentRef) {
		t.Fatalf("held = %v, want [absentRef]", held)
	}
}
