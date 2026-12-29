package provider_local

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/s4wave/spacewave/core/provider/local/peersync"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// peerStatusChain is a placed store's read chain under test: an empty local
// store read through to the peer source of bucket "b" on one account.
type peerStatusChain struct {
	// peers is what the account's peers offer.
	peers testPeerStores
	// reads reads the local store, then the peers.
	reads *block_store.StoreReadThrough
}

// newPeerStatusChain builds an account with no P2P sync and the read chain of
// bucket "b" over a fresh peer source.
func newPeerStatusChain() *peerStatusChain {
	// Build the account and the bucket's peer source as peerSource does.
	peers := newTestPeerStores(testPeers{})
	source := newPeerMissSource(logrus.NewEntry(logrus.New()), "b", peers, nil)

	// Read an empty local store first, then the peers.
	local := newPeerStatusStore()
	return &peerStatusChain{
		peers: peers,
		reads: block_store.NewStoreReadThrough(func() block.StoreOps { return local }, source, nil),
	}
}

// newPeerStatusStore returns an empty in-memory block store.
func newPeerStatusStore() block.StoreOps {
	return block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
}

// requireUnavailable checks that GetBlock, GetStoredBlock, the batch read and
// StatBlock of ref report it unavailable, and that the existence checks, which
// peers never answer, report it missing without an error.
func (c *peerStatusChain) requireUnavailable(ctx context.Context, t *testing.T, ref *block.BlockRef) {
	// Each read reports the block unavailable, not missing.
	t.Helper()
	if _, found, err := c.reads.GetBlock(ctx, ref); found || !errors.Is(err, block.ErrUnavailable) {
		t.Fatalf("GetBlock found=%v err=%v, want unavailable", found, err)
	}
	if stored, err := c.reads.GetStoredBlock(ctx, ref); stored != nil || !errors.Is(err, block.ErrUnavailable) {
		t.Fatalf("GetStoredBlock = %v, %v, want unavailable", stored, err)
	}
	var batchErr error
	err := c.reads.GetStoredBlockBatch(ctx, []*block.BlockRef{ref}, func(_ int, _ *block.StoredBlock, err error) error {
		batchErr = err
		return nil
	})
	if err != nil || !errors.Is(batchErr, block.ErrUnavailable) {
		t.Fatalf("GetStoredBlockBatch = %v, block err %v, want unavailable", err, batchErr)
	}
	if stat, err := c.reads.StatBlock(ctx, ref); stat != nil || !errors.Is(err, block.ErrUnavailable) {
		t.Fatalf("StatBlock = %v, %v, want unavailable", stat, err)
	}

	// Existence checks never ask peers, so they answer missing.
	c.requireAbsent(ctx, t, ref)
}

// requireNotFound checks that every read of ref and the existence checks
// report it missing without an error.
func (c *peerStatusChain) requireNotFound(ctx context.Context, t *testing.T, ref *block.BlockRef) {
	// Each read reports the block missing.
	t.Helper()
	if _, found, err := c.reads.GetBlock(ctx, ref); found || err != nil {
		t.Fatalf("GetBlock found=%v err=%v, want not found", found, err)
	}
	if stored, err := c.reads.GetStoredBlock(ctx, ref); stored != nil || err != nil {
		t.Fatalf("GetStoredBlock = %v, %v, want not found", stored, err)
	}
	var batchErr error
	var batchStored *block.StoredBlock
	err := c.reads.GetStoredBlockBatch(ctx, []*block.BlockRef{ref}, func(_ int, stored *block.StoredBlock, err error) error {
		batchStored, batchErr = stored, err
		return nil
	})
	if err != nil || batchErr != nil || batchStored != nil {
		t.Fatalf("GetStoredBlockBatch = %v, block %v err %v, want not found", err, batchStored, batchErr)
	}
	if stat, err := c.reads.StatBlock(ctx, ref); stat != nil || err != nil {
		t.Fatalf("StatBlock = %v, %v, want not found", stat, err)
	}

	// The existence checks report it missing too.
	c.requireAbsent(ctx, t, ref)
}

// requireAbsent checks that both existence checks report ref missing without
// an error.
func (c *peerStatusChain) requireAbsent(ctx context.Context, t *testing.T, ref *block.BlockRef) {
	t.Helper()
	if found, err := c.reads.GetBlockExists(ctx, ref); found || err != nil {
		t.Fatalf("GetBlockExists = %v, %v, want missing", found, err)
	}
	if found, err := c.reads.GetBlockExistsBatch(ctx, []*block.BlockRef{ref}); err != nil || found[0] {
		t.Fatalf("GetBlockExistsBatch = %v, %v, want missing", found, err)
	}
}

// buildPeerStatusRef returns the ref of data, which no store under test holds
// unless the test puts it.
func buildPeerStatusRef(t *testing.T, data string) *block.BlockRef {
	// Hash data into a ref without storing it.
	t.Helper()
	ref, err := block.BuildBlockRef([]byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestPeerSourceStartingIsUnavailable checks that a block the local store
// lacks reads as unavailable while the peers start, so a starting source never
// reads as a miss.
func TestPeerSourceStartingIsUnavailable(t *testing.T) {
	// Read a block from peers that did not start.
	ctx := t.Context()
	chain := newPeerStatusChain()
	ref := buildPeerStatusRef(t, "starting")
	chain.requireUnavailable(ctx, t, ref)

	// The unavailable read names the block it stopped at.
	if _, _, err := chain.reads.GetBlock(ctx, ref); !block.UnavailableRef(err).EqualsRef(ref) {
		t.Fatalf("GetBlock while starting = %v, want unavailable %v", err, ref)
	}
}

// TestPeerSourceNotNeededIsNotFound checks that a block the local store lacks
// reads as missing while the account needs no peers.
func TestPeerSourceNotNeededIsNotFound(t *testing.T) {
	// Without peers the miss is final.
	ctx := t.Context()
	chain := newPeerStatusChain()
	ref := buildPeerStatusRef(t, "not needed")
	chain.peers.SetValue(testPeers{status: peersync.StatusNotNeeded})
	chain.requireNotFound(ctx, t, ref)

	// Once they start, one of them may hold the block.
	chain.peers.SetValue(testPeers{})
	chain.requireUnavailable(ctx, t, ref)
}

// TestPeerSourceRunning checks a running generation: a block its peers hold
// is a hit, a block they lack is a miss, and a bucket the generation serves
// no store for has no peer to ask, so its miss is final too.
func TestPeerSourceRunning(t *testing.T) {
	// Put a block in the peers' store.
	ctx := t.Context()
	peers := newPeerStatusStore()
	held, _, err := peers.PutBlock(ctx, []byte("held by a peer"), nil)
	if err != nil {
		t.Fatal(err)
	}
	absent := buildPeerStatusRef(t, "held by no peer")

	// A running generation serving the bucket reads the peers.
	chain := newPeerStatusChain()
	chain.peers.SetValue(testPeers{store: peers, status: peersync.StatusRunning})
	data, found, err := chain.reads.GetBlock(ctx, held)
	if err != nil || !found || string(data) != "held by a peer" {
		t.Fatalf("GetBlock of a held block = %q, %v, %v", data, found, err)
	}
	stored, err := chain.reads.GetStoredBlock(ctx, held)
	if err != nil || stored == nil || string(stored.Data) != "held by a peer" {
		t.Fatalf("GetStoredBlock of a held block = %v, %v", stored, err)
	}
	chain.requireNotFound(ctx, t, absent)

	// A running generation without the bucket's store has no peer to ask.
	other := newPeerStatusChain()
	other.peers.SetValue(testPeers{status: peersync.StatusRunning})
	other.requireNotFound(ctx, t, absent)
}

// TestPeerSourceRestartWakesOnNotNeeded checks that a block.WithWaitingRead
// read waiting for the next generation, after the bucket had peers, wakes when auto-start records
// P2P sync not needed and reports the block missing, with no timer.
func TestPeerSourceRestartWakesOnNotNeeded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Read once through a running generation, then stop it.
		ctx := t.Context()
		chain := newPeerStatusChain()
		chain.peers.SetValue(testPeers{store: newPeerStatusStore(), status: peersync.StatusRunning})
		ref := buildPeerStatusRef(t, "restart")
		chain.requireNotFound(ctx, t, ref)
		chain.peers.SetValue(testPeers{})

		// A waiting read during the restart waits for the next generation.
		type answer struct {
			found bool
			err   error
		}
		read := make(chan answer, 1)
		go func() {
			_, found, err := chain.reads.GetBlock(block.WithWaitingRead(ctx), ref)
			read <- answer{found, err}
		}()
		synctest.Wait()
		select {
		case a := <-read:
			t.Fatalf("a read during the restart returned before it: %+v", a)
		default:
		}

		// Recording not needed wakes the read, which misses.
		chain.peers.SetValue(testPeers{status: peersync.StatusNotNeeded})
		if a := <-read; a.found || a.err != nil {
			t.Fatalf("the woken read = %+v, want not found", a)
		}
		chain.requireNotFound(ctx, t, ref)
	})
}
