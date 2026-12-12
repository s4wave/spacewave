package provider_local

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/db/bucket"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	"github.com/sirupsen/logrus"
)

// sessionPeers is a peer store that, like the solicit store, waits for a
// session while none is open, or fails at once under block.WithoutPeerWait.
// With one open, each read fails with an exchange error and closes the
// session, as a dropped link does.
type sessionPeers struct {
	block.NopStoreOps
	// connected reports whether a session is open.
	connected atomic.Bool
	// reads counts the reads that reached the store.
	reads atomic.Int32
}

// HasPeerSession reports whether a session is open.
func (p *sessionPeers) HasPeerSession() bool { return p.connected.Load() }

// GetStoredBlock waits for a session while none is open, and otherwise drops
// the open one and fails.
func (p *sessionPeers) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Count the read and wait for a session while none is open, unless the
	// read may not wait.
	p.reads.Add(1)
	if !p.connected.Swap(false) {
		if wait := block.GetPeerWait(ctx); wait != nil {
			wait.Skip(ref)
			return nil, fmt.Errorf("%w: %w", block.ErrUnavailable, dex_solicit.ErrNoPeerSession)
		}
		<-ctx.Done()
		return nil, fmt.Errorf("%w: %w", dex_solicit.ErrNoPeerSession, ctx.Err())
	}

	// Fail the exchange, which dropped the session.
	return nil, errors.New("peer link reset")
}

// newSessionPeerLog returns the peer miss log over peers.
func newSessionPeerLog(peers *sessionPeers) *peerMissLog {
	return &peerMissLog{
		StoreOps: peers,
		le:       logrus.NewEntry(logrus.New()),
		misses:   &peerMisses{},
		unserved: newUnservedRefs(),
	}
}

// TestFlushAbsentRootSkipsPeerWait checks the invariant beside
// PendingStore.Flush: a pin waits for no peer to connect. A World install
// flushes a payload root that no store holds yet before it takes the lock
// that holds every World writer, and a peer tier with no session open used to
// hold that flush for the whole peer read bound. The flush returns within
// 100 ms with the root in unavailable, as it did after the bound, and in absent
// when the read path has no peer tier at all.
func TestFlushAbsentRootSkipsPeerWait(t *testing.T) {
	// Bound peer reads far past the check, so a waiting pin fails it.
	SetPeerReadWait(10 * time.Second)
	defer SetPeerReadWait(0)

	// Find the ref of a root that no store holds.
	ctx := t.Context()
	root, _, err := newBatchForwardTestStore().PutBlock(ctx, []byte("payload not stored yet"), nil)
	if err != nil {
		t.Fatal(err)
	}

	// Flush the root over a read path with and without a peer tier.
	cases := []struct {
		name  string
		peers block_store.StoreSource
		// wantAbsent is true when the root lands in absent rather than
		// unavailable.
		wantAbsent bool
	}{
		{
			name: "peers without a session",
			peers: func() block.StoreOps {
				return newSessionPeerLog(&sessionPeers{})
			},
		},
		{name: "no peer tier", wantAbsent: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Build a placed store over a volume that holds roots,
			// reading an empty backend, then the peers.
			vol, err := volume_kvtx.NewVolume(ctx, "test/flush", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(),
				&store_kvtx.Config{}, false, false, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = vol.Close() })
			bkt := volume_controller.NewBucketStore(vol, &bucket.Config{Id: "dest", Rev: 1})
			backend := newBatchForwardTestStore()
			reads := block_store.NewStoreReadThrough(func() block.StoreOps { return backend }, tc.peers, nil)
			store := &BlockStore{ForwardingStore: bstore.ForwardingStore{
				Store:     block_store.NewStore("dest", bkt),
				ReadStore: block_store.NewStore("reads", reads),
			}}
			pending := block.NewPendingStore(store, 1<<20)

			// Flush the root and time it.
			start := time.Now()
			release, unavailable, absent, err := pending.Flush(ctx, []*block.BlockRef{root})
			elapsed := time.Since(start)
			if err != nil {
				t.Fatal(err)
			}
			release()

			// The flush returned at once with the root unpinned.
			if elapsed > 100*time.Millisecond {
				t.Fatalf("flush took %v, want under 100ms", elapsed)
			}
			got, other := unavailable, absent
			if tc.wantAbsent {
				got, other = absent, unavailable
			}
			if len(got) != 1 || !got[0].EqualsRef(root) || len(other) != 0 {
				t.Fatalf("unavailable %v, absent %v; want the root in one only", unavailable, absent)
			}
		})
	}
}

// TestPeerReadWithoutPeerWait checks that a peer read under
// block.WithoutPeerWait fails at once with no session, also while P2P sync
// restarts, and ends once the session drops rather than asking again until the
// bound, while a read without the mark still waits the bound for a session to
// return.
func TestPeerReadWithoutPeerWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Bound peer reads, and find a block no peer serves.
		SetPeerReadWait(10 * time.Second)
		defer SetPeerReadWait(0)
		ctx := t.Context()
		ref, _, err := newBatchForwardTestStore().PutBlock(ctx, []byte("unserved"), nil)
		if err != nil {
			t.Fatal(err)
		}
		peers := &sessionPeers{}
		log := newSessionPeerLog(peers)

		// With no session, a marked read asks once, fails at once and records
		// the block as skipped.
		noWait, wait := block.WithoutPeerWait(ctx)
		start := time.Now()
		if _, err := log.GetStoredBlock(noWait, ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("marked read with no session = %v, want unavailable", err)
		}
		if elapsed, n := time.Since(start), peers.reads.Load(); elapsed != 0 || n != 1 {
			t.Fatalf("marked read with no session took %v and asked %d times, want 0s and 1", elapsed, n)
		}
		if !wait.GetRef().EqualsRef(ref) {
			t.Fatalf("skipped ref = %v, want %v", wait.GetRef(), ref)
		}

		// While P2P sync restarts, a marked read fails at once rather than
		// waiting for the next lifecycle.
		restarting := newSessionPeerLog(&sessionPeers{})
		restarting.StoreOps = &returningPeers{wait: func(ctx context.Context) block.StoreOps {
			<-ctx.Done()
			return nil
		}}
		start = time.Now()
		if _, err := restarting.GetStoredBlock(noWait, ref); !errors.Is(err, block.ErrUnavailable) || time.Since(start) != 0 {
			t.Fatalf("marked read during a restart = %v after %v, want unavailable at once", err, time.Since(start))
		}

		// A marked read whose session drops ends after that one attempt.
		peers.connected.Store(true)
		start = time.Now()
		if _, err := log.GetStoredBlock(noWait, ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("marked read after the drop = %v, want unavailable", err)
		}
		if elapsed, n := time.Since(start), peers.reads.Load(); elapsed != 0 || n != 2 {
			t.Fatalf("marked read after the drop took %v and asked %d times in all, want 0s and 2", elapsed, n)
		}

		// An unmarked read asks again after the drop and waits the bound for
		// a session.
		peers.connected.Store(true)
		start = time.Now()
		if _, err := log.GetStoredBlock(ctx, ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("unmarked read after the drop = %v, want unavailable", err)
		}
		if elapsed, n := time.Since(start), peers.reads.Load(); elapsed < 10*time.Second || n != 4 {
			t.Fatalf("unmarked read took %v and asked %d times in all, want the 10s bound and 4", elapsed, n)
		}
	})
}

// TestFlushAbsentRootOverSolicitStore checks the same invariant over the
// read path production builds: a mounted shared object's block store whose peer
// tier is the running P2P sync's solicit store, with no peer connected. The
// flush returns within a second with the root in unavailable rather than
// waiting the peer read bound.
func TestFlushAbsentRootOverSolicitStore(t *testing.T) {
	// Bound peer reads far past the check, so a waiting pin fails it.
	SetPeerReadWait(10 * time.Second)
	defer SetPeerReadWait(0)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Start an account's session transport, and mount a shared object.
	_, _, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	if err := acc.CreateSessionTransport(ctx, sess.GetPrivKey(), ""); err != nil {
		t.Fatal(err)
	}
	defer acc.StopSessionTransport()
	ref, err := acc.CreateSharedObject(ctx, "flush-solicit", &sobject.SharedObjectMeta{BodyType: "test"}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	so, releaseSO, err := acc.MountSharedObject(ctx, ref, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSO()
	mounted := so.(*SharedObject).GetBlockStore()

	// Start P2P sync with no peer, and wait for the object's solicit exchange.
	if err := acc.StartP2PSync(ctx, acc.GetSessionTransport()); err != nil {
		t.Fatal(err)
	}
	defer acc.StopP2PSync()
	provRef := ref.GetProviderResourceRef()
	bucketID := BlockStoreBucketID(provRef.GetProviderId(), provRef.GetProviderAccountId(), ref.GetBlockStoreId())
	var exchange *dex_solicit.Controller
	for exchange == nil {
		var state *p2pSyncState
		acc.p2pSyncBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			state = acc.p2pSync
		})
		if state == nil {
			t.Fatal("P2P sync did not start")
		}
		_, wait := state.getExchangesWithWait()
		if exchange = state.getExchange(bucketID); exchange != nil {
			break
		}
		select {
		case <-wait:
		case <-ctx.Done():
			t.Fatal("P2P sync did not start the object's exchange")
		}
	}
	if dex_solicit.NewStore(exchange).HasPeerSession() {
		t.Fatal("a peer session is open with no peer")
	}

	// Flush a root that no store holds, and time it.
	root, _, err := newBatchForwardTestStore().PutBlock(ctx, []byte("payload not stored yet"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pending := block.NewPendingStore(mounted, 1<<20)
	start := time.Now()
	releaseFlush, unavailable, absent, err := pending.Flush(ctx, []*block.BlockRef{root})
	elapsed := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	releaseFlush()

	// The flush returned well inside the bound, with the root unavailable.
	if elapsed > time.Second {
		t.Fatalf("flush took %v, want under 1s", elapsed)
	}
	if len(unavailable) != 1 || !unavailable[0].EqualsRef(root) || len(absent) != 0 {
		t.Fatalf("unavailable %v, absent %v; want the root unavailable", unavailable, absent)
	}
}
