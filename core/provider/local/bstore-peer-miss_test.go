package provider_local

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/s4wave/spacewave/db/block"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// TestPeerReadsWaitAcrossRestart checks a placed store's peer source: before
// the bucket ever had peers, while P2P sync has not started, a read is
// unavailable at once. Once the bucket had peers, a foreground read while P2P
// sync restarts reports the block unavailable at once, a block.WithWaitingRead
// read waits for the next lifecycle and reads the block from it, and a restart
// that does not return within the peer read bound reports the block
// unavailable, not missing.
func TestPeerReadsWaitAcrossRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Build an account and the peer source of one bucket.
		ctx := t.Context()
		account := &ProviderAccount{}
		source := newPeerMissSource(
			logrus.NewEntry(logrus.New()),
			func() block.StoreOps { return account.getP2PStore("b") },
			func(ctx context.Context) block.StoreOps { return account.waitP2PStore(ctx, "b") },
			account.p2pSourceStatus,
			nil,
		)
		early, err := block.BuildBlockRef([]byte("early block"), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := source().GetStoredBlock(ctx, early); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("a read before any P2P sync = %v, want unavailable", err)
		}

		// A peer store holds the block.
		peers := block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
		ref, _, err := peers.PutBlock(ctx, []byte("peer block"), nil)
		if err != nil {
			t.Fatal(err)
		}
		lifecycle := func(store block.StoreOps) *p2pSyncState {
			state := &p2pSyncState{phase: p2pSyncRunning, stores: map[string]block.StoreOps{"b": store}}
			account.p2pSyncBcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
				state.publishStoreViewLocked()
				account.setP2PSyncLocked(state)
				bcast()
			})
			return state
		}
		stop := func() {
			account.p2pSyncBcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
				account.setP2PSyncLocked(nil)
				bcast()
			})
		}
		lifecycle(peers)
		if source() == nil {
			t.Fatal("a source with peers reads none")
		}

		// Peers serve the block's reads but never answer its existence, so a
		// write's existence check cannot wait on a peer exchange.
		if found, err := source().GetBlockExists(ctx, ref); err != nil || found {
			t.Fatalf("peer existence answered found=%v err=%v", found, err)
		}
		if found, err := source().GetBlockExistsBatch(ctx, []*block.BlockRef{ref}); err != nil || found[0] {
			t.Fatalf("peer batch existence answered found=%v err=%v", found, err)
		}
		if _, found, err := source().GetBlock(ctx, ref); err != nil || !found {
			t.Fatalf("peer read found=%v err=%v", found, err)
		}
		stop()

		// A foreground read during the restart is unavailable at once.
		if _, _, err := source().GetBlock(ctx, ref); !block.UnavailableRef(err).EqualsRef(ref) {
			t.Fatalf("a foreground read during the restart = %v, want unavailable %v", err, ref)
		}

		// A waiting read during the restart waits for the next lifecycle.
		read := make(chan error, 1)
		go func() {
			data, found, err := source().GetBlock(block.WithWaitingRead(ctx), ref)
			if err == nil && (!found || string(data) != "peer block") {
				err = errors.New("read the wrong block")
			}
			read <- err
		}()
		synctest.Wait()
		select {
		case err := <-read:
			t.Fatalf("a read during the restart returned before it: %v", err)
		default:
		}
		lifecycle(peers)
		if err := <-read; err != nil {
			t.Fatal(err)
		}

		// A restart that does not return within the bound is unavailable.
		stop()
		if _, _, err := source().GetBlock(block.WithWaitingRead(ctx), ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("a read past the restart bound = %v, want unavailable", err)
		}
	})
}
