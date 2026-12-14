package provider_local

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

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
	// account owns the P2P sync lifecycle and the not needed record.
	account *ProviderAccount
	// reads reads the local store, then the peers.
	reads *block_store.StoreReadThrough
}

// newPeerStatusChain builds an account with no P2P sync and the read chain of
// bucket "b" over a fresh peer source.
func newPeerStatusChain() *peerStatusChain {
	// Build the account and the bucket's peer source as peerSource does.
	account := &ProviderAccount{}
	peers := newPeerMissSource(
		logrus.NewEntry(logrus.New()),
		func() block.StoreOps { return account.getP2PStore("b") },
		func(ctx context.Context) block.StoreOps { return account.waitP2PStore(ctx, "b") },
		account.p2pSourceStatus,
		nil,
	)

	// Read an empty local store first, then the peers.
	local := newPeerStatusStore()
	return &peerStatusChain{
		account: account,
		reads:   block_store.NewStoreReadThrough(func() block.StoreOps { return local }, peers, nil),
	}
}

// newPeerStatusStore returns an empty in-memory block store.
func newPeerStatusStore() block.StoreOps {
	return block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
}

// setGeneration makes a generation in phase, serving store for bucket "b"
// when store is set, the account's current one, and returns it.
func (c *peerStatusChain) setGeneration(phase p2pSyncPhase, store block.StoreOps) *p2pSyncState {
	// Build the generation's store view in its phase.
	state := &p2pSyncState{phase: phase}
	if store != nil {
		state.stores = map[string]block.StoreOps{"b": store}
	}

	// Publish it as current under the account's lifecycle lock.
	c.account.p2pSyncBcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		state.publishStoreViewLocked()
		c.account.setP2PSyncLocked(state)
		bcast()
	})
	return state
}

// clearGeneration detaches the current generation, as a stop does.
func (c *peerStatusChain) clearGeneration() {
	c.account.p2pSyncBcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		c.account.setP2PSyncLocked(nil)
		bcast()
	})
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
// lacks reads as unavailable before auto-start decided whether the account
// needs P2P sync, and while a generation runs its startup pass, so a starting
// source never reads as a miss.
func TestPeerSourceStartingIsUnavailable(t *testing.T) {
	// Build a chain whose account has not decided on P2P sync.
	ctx := t.Context()
	chain := newPeerStatusChain()
	ref := buildPeerStatusRef(t, "starting")
	if st := chain.account.p2pSourceStatus(); st != p2pSourceStarting {
		t.Fatalf("undecided status = %v, want starting", st)
	}

	// Undecided reads are unavailable.
	chain.requireUnavailable(ctx, t, ref)

	// A generation still in its startup pass, serving no store yet, keeps
	// the reads unavailable.
	chain.setGeneration(p2pSyncStarting, nil)
	if st := chain.account.p2pSourceStatus(); st != p2pSourceStarting {
		t.Fatalf("startup status = %v, want starting", st)
	}
	chain.requireUnavailable(ctx, t, ref)

	// A read under block.WithoutPeerWait records the block it skipped.
	waitCtx, skipped := block.WithoutPeerWait(ctx)
	if _, _, err := chain.reads.GetBlock(waitCtx, ref); !errors.Is(err, block.ErrUnavailable) {
		t.Fatalf("GetBlock without peer wait = %v, want unavailable", err)
	}
	if skipped.GetRef().MarshalString() != ref.MarshalString() {
		t.Fatalf("skipped ref = %v, want %v", skipped.GetRef(), ref)
	}
}

// TestPeerSourceNotNeededIsNotFound checks that auto-start's not needed record
// turns a starting source's unavailable reads into misses, that a current
// generation refuses the record, and that a generation becoming current
// clears it again.
func TestPeerSourceNotNeededIsNotFound(t *testing.T) {
	// Build a chain with a generation still starting.
	ctx := t.Context()
	chain := newPeerStatusChain()
	ref := buildPeerStatusRef(t, "not needed")
	chain.setGeneration(p2pSyncStarting, nil)

	// A current generation keeps the record clear: pairing started P2P sync
	// while auto-start read the settings.
	if chain.account.recordP2PSyncNotNeeded() {
		t.Fatal("recorded not needed over a current generation")
	}
	chain.requireUnavailable(ctx, t, ref)

	// With no generation, the record makes the miss final.
	chain.clearGeneration()
	chain.requireUnavailable(ctx, t, ref)
	if !chain.account.recordP2PSyncNotNeeded() {
		t.Fatal("not needed was not recorded")
	}
	if st := chain.account.p2pSourceStatus(); st != p2pSourceNotNeeded {
		t.Fatalf("status = %v, want not needed", st)
	}
	chain.requireNotFound(ctx, t, ref)

	// A generation that becomes current clears the record, so its startup
	// reads unavailable again.
	chain.setGeneration(p2pSyncStarting, nil)
	if chain.account.p2pNotNeeded.Load() {
		t.Fatal("a current generation kept the not needed record")
	}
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
	chain.setGeneration(p2pSyncRunning, peers)
	if st := chain.account.p2pSourceStatus(); st != p2pSourceRunning {
		t.Fatalf("status = %v, want running", st)
	}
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
	other.setGeneration(p2pSyncRunning, nil)
	other.requireNotFound(ctx, t, absent)
}

// TestPeerSourceRestartWakesOnNotNeeded checks that a read waiting for the
// next generation, after the bucket had peers, wakes when auto-start records
// P2P sync not needed and reports the block missing, with no timer.
func TestPeerSourceRestartWakesOnNotNeeded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Read once through a running generation, then stop it.
		ctx := t.Context()
		chain := newPeerStatusChain()
		chain.setGeneration(p2pSyncRunning, newPeerStatusStore())
		ref := buildPeerStatusRef(t, "restart")
		chain.requireNotFound(ctx, t, ref)
		chain.clearGeneration()

		// A read during the restart waits for the next generation.
		type answer struct {
			found bool
			err   error
		}
		read := make(chan answer, 1)
		go func() {
			_, found, err := chain.reads.GetBlock(ctx, ref)
			read <- answer{found, err}
		}()
		synctest.Wait()
		select {
		case a := <-read:
			t.Fatalf("a read during the restart returned before it: %+v", a)
		default:
		}

		// Recording not needed wakes the read, which misses.
		if !chain.account.recordP2PSyncNotNeeded() {
			t.Fatal("not needed was not recorded")
		}
		if a := <-read; a.found || a.err != nil {
			t.Fatalf("the woken read = %+v, want not found", a)
		}
		chain.requireNotFound(ctx, t, ref)
	})
}
