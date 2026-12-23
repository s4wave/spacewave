package packcopy

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// lineTyper types blocks whose bytes list their children, one "type ref" line
// after the first. A "held" line names a held-only ref. Type "node" decodes,
// type "leaf" holds no refs, and any other type does not decode.
type lineTyper struct {
	// root is the root's type.
	root string
}

// RootType returns the root's type.
func (l lineTyper) RootType(*block.BlockRef) any { return l.root }

// Decode reads the child lines of a "node" block.
func (lineTyper) Decode(_ context.Context, typ any, _ *block.BlockRef, data []byte) (Decoded, bool, error) {
	switch typ {
	case "leaf":
		return Decoded{}, true, nil
	case "node":
	default:
		return Decoded{}, false, nil
	}
	lines := strings.Split(string(data), "\n")
	var out Decoded
	for _, line := range lines[1:] {
		kind, b58, _ := strings.Cut(line, " ")
		ref, err := block.UnmarshalBlockRefB58(b58)
		if err != nil {
			return Decoded{}, false, err
		}
		if kind == "held" {
			out.Held = append(out.Held, ref)
			continue
		}
		var t any
		if kind != "-" {
			t = kind
		}
		out.Refs = append(out.Refs, TypedRef{Ref: ref, Type: t})
	}
	return out, true, nil
}

// mapSource serves stored blocks from a map.
type mapSource map[string]*block.StoredBlock

// GetStoredBlock returns the block, or nil.
func (m mapSource) GetStoredBlock(_ context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return m[ref.MarshalString()], nil
}

// typedBlock is a test block whose bytes identify its typed children.
type typedBlock struct {
	ref  *block.BlockRef
	data []byte
	refs []*block.BlockRef
}

// newTypedBlock builds a block identifying each child with its type, "-" for
// none.
func newTypedBlock(t *testing.T, name string, kids ...any) *typedBlock {
	t.Helper()
	b := &typedBlock{}
	text := name
	for i := 0; i < len(kids); i += 2 {
		child := kids[i+1].(*typedBlock)
		text += "\n" + kids[i].(string) + " " + child.ref.MarshalString()
		b.refs = append(b.refs, child.ref)
	}
	b.data = []byte(text)
	ref, err := block.BuildBlockRef(b.data, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.ref = ref
	return b
}

// TestCopyTyped copies blocks whose source lacks their refs by decoding them
// by type: a typed block yields its refs and its children's types, a type
// that does not decode leaves a hole, and an untyped block keeps the old hole.
func TestCopyTyped(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Build the graph. Only root's refs are known to the source.
	leaf := newTypedBlock(t, "leaf")
	deep := newTypedBlock(t, "deep", "leaf", leaf)
	typed := newTypedBlock(t, "typed", "node", deep)
	opaque := newTypedBlock(t, "opaque", "leaf", leaf)
	untyped := newTypedBlock(t, "untyped")
	root := newTypedBlock(t, "root", "node", typed, "blob", opaque, "-", untyped)
	src := mapSource{}
	for _, b := range []*typedBlock{leaf, deep, typed, opaque, untyped} {
		src[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data}
	}
	src[root.ref.MarshalString()] = &block.StoredBlock{Data: root.data, Refs: root.refs, RefsSource: block.RefsAsserted}
	// deep's store knows its refs, but its leaf child is typed only by deep.
	src[deep.ref.MarshalString()] = &block.StoredBlock{Data: deep.data, Refs: deep.refs, RefsSource: block.RefsAsserted}

	// Copy with the typer.
	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	holes := &holeList{reasons: make(map[string]string)}
	result, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{root.ref},
		Target:  target,
		Sources: []Source{src},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes:   holes.add,
		Typer:   lineTyper{root: "node"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// The typed subtree is copied with its decoded refs. The others are
	// holes.
	want := map[string]string{
		opaque.ref.MarshalString():  ReasonUndecodable,
		untyped.ref.MarshalString(): ReasonRefsUnknown,
	}
	if len(holes.reasons) != len(want) {
		t.Fatalf("holes %v, want %v", holes.reasons, want)
	}
	for k, reason := range want {
		if holes.reasons[k] != reason {
			t.Fatalf("hole %s is %q, want %q", k, holes.reasons[k], reason)
		}
	}
	if result.Complete || result.Read != 4 {
		t.Fatalf("result %+v, want 4 read and incomplete", result)
	}
	stored, err := target.GetStoredBlock(ctx, typed.ref)
	if err != nil || stored == nil || !stored.RefsSource.Recorded() || len(stored.Refs) != 1 || !stored.Refs[0].EqualsRef(deep.ref) {
		t.Fatalf("typed block stored as %v, %v", stored, err)
	}
}

// TestCopyTypedKeepsHeldRefs checks that a block the copy decoded is written
// with its held-only ref, whether its source knows no refs or lists all but the
// held one, and that the copy does not follow it.
func TestCopyTypedKeepsHeldRefs(t *testing.T) {
	t.Run("unknown", func(t *testing.T) { checkCopyHeldRefs(t, block.RefsUnknown) })
	t.Run("listed", func(t *testing.T) { checkCopyHeldRefs(t, block.RefsListed) })
}

// checkCopyHeldRefs copies a root whose source says rootRefs of its refs.
func checkCopyHeldRefs(t *testing.T, rootRefs block.RefsSource) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	le := logrus.NewEntry(logrus.New())

	// Build a root that holds another bucket's root, which the source lacks.
	leaf := newTypedBlock(t, "leaf")
	other := newTypedBlock(t, "other")
	root := newTypedBlock(t, "root", "leaf", leaf, "held", other)
	src := mapSource{}
	for _, b := range []*typedBlock{leaf, root} {
		src[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data}
	}
	if rootRefs.Recorded() {
		src[root.ref.MarshalString()] = &block.StoredBlock{Data: root.data, Refs: []*block.BlockRef{leaf.ref}, RefsSource: rootRefs}
	}

	// Copy with the typer, taking the root's written entry.
	var got *block.PutBatchEntry
	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	result, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{root.ref},
		Target:  target,
		Sources: []Source{src},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes:   func(*block.BlockRef, string) error { return nil },
		Typer:   lineTyper{root: "node"},
		BeforeWrite: func(_ context.Context, batch []*block.PutBatchEntry) error {
			for _, entry := range batch {
				if entry.Ref.EqualVT(root.ref) {
					got = entry
				}
			}
			return nil
		},
	})
	if err != nil || !result.Complete || result.Written != 2 {
		t.Fatalf("copy: %+v, %v; want 2 blocks written with no hole", result, err)
	}

	// The root's entry names both, apart.
	if got == nil || len(got.Refs) != 1 || !got.Refs[0].EqualVT(leaf.ref) || len(got.HeldRefs) != 1 || !got.HeldRefs[0].EqualVT(other.ref) {
		t.Fatalf("root written as %v, want the leaf as a ref and the other root held", got)
	}
}

// TestCopyFollowsRefsItsSourceLost checks that a copy follows and records a ref
// the block's bytes name and its source's list lacks.
func TestCopyFollowsRefsItsSourceLost(t *testing.T) {
	// List one of the root's two leaves.
	leaf, lost := newTypedBlock(t, "leaf"), newTypedBlock(t, "lost")
	root := newTypedBlock(t, "root", "leaf", leaf, "leaf", lost)
	src := mapSource{root.ref.MarshalString(): {Data: root.data, Refs: root.refs[:1], RefsSource: block.RefsListed}}
	for _, b := range []*typedBlock{leaf, lost} {
		src[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data, RefsSource: block.RefsListed}
	}

	// Copy it, and read the root back.
	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	result, err := Copy(t.Context(), &Options{
		Roots:   []*block.BlockRef{root.ref},
		Target:  target,
		Sources: []Source{src},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes:   func(*block.BlockRef, string) error { return nil },
		Typer:   lineTyper{root: "node"},
	})
	if err != nil || !result.Complete || result.Written != 3 {
		t.Fatalf("copy: %+v, %v; want all 3 blocks", result, err)
	}
	if stored, err := target.GetStoredBlock(t.Context(), root.ref); err != nil || stored == nil || len(stored.Refs) != 2 {
		t.Fatalf("root stored as %v, %v; want both refs", stored, err)
	}
}
