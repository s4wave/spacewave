package block_gc

import (
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// TestLandPeerHeldLeavesFrontUnchanged checks how Land records an absent
// child of a block whose writer declares its children held by peers
// (block.PutBatchEntry.PeerHeld), as the Space replay payloads root declares
// another device's payloads. A declared child lands held by peers, off the
// settle front, so the collector flips while no peer serves it. The rollback
// switch (PutHold.IgnorePeerHeld) and an undeclared writer land it pending
// on the front, which holds the flip until a put stores it. The first
// naming Land takes wins, across transactions and in entry order within one
// batch: a child named pending first stays pending when a declaring block
// names it, and one named held by peers first stays so when an undeclared
// writer names it, which is safe only while no writer here owes a block a
// declaring writer names (AbsentPolicy.tla). A put of the child clears
// either record, and the collector then flips in every case.
func TestLandPeerHeldLeavesFrontUnchanged(t *testing.T) {
	type namer struct {
		label string
		peer  bool
	}
	cases := []struct {
		name   string
		namers []namer
		batch  bool
		ignore bool
		peer   bool
	}{
		{name: "declared", namers: []namer{{"set", true}}, peer: true},
		{name: "rollback", namers: []namer{{"set", true}}, ignore: true},
		{name: "undeclared", namers: []namer{{"world", false}}},
		{name: "declared then undeclared", namers: []namer{{"set", true}, {"world", false}}, peer: true},
		{name: "undeclared then declared", namers: []namer{{"world", false}, {"set", true}}},
		{name: "declared then undeclared in one batch", namers: []namer{{"set", true}, {"world", false}}, batch: true, peer: true},
		{name: "undeclared then declared in one batch", namers: []namer{{"world", false}, {"set", true}}, batch: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newHeldTestStore()
			now := time.Now()
			puts := PutHold{DefaultAbsent: AbsentPending, IgnorePeerHeld: tc.ignore}

			// Seed an adopted Open format 13 store that frees.
			if err := st.Update(ctx, func(rec *Records, _ block.StoreOps) error {
				return rec.SetState(ctx, &LivenessState{
					Adoption:                   Adoption_ADOPTION_ADOPTED,
					AdoptAtUnixMilli:           now.Add(-time.Hour).UnixMilli(),
					Generation:                 Generation_GENERATION_OPEN,
					GenerationVerifierRevision: ListVerifierRevision,
					Frees:                      true,
					OpenEpoch:                  1,
					HeldUpgrade:                &HeldUpgrade{Done: true, Generation: Generation_GENERATION_OPEN},
				})
			}); err != nil {
				t.Fatal(err)
			}

			// Land each namer under its own root, naming the absent child,
			// each in its own transaction or all in one batch in order.
			childData := []byte("peer-held-child")
			child, err := block.BuildBlockRef(childData, nil)
			if err != nil {
				t.Fatal(err)
			}
			land := func(entries []*block.PutBatchEntry, roots []block.NamedRoot) {
				t.Helper()
				if err := st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
					_, err := Land(ctx, rec, blocks, now.Add(-time.Hour), entries, puts,
						BucketRoots{BucketID: "b", Roots: roots})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			var entries []*block.PutBatchEntry
			var roots []block.NamedRoot
			for _, n := range tc.namers {
				data := []byte("peer-held-" + n.label)
				ref, err := block.BuildBlockRef(data, nil)
				if err != nil {
					t.Fatal(err)
				}
				entry := &block.PutBatchEntry{Ref: ref, Data: data, Refs: []*block.BlockRef{child}, RefsKnown: true, PeerHeld: n.peer}
				root := block.NamedRoot{Name: n.label, Ref: ref}
				if !tc.batch {
					land([]*block.PutBatchEntry{entry}, []block.NamedRoot{root})
					continue
				}
				entries, roots = append(entries, entry), append(roots, root)
			}
			if tc.batch {
				land(entries, roots)
			}

			// The child is held by peers off the front, or pending on it.
			key := BlockKey(child)
			if err := st.View(ctx, func(rec *Records) error {
				val, peer, err := rec.tx.Get(ctx, rec.key(kindPeer, key))
				if err != nil {
					return err
				}
				pending, err := rec.tx.Exists(ctx, rec.key(kindPending, key))
				if err != nil {
					return err
				}
				fronted, err := rec.tx.Exists(ctx, rec.key(kindFront, key))
				if err != nil {
					return err
				}
				if peer != tc.peer || len(val) != 0 || pending == tc.peer || fronted == tc.peer {
					t.Fatalf("child records: peer %v %q, pending %v, front %v; want held by peers %v", peer, val, pending, fronted, tc.peer)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// The collector flips only past a child held by peers.
			col := NewCollector(st, CollectorOptions{
				Frees: true,
				Grace: time.Millisecond,
				Now:   func() time.Time { return now },
			})
			collect := func() bool {
				t.Helper()
				var flipped bool
				for range 12 {
					now = now.Add(time.Second)
					res, err := col.Collect(ctx)
					if err != nil {
						t.Fatal(err)
					}
					flipped = flipped || res.Flipped
				}
				return flipped
			}
			if flipped := collect(); flipped != tc.peer {
				t.Fatalf("flipped %v with the child absent, want %v", flipped, tc.peer)
			}

			// A put of the child clears its record, and the collector flips.
			put := &block.PutBatchEntry{Ref: child, Data: childData, RefsKnown: true}
			if err := st.Update(ctx, func(rec *Records, blocks block.StoreOps) error {
				_, err := Land(ctx, rec, blocks, now, []*block.PutBatchEntry{put}, puts)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.View(ctx, func(rec *Records) error {
				for _, kind := range []byte{kindPeer, kindPending} {
					if has, err := rec.tx.Exists(ctx, rec.key(kind, key)); err != nil || has {
						t.Fatalf("record %q after the put: %v, %v", kind, has, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if !tc.peer && !collect() {
				t.Fatal("no flip after the put stored the pending child")
			}
		})
	}
}
