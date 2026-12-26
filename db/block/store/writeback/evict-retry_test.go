package block_store_writeback

import (
	"bytes"
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// probeStore answers a pass's existence check through a hook, which runs after
// the pass read the queue and the markers and before it decides.
type probeStore struct {
	block.StoreOps
	// probe answers in place of the store when set.
	probe func(ctx context.Context, refs []*block.BlockRef) ([]bool, error)
}

// GetBlockExistsBatch answers through the hook, or else from the store.
func (p *probeStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	if p.probe != nil {
		return p.probe(ctx, refs)
	}
	return p.StoreOps.GetBlockExistsBatch(ctx, refs)
}

// setRefusedRetry turns refusal retry on, without the index, for the test.
func setRefusedRetry(t *testing.T) {
	t.Helper()
	SetEvictRefusedRetry(true)
	t.Cleanup(func() { SetEvictRefusedRetry(false) })
}

// putUploaded writes data and uploads it to remote.
func putUploaded(t *testing.T, s *Store, remote block.StoreOps, data []byte) *block.BlockRef {
	t.Helper()
	ref, _, err := s.PutBlock(t.Context(), data, leafOpts)
	if err != nil {
		t.Fatal(err)
	}
	drain(t, s, remote)
	return ref
}

// checkLocal fails unless the local values hold ref exactly when want is set.
func checkLocal(t *testing.T, s *Store, ref *block.BlockRef, want bool) {
	t.Helper()
	held, err := s.values.GetBlockExistsBatch(t.Context(), []*block.BlockRef{ref})
	if err != nil || held[0] != want {
		t.Fatalf("local value held = %v, %v; want %v", held, err, want)
	}
}

// TestEvictMarkedRefusalStopsAtLowMark checks that a refused block awaiting
// upload counts once, as pending. Counted as evictable too, it made the next
// pass drop another block though the store was at its low mark.
func TestEvictMarkedRefusalStopsAtLowMark(t *testing.T) {
	// Upload two blocks of one size and write the first again.
	setRefusedRetry(t)
	ctx := t.Context()
	s := newTestEnv(t).newStore(t, true)
	remote := newInmemBlockStore()
	rewritten, cold := []byte("block-rewritten"), []byte("block-left-cold")
	size := int64(len(cold))
	marked := putUploaded(t, s, remote, rewritten)
	coldRef := putUploaded(t, s, remote, cold)
	if _, _, err := s.PutBlock(ctx, rewritten, leafOpts); err != nil {
		t.Fatal(err)
	}

	// Refuse the marked block while the caller keeps the other.
	result, err := s.Evict(ctx, remote, 1<<30, func(*hash.Hash) bool { return true }, nil)
	if err != nil || result != (EvictResult{Refused: 1, Requeued: 1}) {
		t.Fatalf("first pass = %+v, %v", result, err)
	}

	// The store holds two blocks, so a budget of two evicts nothing.
	s.SetPolicy(Policy{ResidentHigh: 2 * size, ResidentLow: 2 * size})
	status, _ := s.GetStatus()
	if status.ResidentBytes() != 2*size || status.EvictBytes() != 0 {
		t.Fatalf("resident = %d, to evict = %d; want %d and 0", status.ResidentBytes(), status.EvictBytes(), 2*size)
	}
	checkEvictIndex(t, s, 1, size)
	checkLocal(t, s, coldRef, true)

	// The upload queues the refused block again, and then it can go.
	drain(t, s, remote)
	checkEvictIndex(t, s, 2, 2*size)
	result, err = s.Evict(ctx, remote, 1<<30, nil, nil)
	if err != nil || result != (EvictResult{Evicted: 2, EvictedBytes: 2 * size}) {
		t.Fatalf("pass after the upload = %+v, %v", result, err)
	}
	checkLocal(t, s, marked, false)
}

// TestEvictRefusalOfClearedMarker clears a marker between a pass's read of it
// and the pass's queue commit. The pass refuses by the marker it read and must
// leave the entry that clear queued.
func TestEvictRefusalOfClearedMarker(t *testing.T) {
	// Write an uploaded block again, and upload it during the pass's probe.
	setRefusedRetry(t)
	ctx := t.Context()
	s := newTestEnv(t).newStore(t, true)
	remote := &probeStore{StoreOps: newInmemBlockStore()}
	data := []byte("cleared during the probe")
	ref := putUploaded(t, s, remote, data)
	if _, _, err := s.PutBlock(ctx, data, leafOpts); err != nil {
		t.Fatal(err)
	}
	remote.probe = func(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
		drain(t, s, remote.StoreOps)
		return remote.StoreOps.GetBlockExistsBatch(ctx, refs)
	}

	// The pass keeps the value and one entry, and the next pass evicts it.
	result, err := s.Evict(ctx, remote, 1<<30, nil, nil)
	if err != nil || result != (EvictResult{Refused: 1}) {
		t.Fatalf("racing pass = %+v, %v", result, err)
	}
	checkLocal(t, s, ref, true)
	checkEvictIndex(t, s, 1, int64(len(data)))
	remote.probe = nil
	result, err = s.Evict(ctx, remote, 1<<30, nil, nil)
	if err != nil || result.Evicted != 1 {
		t.Fatalf("next pass = %+v, %v", result, err)
	}
}

// TestEvictRefusalOfNewlyMarkedBlock marks a block after a pass read it as
// unmarked, while the remote lacks it. The marker takes over the entry until
// its upload.
func TestEvictRefusalOfNewlyMarkedBlock(t *testing.T) {
	// Lose an uploaded block's remote copy, and write it during the probe.
	setRefusedRetry(t)
	ctx := t.Context()
	s := newTestEnv(t).newStore(t, true)
	remote := &probeStore{StoreOps: newInmemBlockStore()}
	data := []byte("marked during the probe")
	ref := putUploaded(t, s, remote, data)
	if err := remote.RmBlock(ctx, ref); err != nil {
		t.Fatal(err)
	}
	remote.probe = func(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
		if _, _, err := s.PutBlock(ctx, data, leafOpts); err != nil {
			return nil, err
		}
		return remote.StoreOps.GetBlockExistsBatch(ctx, refs)
	}

	// The refusal keeps the value and drops the entry the marker covers.
	result, err := s.Evict(ctx, remote, 1<<30, nil, nil)
	if err != nil || result != (EvictResult{Refused: 1}) {
		t.Fatalf("racing pass = %+v, %v", result, err)
	}
	checkLocal(t, s, ref, true)
	checkEvictIndex(t, s, 0, 0)

	// The upload brings the entry back.
	remote.probe = nil
	drain(t, s, remote)
	result, err = s.Evict(ctx, remote, 1<<30, nil, nil)
	if err != nil || result.Evicted != 1 {
		t.Fatalf("pass after the upload = %+v, %v", result, err)
	}
}

// TestEvictRefusalChecksOncePerPass checks that a pass asks the remote about
// each refused block once, however large its byte target.
func TestEvictRefusalChecksOncePerPass(t *testing.T) {
	// Queue several batches of blocks the remote does not hold.
	setRefusedRetry(t)
	SetEvictBatch(EvictBatch{MinBlocks: 8, MaxBlocks: 8})
	t.Cleanup(func() { SetEvictBatch(EvictBatch{}) })
	ctx := t.Context()
	s := newTestEnv(t).newStore(t, true)
	const total = 100
	batch := make([]fill, 0, total)
	for i := range total {
		data := fmt.Appendf(nil, "never-confirmed-%03d", i)
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		batch = append(batch, fill{ref: ref, stored: &block.StoredBlock{Data: data, RefsSource: block.RefsAsserted}})
	}
	if err := s.writeFills(ctx, batch); err != nil {
		t.Fatal(err)
	}

	// Each pass checks every block once and keeps them all.
	asked := 0
	remote := &probeStore{probe: func(_ context.Context, refs []*block.BlockRef) ([]bool, error) {
		asked += len(refs)
		return make([]bool, len(refs)), nil
	}}
	status, _ := s.GetStatus()
	for pass := 1; pass <= 3; pass++ {
		result, err := s.Evict(ctx, remote, 1<<40, nil, nil)
		if err != nil || result != (EvictResult{Refused: total}) {
			t.Fatalf("pass %d = %+v, %v", pass, result, err)
		}
		if asked != pass*total {
			t.Fatalf("asked about %d blocks in %d passes, want %d", asked, pass, pass*total)
		}
	}
	checkEvictIndex(t, s, total, status.EvictableBytes)
}

// TestEvictRetryUnderConcurrentWrites runs writers, the upload and eviction
// passes at once against a remote that at times denies holding a block. No
// block may be missing from both stores, and once the remote confirms again,
// passes must evict every block: none is stranded.
func TestEvictRetryUnderConcurrentWrites(t *testing.T) {
	// Deny one confirmation in three until the writers finish.
	setRefusedRetry(t)
	ctx := t.Context()
	env := newTestEnv(t)
	s := env.newStore(t, true)
	held := newInmemBlockStore()
	var asked atomic.Uint64
	denying := &probeStore{StoreOps: held, probe: func(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
		found, err := held.GetBlockExistsBatch(ctx, refs)
		for i := range found {
			found[i] = found[i] && asked.Add(1)%3 != 0
		}
		return found, err
	}}

	// Keep the upload and the passes running.
	bg, stop := context.WithCancel(ctx)
	defer stop()
	var workers sync.WaitGroup
	workers.Go(func() {
		if err := s.Upload(bg, held); err != nil && bg.Err() == nil {
			t.Errorf("upload: %v", err)
		}
	})
	var refused, evicted atomic.Int64
	workers.Go(func() {
		for bg.Err() == nil {
			result, err := s.Evict(bg, denying, 1<<30, nil, nil)
			if err != nil && bg.Err() == nil {
				t.Errorf("evict: %v", err)
				return
			}
			refused.Add(int64(result.Refused))
			evicted.Add(int64(result.Evicted))
		}
	})

	// Write the same few blocks from several writers, reading each back from
	// the store that holds it. A pass drops a value only after the remote holds
	// it, so a block absent locally must be in the remote.
	const blocks, writers, rounds = 24, 4, 200
	data := func(i int) []byte { return fmt.Appendf(nil, "contended-block-%02d", i) }
	var writing sync.WaitGroup
	for w := range writers {
		writing.Go(func() {
			for r := range rounds {
				want := data((r*7 + w*5) % blocks)
				ref, _, err := s.PutBlock(ctx, want, leafOpts)
				if err != nil {
					t.Errorf("put: %v", err)
					return
				}
				got, found, err := s.GetBlock(ctx, ref)
				if err == nil && !found {
					got, found, err = held.GetBlock(ctx, ref)
				}
				if err != nil || !found || !bytes.Equal(got, want) {
					t.Errorf("block in neither store: %q, %v, %v", got, found, err)
					return
				}
			}
		})
	}
	writing.Wait()
	stop()
	workers.Wait()
	if t.Failed() {
		return
	}
	if refused.Load() == 0 || evicted.Load() == 0 {
		t.Fatalf("passes refused %d and evicted %d blocks, want both", refused.Load(), evicted.Load())
	}

	// Restart and finish the upload. One honest pass empties the local store,
	// with the entries, the byte sum and the status in agreement.
	env.open(t)
	s = env.newStore(t, true)
	drain(t, s, held)
	if _, err := s.Evict(ctx, held, 1<<30, nil, nil); err != nil {
		t.Fatal(err)
	}
	checkEvictIndex(t, s, 0, 0)
	for i := range blocks {
		ref, err := block.BuildBlockRef(data(i), nil)
		if err != nil {
			t.Fatal(err)
		}
		checkLocal(t, s, ref, false)
		if got, found, err := held.GetBlock(ctx, ref); err != nil || !found || !bytes.Equal(got, data(i)) {
			t.Fatalf("evicted block %d is not in the remote: %q, %v, %v", i, got, found, err)
		}
	}
}

// TestEvictIndexRepairOnlyReadsRepairedQueue checks that the walk each open
// runs over a queue that is already indexed writes nothing.
func TestEvictIndexRepairOnlyReadsRepairedQueue(t *testing.T) {
	// Index more than one slice of entries.
	setRefusedRetry(t)
	SetEvictQueueIndex(true)
	t.Cleanup(func() { SetEvictQueueIndex(false) })
	ctx := t.Context()
	s := newIndexTestStore(t, newTestEnv(t))
	const total = evictRetryCommitBlocks + 3
	batch := make([]fill, 0, total)
	for i := range total {
		data := fmt.Appendf(nil, "already-indexed-%03d", i)
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		batch = append(batch, fill{ref: ref, stored: &block.StoredBlock{Data: data, RefsSource: block.RefsAsserted}})
	}
	if err := s.writeFills(ctx, batch); err != nil {
		t.Fatal(err)
	}

	// Walk the queue again while any changed entry or pointer fails the commit.
	s.markers = &evictCommitStore{Store: s.markers, err: errors.New("the repair wrote"), index: true}
	var from []byte
	for done := false; !done; {
		var err error
		from, done, err = s.repairEvictIndexSlice(block.WithBackground(ctx), from, 1)
		if err != nil {
			t.Fatal(err)
		}
	}
}
