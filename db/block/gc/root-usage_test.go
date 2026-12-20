package block_gc

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/hash"
)

// TestMeasureRoots measures roots that share blocks across and within
// buckets, with an absent child, an attested root, every reachable lease
// state, a refs set whose groups interleave, and an unreached orphan whose
// 21-byte key takes the graph's side map.
func TestMeasureRoots(t *testing.T) {
	// Name each block by a digest and give the stored ones sizes.
	ctx := t.Context()
	ref := func(b byte, ht hash.HashType) *block.BlockRef {
		return block.NewBlockRef(&hash.Hash{HashType: ht, Hash: bytes.Repeat([]byte{b}, ht.GetHashLen())})
	}
	sha := hash.HashType_HashType_SHA256
	pa, shared, onlyA, gone := ref(1, sha), ref(2, sha), ref(3, sha), ref(4, sha)
	pb, lower, cRoot := ref(5, sha), ref(6, sha), ref(7, sha)
	orphan := ref(8, hash.HashType_HashType_SHA1)
	sizes := []struct {
		ref  *block.BlockRef
		size uint64
	}{{orphan, 40}, {cRoot, 30}, {pb, 20}, {onlyA, 300000}, {shared, 1000}, {pa, 10}}
	stored := func(_ context.Context, fn func(*block.BlockRef, uint64) error) error {
		for _, s := range sizes {
			if err := fn(s.ref, s.size); err != nil {
				return err
			}
		}
		return nil
	}

	// Write the child lists, the leases and the roots.
	tx, err := store_kvtx_inmem.NewStore().NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	rec := NewRecords(tx, []byte("l/"))
	now := time.UnixMilli(1_000_000)
	held := func(r *block.BlockRef, lease string) *RootEntry {
		return &RootEntry{Target: &RootEntry_Held{Held: BlockKey(r)}, Lease: lease}
	}
	for _, err := range []error{
		rec.PutChildren(ctx, pa, []*block.BlockRef{shared, onlyA, gone}),
		rec.PutChildren(ctx, pb, []*block.BlockRef{shared}),
		rec.PutChildren(ctx, orphan, []*block.BlockRef{shared}),
		rec.StartLease(ctx, "live", now.UnixMilli()+1),
		rec.StartLease(ctx, "lapsed", now.UnixMilli()),
		rec.SetRoot(ctx, "a", "head", held(pa, "")),
		rec.SetRoot(ctx, "a", "pin", held(onlyA, "lapsed")),
		rec.SetRoot(ctx, "b", "head", held(pb, "live")),
		rec.SetRoot(ctx, "b", "base", &RootEntry{Target: &RootEntry_Attested{Attested: BlockKey(lower)}}),
		rec.SetRoot(ctx, "c", "x", held(cRoot, "unrecorded")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	// Measure the roots and three refs in two groups, interleaved so that
	// group x reaches the shared block again after group y has.
	refs := []UsageRef{{Label: "a parent", Group: "x", Ref: pa}, {Label: "shared", Group: "y", Ref: shared}, {Label: "b parent", Group: "x", Ref: pb}}
	u, err := MeasureRoots(ctx, rec, stored, refs, now)
	if err != nil {
		t.Fatal(err)
	}

	// Check each root, in bucket and name order.
	big := BlockBytes{1, 300000, 300000}
	wantRoots := []struct {
		bucket, name string
		lease        RootLease
		attested     bool
		tally        UsageTally
	}{
		{"a", "head", RootUnleased, false, UsageTally{Reached: BlockBytes{3, 301010, 300000}, Only: BlockBytes{1, 10, 0}, Absent: 1}},
		{"a", "pin", RootLeaseLapsed, false, UsageTally{Reached: big}},
		{"b", "base", RootUnleased, true, UsageTally{}},
		{"b", "head", RootLeaseLive, false, UsageTally{Reached: BlockBytes{2, 1020, 0}, Only: BlockBytes{1, 20, 0}}},
		{"c", "x", RootLeaseMissing, false, UsageTally{Reached: BlockBytes{1, 30, 0}, Only: BlockBytes{1, 30, 0}}},
	}
	if len(u.Roots) != len(wantRoots) {
		t.Fatalf("measured %d roots, want %d", len(u.Roots), len(wantRoots))
	}
	for i, want := range wantRoots {
		got := u.Roots[i]
		if got.BucketID != want.bucket || got.Name != want.name || got.LeaseState != want.lease || got.Attested != want.attested {
			t.Fatalf("root %d is %s/%s lease %v attested %v, want %+v", i, got.BucketID, got.Name, got.LeaseState, got.Attested, want)
		}
		if got.Tally != want.tally {
			t.Fatalf("root %s/%s tallied %+v, want %+v", want.bucket, want.name, got.Tally, want.tally)
		}
	}

	// Check the buckets, the refs and the totals.
	wantBuckets := []UsageBucket{
		{"a", 2, UsageTally{Reached: BlockBytes{3, 301010, 300000}, Only: BlockBytes{2, 300010, 300000}, Absent: 1}},
		{"b", 2, UsageTally{Reached: BlockBytes{2, 1020, 0}, Only: BlockBytes{1, 20, 0}}},
		{"c", 1, UsageTally{Reached: BlockBytes{1, 30, 0}, Only: BlockBytes{1, 30, 0}}},
	}
	if len(u.Buckets) != len(wantBuckets) {
		t.Fatalf("measured %d buckets, want %d", len(u.Buckets), len(wantBuckets))
	}
	for i, want := range wantBuckets {
		if u.Buckets[i] != want {
			t.Fatalf("bucket %d is %+v, want %+v", i, u.Buckets[i], want)
		}
	}
	if got, want := u.Refs[0].Tally, (UsageTally{Reached: BlockBytes{3, 301010, 300000}, Only: BlockBytes{2, 300010, 300000}, Absent: 1}); got != want {
		t.Fatalf("ref a parent tallied %+v, want %+v", got, want)
	}
	if got, want := u.Refs[1].Tally, (UsageTally{Reached: BlockBytes{1, 1000, 0}}); got != want {
		t.Fatalf("ref shared tallied %+v, want %+v", got, want)
	}
	if got, want := u.Refs[2].Tally, (UsageTally{Reached: BlockBytes{2, 1020, 0}, Only: BlockBytes{1, 20, 0}}); got != want {
		t.Fatalf("ref b parent tallied %+v, want %+v", got, want)
	}
	wantGroups := []UsageRefGroup{
		{"x", 2, UsageTally{Reached: BlockBytes{4, 301030, 300000}, Only: BlockBytes{3, 300030, 300000}, Absent: 1}},
		{"y", 1, UsageTally{Reached: BlockBytes{1, 1000, 0}}},
	}
	if len(u.RefGroups) != len(wantGroups) {
		t.Fatalf("measured %d ref groups, want %d", len(u.RefGroups), len(wantGroups))
	}
	for i, want := range wantGroups {
		if u.RefGroups[i] != want {
			t.Fatalf("ref group %d is %+v, want %+v", i, u.RefGroups[i], want)
		}
	}
	refsTotal := BlockBytes{4, 301030, 300000}
	if got, want := u.RefsTotal, (UsageTally{Reached: refsTotal, Only: refsTotal, Absent: 1}); got != want {
		t.Fatalf("the refs together tallied %+v, want %+v", got, want)
	}
	wantTotals := RootUsage{
		Stored:          BlockBytes{6, 301100, 300000},
		Reached:         BlockBytes{5, 301060, 300000},
		Shared:          BlockBytes{1, 1000, 0},
		Unreached:       BlockBytes{1, 40, 0},
		UnreachedListed: 1,
		Absent:          1,
		Lists:           3,
		Edges:           5,
	}
	gotTotals := *u
	gotTotals.Roots, gotTotals.Buckets, gotTotals.Refs, gotTotals.RefGroups = nil, nil, nil, nil
	if gotTotals.Stored != wantTotals.Stored || gotTotals.Reached != wantTotals.Reached || gotTotals.Shared != wantTotals.Shared ||
		gotTotals.Unreached != wantTotals.Unreached || gotTotals.UnreachedListed != wantTotals.UnreachedListed ||
		gotTotals.Absent != wantTotals.Absent || gotTotals.Lists != wantTotals.Lists || gotTotals.Edges != wantTotals.Edges {
		t.Fatalf("totals are %+v, want %+v", gotTotals, wantTotals)
	}
}
