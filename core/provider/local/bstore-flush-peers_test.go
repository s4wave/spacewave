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
// session while none is open under block.WithWaitingRead, and otherwise
// reports the block unavailable at once.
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
	// Count the read and, while no session is open, report a foreground
	// read unavailable and hold a waiting read until it ends.
	p.reads.Add(1)
	if !p.connected.Swap(false) {
		if !block.IsWaitingRead(ctx) {
			return nil, &block.UnavailableError{Ref: ref, Cause: dex_solicit.ErrNoPeerSession}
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

// TestFlushAbsentRootReturnsAtOnce checks the invariant beside
// PendingStore.Flush: a pin waits for no peer to connect. A World install
// flushes a payload root that no store holds yet before it takes the lock
// that holds every World writer, and a peer tier with no session open used to
// hold that flush for the whole peer read bound. The flush completes under a
// deadline well short of the bound with the root in unavailable, as it did
// after the bound, and in absent when the read path has no peer tier at all.
func TestFlushAbsentRootReturnsAtOnce(t *testing.T) {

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

			// Flush the root under a deadline well inside the peer read bound,
			// so a pin that waited for a peer session fails at the deadline.
			flushCtx, cancelFlush := context.WithTimeout(ctx, peerReadWait/2)
			defer cancelFlush()
			release, unavailable, absent, err := pending.Flush(flushCtx, []*block.BlockRef{root})
			if err != nil {
				t.Fatal(err)
			}
			release()

			// The flush returned with the root unpinned and its deadline met.
			if flushCtx.Err() != nil {
				t.Fatalf("flush waited out its deadline: %v", flushCtx.Err())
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

// TestPeerReadForegroundReturnsAtOnce checks that a foreground peer read fails
// at once with no session, naming the block, also while P2P sync restarts,
// and ends once the session drops rather than asking again until the bound,
// while a block.WithWaitingRead read still waits the bound for a session to
// return.
func TestPeerReadForegroundReturnsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Find a block no peer serves.
		ctx := t.Context()
		ref, _, err := newBatchForwardTestStore().PutBlock(ctx, []byte("unserved"), nil)
		if err != nil {
			t.Fatal(err)
		}
		peers := &sessionPeers{}
		log := newSessionPeerLog(peers)

		// With no session, a foreground read asks once and fails at once,
		// naming the block.
		start := time.Now()
		_, err = log.GetStoredBlock(ctx, ref)
		if !errors.Is(err, block.ErrUnavailable) || !block.UnavailableRef(err).EqualsRef(ref) {
			t.Fatalf("foreground read with no session = %v, want unavailable %v", err, ref)
		}
		if elapsed, n := time.Since(start), peers.reads.Load(); elapsed != 0 || n != 1 {
			t.Fatalf("foreground read with no session took %v and asked %d times, want 0s and 1", elapsed, n)
		}

		// While P2P sync restarts, a foreground read fails at once rather
		// than waiting for the next lifecycle.
		restarting := newSessionPeerLog(&sessionPeers{})
		restarting.StoreOps = &returningPeers{wait: func(ctx context.Context) block.StoreOps {
			<-ctx.Done()
			return nil
		}}
		start = time.Now()
		if _, err := restarting.GetStoredBlock(ctx, ref); !errors.Is(err, block.ErrUnavailable) || time.Since(start) != 0 {
			t.Fatalf("foreground read during a restart = %v after %v, want unavailable at once", err, time.Since(start))
		}

		// A foreground read whose session drops ends after that one attempt.
		peers.connected.Store(true)
		start = time.Now()
		if _, err := log.GetStoredBlock(ctx, ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("foreground read after the drop = %v, want unavailable", err)
		}
		if elapsed, n := time.Since(start), peers.reads.Load(); elapsed != 0 || n != 2 {
			t.Fatalf("foreground read after the drop took %v and asked %d times in all, want 0s and 2", elapsed, n)
		}

		// A waiting read asks again after the drop and waits the bound for a
		// session.
		peers.connected.Store(true)
		start = time.Now()
		if _, err := log.GetStoredBlock(block.WithWaitingRead(ctx), ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("waiting read after the drop = %v, want unavailable", err)
		}
		if elapsed, n := time.Since(start), peers.reads.Load(); elapsed < peerReadWait || n != 4 {
			t.Fatalf("waiting read took %v and asked %d times in all, want the %v bound and 4", elapsed, n, peerReadWait)
		}
	})
}

// TestFlushAbsentRootOverSolicitStore checks the same invariant over the
// read path production builds: a mounted shared object's block store whose peer
// tier is the running P2P sync's solicit store, with no peer connected. The
// flush completes under a one second deadline with the root in unavailable
// rather than waiting the peer read bound.
func TestFlushAbsentRootOverSolicitStore(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Start an account's session transport, and mount a shared object.
	_, _, acc, sess, release := setupProviderAndSessionInternal(ctx, t)
	defer release()
	if err := acc.EnsureConfiguredSessionTransport(ctx, sess.GetPrivKey()); err != nil {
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

	// Flush a root that no store holds under a one second deadline, well
	// inside the peer read bound, so a pin that waited for a peer session
	// fails at the deadline.
	root, _, err := newBatchForwardTestStore().PutBlock(ctx, []byte("payload not stored yet"), nil)
	if err != nil {
		t.Fatal(err)
	}
	pending := block.NewPendingStore(mounted, 1<<20)
	flushCtx, cancelFlush := context.WithTimeout(ctx, time.Second)
	defer cancelFlush()
	releaseFlush, unavailable, absent, err := pending.Flush(flushCtx, []*block.BlockRef{root})
	if err != nil {
		t.Fatal(err)
	}
	releaseFlush()

	// The flush completed inside its deadline, with the root unavailable.
	if flushCtx.Err() != nil {
		t.Fatalf("flush waited out its deadline: %v", flushCtx.Err())
	}
	if len(unavailable) != 1 || !unavailable[0].EqualsRef(root) || len(absent) != 0 {
		t.Fatalf("unavailable %v, absent %v; want the root unavailable", unavailable, absent)
	}
}
