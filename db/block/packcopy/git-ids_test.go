package packcopy

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// offlineSource reports each block it lacks as unavailable, as a Space does
// while no peer is online to ask.
type offlineSource struct {
	mapSource
}

// GetStoredBlock returns the block, or that it may exist elsewhere.
func (o offlineSource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	stored, err := o.mapSource.GetStoredBlock(ctx, ref)
	if stored == nil && err == nil {
		return nil, errors.Wrap(block.ErrUnavailable, ref.MarshalString())
	}
	return stored, err
}

// TestCopyGitObjectIDs checks that a copy drops a Git object ID from a child
// list when the block's decoded bytes do not name it as a ref, with no peer
// online to ask. Every other SHA-1 ref is a block like any other: it is copied,
// or it is a hole.
func TestCopyGitObjectIDs(t *testing.T) {
	// Make an ID that names no block, and blocks under SHA-1 refs.
	gitID := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA1, bytes.Repeat([]byte{0x11}, 20)))
	sha1Block := func(name string, kids ...any) *typedBlock {
		b := newTypedBlock(t, name, kids...)
		ref, err := block.BuildBlockRef(b.data, &block.PutOpts{HashType: hash.HashType_HashType_SHA1})
		if err != nil {
			t.Fatal(err)
		}
		b.ref = ref
		return b
	}
	leaf := newTypedBlock(t, "leaf")
	lost := newTypedBlock(t, "lost")
	lostSHA1 := sha1Block("lost under sha-1")
	storedSHA1 := sha1Block("stored under sha-1", "leaf", leaf)

	// Build a graph around each case. extra names the blocks whose recorded list
	// also holds gitID.
	shared := newTypedBlock(t, "shared", "leaf", leaf)
	other := newTypedBlock(t, "other", "leaf", leaf)
	parents := newTypedBlock(t, "parents", "node", shared, "node", other)
	beside := newTypedBlock(t, "beside", "leaf", lost)
	untyped := newTypedBlock(t, "untyped")
	opaque := newTypedBlock(t, "opaque", "-", untyped)
	names := newTypedBlock(t, "names", "leaf", lostSHA1)
	keeps := newTypedBlock(t, "keeps", "node", storedSHA1)

	for _, tc := range []struct {
		name   string
		blocks []*typedBlock
		extra  []*typedBlock
		holes  map[string]string
	}{
		{"two parents list the ID", []*typedBlock{parents, shared, other, leaf}, []*typedBlock{shared, other}, nil},
		{"a block is lost beside it", []*typedBlock{beside}, []*typedBlock{beside}, map[string]string{lost.ref.MarshalString(): ReasonMissing}},
		{"no type decodes the parent", []*typedBlock{opaque, untyped}, []*typedBlock{untyped}, map[string]string{gitID.MarshalString(): ReasonMissing}},
		{"the bytes name a lost SHA-1 block", []*typedBlock{names}, []*typedBlock{names}, map[string]string{lostSHA1.ref.MarshalString(): ReasonMissing}},
		{"the bytes name a stored SHA-1 block", []*typedBlock{keeps, storedSHA1, leaf}, []*typedBlock{keeps}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Store the blocks, with the ID in the lists that an old scan made.
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			src := offlineSource{mapSource: mapSource{}}
			for _, b := range tc.blocks {
				src.mapSource[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data, Refs: b.refs, RefsSource: block.RefsAsserted}
			}
			for _, b := range tc.extra {
				stored := src.mapSource[b.ref.MarshalString()]
				stored.Refs = append([]*block.BlockRef{gitID}, b.refs...)
			}

			// Copy from the first block.
			_, client := s3test.New(t)
			target := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
			defer target.Close()
			holes := &holeList{reasons: make(map[string]string)}
			result, err := Copy(ctx, &Options{
				Roots:   []*block.BlockRef{tc.blocks[0].ref},
				Target:  target,
				Sources: []Source{src},
				Proofs:  store_kvtx_inmem.NewStore(),
				Holes:   holes.add,
				Typer:   lineTyper{root: "node"},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(holes.reasons, tc.holes) || result.Complete != (len(tc.holes) == 0) {
				t.Fatalf("complete %v with holes %v, want %v", result.Complete, holes.reasons, tc.holes)
			}
			if !result.Complete {
				return
			}

			// A complete copy holds every block, each listing its true refs.
			for _, b := range tc.blocks {
				got, err := target.GetStoredBlock(ctx, b.ref)
				if err != nil || got == nil || !sameRefs(got.Refs, b.refs) {
					t.Fatalf("copied %q = %v, %v, want refs %v", b.data, got, err, b.refs)
				}
			}
		})
	}
}

// TestCopyGitObjectIDsRetry checks that a copy completes over a target that an
// older copy left holding the parent with its old list, and that the target then
// lacks only the ID of what that list names.
func TestCopyGitObjectIDsRetry(t *testing.T) {
	// Store a parent whose recorded list also holds a Git object ID.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	gitID := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA1, bytes.Repeat([]byte{0x11}, 20)))
	leaf := newTypedBlock(t, "leaf")
	parent := newTypedBlock(t, "parent", "leaf", leaf)
	listed := []*block.BlockRef{gitID, leaf.ref}
	src := offlineSource{mapSource: mapSource{
		leaf.ref.MarshalString():   {Data: leaf.data, RefsSource: block.RefsAsserted},
		parent.ref.MarshalString(): {Data: parent.data, Refs: listed, RefsSource: block.RefsAsserted},
	}}

	// Write the parent alone, as a pass that stopped at a hole may.
	_, client := s3test.New(t)
	target := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	if _, err := target.PutBlockBatch(ctx, []*block.PutBatchEntry{{Ref: parent.ref, Data: parent.data, Refs: listed, RefsKnown: true}}); err != nil {
		t.Fatal(err)
	}

	// Copy again. The held parent is walked by its true refs.
	holes := &holeList{reasons: make(map[string]string)}
	result, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{parent.ref},
		Target:  target,
		Sources: []Source{src},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes:   holes.add,
		Typer:   lineTyper{root: "node"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Complete || result.Held != 1 || len(holes.reasons) != 0 {
		t.Fatalf("retry = %+v with holes %v", result, holes.reasons)
	}

	// Ask the target for what the held parent's list names.
	held, err := target.LocateBlocks(ctx, listed)
	if err != nil || !slices.Equal(held, []bool{false, true}) {
		t.Fatalf("located %v, %v, want only the leaf", held, err)
	}
}

// TestFetchCountsShortLists checks that a fetch counts a recorded list that
// lacks a child as short, also when it drops a Git object ID from that list, and
// counts no list that only held such an ID.
func TestFetchCountsShortLists(t *testing.T) {
	gitID := block.NewBlockRef(hash.NewHash(hash.HashType_HashType_SHA1, bytes.Repeat([]byte{0x11}, 20)))
	leaf := newTypedBlock(t, "leaf")
	parent := newTypedBlock(t, "parent", "leaf", leaf)
	for _, tc := range []struct {
		name   string
		listed []*block.BlockRef
		short  uint64
	}{
		{"lacks a child", []*block.BlockRef{gitID}, 1},
		{"lists the child", []*block.BlockRef{gitID, leaf.ref}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fetcher{opts: &FetchOptions{Typer: lineTyper{root: "node"}}}
			r := newFetchRead([]*fetchRow{{ref: parent.ref, typ: "node"}})
			if err := f.decode(t.Context(), r, 0, &block.StoredBlock{Data: parent.data, Refs: tc.listed, RefsSource: block.RefsAsserted}); err != nil {
				t.Fatal(err)
			}
			if r.short != tc.short {
				t.Fatalf("short = %d, want %d", r.short, tc.short)
			}
		})
	}
}
