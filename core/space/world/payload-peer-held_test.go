package space_world

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_kvtxinmem "github.com/s4wave/spacewave/db/volume/kvtxinmem"
)

// TestPayloadsHoldAbsentPayloadOffFront holds a payload the Volume lacks, as
// replay and Hold hold one another device wrote, through the payload set of
// an adapter over a format 13 Volume that frees (payload-hold.go invariant
// 8), as the Mac's Volume is. The Volume records it held by peers, off the
// settle front, so it flips without it and frees a block nothing holds. With
// the store's rollback switch it lands pending on the front, which holds the
// flip and keeps that block stored, as before the declaration. A local writer's append, which
// requires its payloads held, refuses an absent payload in both, so only
// another device's payload lands held by peers.
func TestPayloadsHoldAbsentPayloadOffFront(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		t.Run("rollback="+strconv.FormatBool(rollback), func(t *testing.T) {
			ctx := t.Context()
			a, vol := openVolumeAdapter(t, 1<<20, &volume_kvtxinmem.Config{
				VolumeConfig: &volume_controller.Config{GcIntervalDur: "1h"},
				StoreConfig: &store_kvtx.Config{
					CollectorFrees:           true,
					CollectorGraceDur:        "1ms",
					StampHeldFormat:          true,
					CollectorPeerHeldPending: rollback,
				},
			}, nil)
			absent := func(label string) *block.BlockRef {
				t.Helper()
				ref, err := block.BuildBlockRef([]byte(label), nil)
				if err != nil {
					t.Fatal(err)
				}
				return ref
			}

			// A local writer's append of a payload the Volume lacks is
			// refused and moves nothing.
			local := absent("local payload")
			if err := a.addPayloads(ctx, []*block.BlockRef{local}, true); !errors.Is(err, block.ErrRootNotHeld) {
				t.Fatalf("local append of an absent payload = %v, want ErrRootNotHeld", err)
			}
			if a.payloads.holds(local) {
				t.Fatal("the refused append left the payload in the set")
			}

			// Hold another device's payload, which no peer serves here.
			remote := absent("remote payload")
			if err := a.addPayloads(ctx, []*block.BlockRef{remote}, false); err != nil {
				t.Fatal(err)
			}

			// The audit finds it held by peers, or owed by the settle front
			// under the rollback.
			res, err := vol.Audit(ctx)
			if err != nil {
				t.Fatal(err)
			}
			peer := slices.ContainsFunc(res.PeerRefs, remote.EqualsRef)
			owed := slices.ContainsFunc(res.OwedRefs, remote.EqualsRef)
			if peer == rollback || owed != rollback {
				t.Fatalf("audit: held by peers %v, owed %v; want owed %v", peer, owed, rollback)
			}

			// Store a block nothing holds, as a released stage leaves one,
			// and a tick that lands the stage's downs.
			store := a.pages.StoreOps
			garbage := &block.PutBatchEntry{Data: []byte("garbage"), RefsKnown: true}
			tick := &block.PutBatchEntry{Data: []byte("tick"), RefsKnown: true}
			for _, e := range []*block.PutBatchEntry{garbage, tick} {
				if e.Ref, err = block.BuildBlockRef(e.Data, nil); err != nil {
					t.Fatal(err)
				}
			}
			putUnheld(t, store, garbage)
			putUnheld(t, store, tick)

			// The collector flips past a payload held by peers and frees the
			// block. A pending payload holds the flip at the front, so the
			// block stays stored.
			var fronted bool
			for range 8 {
				time.Sleep(5 * time.Millisecond)
				for range 16 {
					res, err := vol.Collect(ctx)
					if err != nil {
						t.Fatal(err)
					}
					fronted = fronted || res.FlipHold == block_gc.FlipHoldFront
					if !res.More {
						break
					}
				}
			}
			_, stored, err := store.GetBlock(ctx, garbage.Ref)
			if err != nil {
				t.Fatal(err)
			}
			if stored != rollback || fronted != rollback {
				t.Fatalf("unheld block stored %v, flip held at the front %v; want %v", stored, fronted, rollback)
			}
		})
	}
}
