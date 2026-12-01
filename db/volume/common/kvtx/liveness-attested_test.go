package kvtx

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/s4wave/spacewave/net/hash"
)

// attestedRootsEnv is the environment variable that turns attested roots on.
const attestedRootsEnv = "SPACEWAVE_ATTESTED_ROOTS"

// rootedVolume presents a Volume's own roots as a store that holds roots, as a
// writable bucket handle does, so an overlay over it moves roots on it.
type rootedVolume struct {
	*Volume
}

// HoldsRoots reports that the Volume holds roots.
func (r rootedVolume) HoldsRoots() bool { return r.Volume.HoldsRoots() }

// PinRoot pins ref on the Volume.
func (r rootedVolume) PinRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	return r.PinBucketRoot(ctx, ref)
}

// OpenStage writes through the Volume: these tests write no stage.
func (r rootedVolume) OpenStage(context.Context) (block.StoreOps, func(), error) {
	return r, func() {}, nil
}

// ReleaseRoots releases nothing, since the Volume's own writes hold nothing.
func (r rootedVolume) ReleaseRoots(context.Context, []*block.BlockRef) error { return nil }

// attestQueueID is the ID of the object store that holds attestGate's queue.
const attestQueueID = "test/attest-queue"

// attestPendingKey is the key a marked write sets in attestGate's queue.
var attestPendingKey = []byte("pending")

// attestGate stands in for an upload queue: a marked write records a pending
// upload in the write's transaction, and the gate is settled while *settled
// holds and no upload is pending.
type attestGate struct {
	// settled reports that the uploads the queue does not record settled.
	settled *bool
}

// MarkerStoreID returns the queue's object store.
func (attestGate) MarkerStoreID() string { return attestQueueID }

// MarkBlocks records a pending upload.
func (attestGate) MarkBlocks(ctx context.Context, tx kvtx.Tx, _ []kvtx.BlockMark) (func(), error) {
	return nil, tx.Set(ctx, attestPendingKey, []byte{1})
}

// AttestSettled reports *settled and no pending upload.
func (g attestGate) AttestSettled(ctx context.Context, tx kvtx.Tx) (bool, error) {
	if !*g.settled {
		return false, nil
	}
	_, pending, err := tx.Get(ctx, attestPendingKey)
	return !pending, err
}

// BeginWrite counts nothing: the stand-in queue records every write in its
// transaction.
func (attestGate) BeginWrite() func() { return func() {} }

// newAttestOverlay returns a write-cache overlay with v as its cache over an
// empty in-memory backing store, as a cloud Space layers its local cache, and
// that backing store. Its writes to v carry an attestGate over *settled, which
// the overlay also reads before it attests.
func newAttestOverlay(t *testing.T, v *Volume, settled *bool) (*block.StoreOverlay, block.StoreOps) {
	t.Helper()
	overlay, backing, _ := newGatedOverlay(t, v, settled, func(context.Context) (bool, error) { return *settled, nil })
	return overlay, backing
}

// newGatedOverlay returns newAttestOverlay's overlay with read as the
// overlay's gate read, its backing store, and its upper store over v.
func newGatedOverlay(t *testing.T, v *Volume, settled *bool, read func(context.Context) (bool, error)) (*block.StoreOverlay, block.StoreOps, block.StoreOps) {
	t.Helper()
	backing := block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), hash.HashType_HashType_BLAKE3)
	unmarked := func(context.Context, []block_store_writeback.Mark) error {
		return errors.New("write reached no Volume transaction")
	}
	upper := block_store_writeback.NewTxMarkingStore(rootedVolume{v}, attestGate{settled: settled}, unmarked)
	return block.NewWriteCacheOverlay(t.Context(), nil, backing, upper, read), backing, upper
}

// drainAttestQueue clears the pending upload of v's attestGate queue, as an
// upload that empties the queue does.
func drainAttestQueue(t *testing.T, v *Volume) {
	t.Helper()
	ctx := t.Context()
	queue, release, err := v.AccessObjectStore(ctx, attestQueueID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx, err := queue.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := tx.Delete(ctx, attestPendingKey); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// putBacking stores the named blocks of tr in the backing store only.
func putBacking(t *testing.T, backing block.StoreOps, tr testTree, names ...string) {
	t.Helper()
	if _, err := backing.PutBlockBatch(t.Context(), tr.entries(names...)); err != nil {
		t.Fatal(err)
	}
}

// requireRoot requires the Volume's own root name to name want, or none when
// want is nil.
func requireRoot(t *testing.T, v *Volume, name string, want *block.BlockRef) {
	t.Helper()
	got, err := v.GetRoot(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	if !block_gc.SameRef(got, want) {
		t.Fatalf("root %q names %v, want %v", name, got, want)
	}
}

// testLivenessAttested checks roots attested on blocks only the backing store
// of a write-cache overlay holds: they land and move like held roots, and the
// collector frees and keeps nothing on their account.
func testLivenessAttested(t *testing.T) {
	t.Helper()

	t.Run("attested roots off by default", func(t *testing.T) {
		// Without the switch, a move onto a block only the backing store
		// holds is refused, as before attested roots.
		t.Setenv(attestedRootsEnv, "")
		v, _ := newLivenessVolume(t, true)
		settled := true
		overlay, backing := newAttestOverlay(t, v, &settled)
		tr := testTree{}
		w := tr.add(t, "W")
		putBacking(t, backing, tr, "W")
		err := overlay.SetRoots(t.Context(), nil, []block.NamedRoot{{Name: "replay-base", Ref: w}})
		if !errors.Is(err, block.ErrNotFound) {
			t.Fatalf("move onto a backing block returned %v, want ErrNotFound", err)
		}
		requireRoot(t, v, "replay-base", nil)
	})

	t.Run("move onto a backing block and compare from it", func(t *testing.T) {
		// A trim moves replay-base onto a World only the backing store
		// holds. The move lands attested, and the next compare-and-swap
		// from that Previous lands, onto a second backing World and then
		// onto a block the cache stores in the same change.
		t.Setenv(attestedRootsEnv, "on")
		v, clk := newLivenessVolume(t, true)
		ctx := t.Context()
		settled := true
		overlay, backing := newAttestOverlay(t, v, &settled)
		tr := testTree{}
		w1, w2 := tr.add(t, "W1"), tr.add(t, "W2")
		putBacking(t, backing, tr, "W1", "W2")

		// While the gate reports a written block not yet in the backing
		// store, the move is refused.
		settled = false
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "replay-base", Ref: w1}}); !errors.Is(err, block.ErrNotFound) {
			t.Fatalf("move with uploads pending returned %v, want ErrNotFound", err)
		}
		requireRoot(t, v, "replay-base", nil)

		// With the uploads settled the move lands attested.
		settled = true
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "replay-base", Ref: w1}}); err != nil {
			t.Fatal(err)
		}
		requireRoot(t, v, "replay-base", w1)
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "replay-base", Ref: w2, Previous: w1}}); err != nil {
			t.Fatal(err)
		}
		requireRoot(t, v, "replay-base", w2)

		// The Volume itself cannot attest: a plain move onto a block it
		// lacks is refused.
		if err := v.SetRoots(ctx, nil, []block.NamedRoot{{Name: "plain", Ref: w1}}); !errors.Is(err, block.ErrNotFound) {
			t.Fatalf("plain move onto a missing block returned %v, want ErrNotFound", err)
		}

		// A move off the attested root onto a cached block holds it.
		l := tr.add(t, "L")
		if err := overlay.SetRoots(ctx, tr.entries("L"), []block.NamedRoot{{Name: "replay-base", Ref: l, Previous: w2}}); err != nil {
			t.Fatal(err)
		}
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		requireStored(t, v, tr, true, "L")
		requireAudit(t, v, 0)
	})

	t.Run("write committed before the Land closes the gate", func(t *testing.T) {
		// The overlay reads the gate settled, then a cache write commits
		// before the Land. The Land reads the gate in its transaction,
		// finds the write queued and refuses the attest. Once the upload
		// drains the queue, the move lands attested.
		t.Setenv(attestedRootsEnv, "on")
		v, _ := newLivenessVolume(t, true)
		ctx := t.Context()
		tr := testTree{}
		w, y := tr.add(t, "W"), tr.add(t, "Y")
		settled, interleave := true, true
		var upper block.StoreOps
		read := func(ctx context.Context) (bool, error) {
			if interleave {
				interleave = false
				if err := upper.SetRoots(ctx, tr.entries("Y"), []block.NamedRoot{{Name: "y", Ref: y}}); err != nil {
					return false, err
				}
			}
			return settled, nil
		}
		overlay, backing, gated := newGatedOverlay(t, v, &settled, read)
		upper = gated
		putBacking(t, backing, tr, "W")
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "replay-base", Ref: w}}); !errors.Is(err, block.ErrNotFound) {
			t.Fatalf("move after a write committed past the gate read returned %v, want ErrNotFound", err)
		}
		requireRoot(t, v, "replay-base", nil)
		requireRoot(t, v, "y", y)

		// With the upload drained the move lands attested.
		drainAttestQueue(t, v)
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "replay-base", Ref: w}}); err != nil {
			t.Fatal(err)
		}
		requireRoot(t, v, "replay-base", w)
	})

	t.Run("attest of a block the backing store lacks", func(t *testing.T) {
		// Neither store holds M, so the move is refused and names nothing.
		t.Setenv(attestedRootsEnv, "on")
		v, _ := newLivenessVolume(t, true)
		settled := true
		overlay, _ := newAttestOverlay(t, v, &settled)
		tr := testTree{}
		m := tr.add(t, "M")
		if err := overlay.SetRoots(t.Context(), nil, []block.NamedRoot{{Name: "a", Ref: m}}); !errors.Is(err, block.ErrNotFound) {
			t.Fatalf("move onto a missing block returned %v, want ErrNotFound", err)
		}
		requireRoot(t, v, "a", nil)
	})

	t.Run("attested and held roots share a block", func(t *testing.T) {
		// A is attested on X while the cache lacks it. X then lands in the
		// cache under the held root H. Moving A off X must take no holder
		// from X, so collecting keeps it for H. Moving H off frees X: A
		// kept nothing alive on its own account.
		t.Setenv(attestedRootsEnv, "on")
		v, clk := newLivenessVolume(t, true)
		ctx := t.Context()
		settled := true
		overlay, backing := newAttestOverlay(t, v, &settled)
		tr := testTree{}
		x := tr.add(t, "X")
		putBacking(t, backing, tr, "X")
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "a", Ref: x}}); err != nil {
			t.Fatal(err)
		}
		if err := v.SetRoots(ctx, tr.entries("X"), []block.NamedRoot{{Name: "h", Ref: x}}); err != nil {
			t.Fatal(err)
		}
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "a", Previous: x}}); err != nil {
			t.Fatal(err)
		}
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		requireStored(t, v, tr, true, "X")
		requireAudit(t, v, 0)

		// With H gone nothing holds X, and it is freed.
		if err := v.SetRoots(ctx, nil, []block.NamedRoot{{Name: "h", Previous: x}}); err != nil {
			t.Fatal(err)
		}
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		requireStored(t, v, tr, false, "X")
		requireAudit(t, v, 0)
	})

	t.Run("attested on a recorded hole", func(t *testing.T) {
		// main -> P -> X, and the store loses X with its list; an audit
		// records the hole. A root attested on X lands without a holder,
		// so it changes no count: a refill of X restores its list, and
		// once main moves off, P and X are freed though A still names X.
		t.Setenv(attestedRootsEnv, "on")
		v, clk := newLivenessVolume(t, true)
		ctx := t.Context()
		settled := true
		overlay, backing := newAttestOverlay(t, v, &settled)
		tr := testTree{}
		x := tr.add(t, "X")
		p := tr.add(t, "P", "X")
		if err := v.SetRoots(ctx, tr.entries("X", "P"), []block.NamedRoot{{Name: "main", Ref: p}}); err != nil {
			t.Fatal(err)
		}
		loseBlock(t, v, x)
		if res, err := v.Audit(ctx); err != nil || res.Holes != 1 {
			t.Fatalf("audit recorded %d holes err %v, want X's", res.Holes, err)
		}
		putBacking(t, backing, tr, "X")
		if err := overlay.SetRoots(ctx, nil, []block.NamedRoot{{Name: "a", Ref: x}}); err != nil {
			t.Fatal(err)
		}
		requireRoot(t, v, "a", x)

		// Refill X, then release main: nothing holds P or X.
		if err := v.SetRoots(ctx, tr.entries("X"), nil); err != nil {
			t.Fatal(err)
		}
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		requireStored(t, v, tr, true, "P", "X")
		if err := v.SetRoots(ctx, nil, []block.NamedRoot{{Name: "main", Previous: p}}); err != nil {
			t.Fatal(err)
		}
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v)
		requireStored(t, v, tr, false, "P", "X")
		requireRoot(t, v, "a", x)
		requireAudit(t, v, 0)
	})

	t.Run("open with attested roots off releases them", func(t *testing.T) {
		// A root attested with the switch on survives a reopen with it on.
		// A reopen with it off releases the name in the background and
		// frees nothing, so a build without attested roots reads only held
		// roots.
		t.Setenv(attestedRootsEnv, "on")
		store := newGuardedStore(t)
		v1, _ := openLivenessVolume(t, store, true)
		ctx := t.Context()
		settled := true
		overlay, backing := newAttestOverlay(t, v1, &settled)
		tr := testTree{}
		w := tr.add(t, "W")
		h := tr.add(t, "H")
		putBacking(t, backing, tr, "W")
		if err := overlay.SetRoots(ctx, tr.entries("H"), []block.NamedRoot{{Name: "a", Ref: w}, {Name: "h", Ref: h}}); err != nil {
			t.Fatal(err)
		}
		if err := v1.Close(); err != nil {
			t.Fatal(err)
		}
		v2, _ := openLivenessVolume(t, store, true)
		requireRoot(t, v2, "a", w)
		if err := v2.Close(); err != nil {
			t.Fatal(err)
		}

		// Reopen with the switch off.
		t.Setenv(attestedRootsEnv, "")
		v3, clk := openLivenessVolume(t, store, true)
		<-v3.releaseDone
		requireRoot(t, v3, "a", nil)
		requireRoot(t, v3, "h", h)
		clk.Add(block_gc.DefaultGrace + time.Second)
		collectAll(t, v3)
		requireStored(t, v3, tr, true, "H")
		requireAudit(t, v3, 0)
	})
}

// _ is a type assertion
var _ block.LeasedRoots = rootedVolume{}
