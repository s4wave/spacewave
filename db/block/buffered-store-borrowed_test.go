package block

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/hash"
)

// bufferedAccounting is a snapshot of a BufferedStore's capacity accounting.
type bufferedAccounting struct {
	bytes         int
	metadataBytes int
	superseded    int
	pending       int
	queued        int
}

// accountingOf snapshots the store's capacity accounting under its lock.
func accountingOf(s *BufferedStore) bufferedAccounting {
	var a bufferedAccounting
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a = bufferedAccounting{
			bytes:         s.pendingBytes,
			metadataBytes: s.pendingMetadataBytes,
			superseded:    s.supersededEntries,
			pending:       len(s.pending),
			queued:        len(s.queue),
		}
	})
	return a
}

// pendingEntry returns the pending entry for ref under the store lock.
func pendingEntry(t *testing.T, s *BufferedStore, ref *BlockRef) *pendingBlock {
	t.Helper()

	// Read the entry through the store's pending lookup.
	p, err := s.getPending(ref)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// putResult is the result of a PutBlock run on its own goroutine.
type putResult struct {
	exists bool
	err    error
}

// putAsync runs PutBlock on its own goroutine and reports its result.
func putAsync(ctx context.Context, s *BufferedStore, data []byte, opts *PutOpts) <-chan putResult {
	done := make(chan putResult, 1)
	go func() {
		_, exists, err := s.PutBlock(ctx, data, opts)
		done <- putResult{exists: exists, err: err}
	}()
	return done
}

// TestBufferedStoreRepeatedPutQueuesBesideBorrowedEntry proves a repeated put of
// a borrowed key returns while the borrowing publication is held, leaves the
// borrowed bytes untouched, and charges both entries until it completes.
func TestBufferedStoreRepeatedPutQueuesBesideBorrowedEntry(t *testing.T) {
	for _, tc := range []struct {
		name       string
		publishErr error
	}{
		{name: "published"},
		{name: "failed", publishErr: errors.New("publication failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Queue a block and borrow it into a publication that stays held.
			ctx := t.Context()
			inner := newCountStore(hash.HashType_HashType_BLAKE3)
			store := NewBufferedStore(ctx, inner)
			data := []byte("shared page")
			child, _, err := store.PutBlock(ctx, []byte("child"), nil)
			if err != nil {
				t.Fatal(err)
			}
			ref, _, err := store.PutBlock(ctx, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			beforeBorrow := accountingOf(store)
			batch, err := store.TakePending(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var borrowed *PutBatchEntry
			for _, entry := range batch.Entries {
				if entry.Ref.EqualsRef(ref) {
					borrowed = entry
				}
			}
			if borrowed == nil {
				t.Fatal("publication did not borrow the block")
			}
			borrowedCopy := bytes.Clone(borrowed.Data)
			borrowedEntry := pendingEntry(t, store, ref)

			// Put the same key again, with a dependency, while the borrow is held.
			start := time.Now()
			done := putAsync(ctx, store, data, &PutOpts{Refs: []*BlockRef{child}})
			var res putResult
			select {
			case res = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("repeated put waited for the borrowing publication")
			}
			if res.err != nil {
				t.Fatalf("repeated put: %v", res.err)
			}
			if !res.exists {
				t.Fatal("repeated put of a pending key did not report exists")
			}
			t.Logf("repeated put returned in %s with its publication held", time.Since(start))

			// Verify the borrowed bytes and entry are unchanged and the successor
			// is a distinct entry that reads back.
			if !bytes.Equal(borrowed.Data, borrowedCopy) {
				t.Fatal("borrowed bytes changed")
			}
			successor := pendingEntry(t, store, ref)
			if successor == borrowedEntry {
				t.Fatal("successor replaced the borrowed entry in place")
			}
			if &successor.data[0] == &borrowedEntry.data[0] {
				t.Fatal("successor shares the borrowed bytes")
			}
			if !borrowedEntry.borrowed || !borrowedEntry.superseded || len(borrowedEntry.refs) != 0 {
				t.Fatalf("borrowed entry mutated: %+v", borrowedEntry)
			}
			if got, found, err := store.GetBlock(ctx, ref); err != nil || !found || !bytes.Equal(got, data) {
				t.Fatalf("read through the successor: %q %v %v", got, found, err)
			}

			// Verify both entries count against the byte and metadata budget.
			held := accountingOf(store)
			if want := beforeBorrow.bytes + len(data); held.bytes != want {
				t.Fatalf("held bytes = %d, want %d: the borrowed and successor entries both count", held.bytes, want)
			}
			if want := beforeBorrow.metadataBytes + successor.metadataBytes; held.metadataBytes != want {
				t.Fatalf("held metadata = %d, want %d", held.metadataBytes, want)
			}
			if held.superseded != 1 || held.pending != beforeBorrow.pending || held.queued != 1 {
				t.Fatalf("held accounting = %+v", held)
			}

			// Complete the borrowing publication, writing its entries as a
			// publisher does when it succeeds.
			if tc.publishErr == nil {
				if _, err := inner.PutBlockBatch(ctx, batch.Entries); err != nil {
					t.Fatal(err)
				}
			}
			batch.Complete(tc.publishErr)
			batch.Complete(errors.New("second completion is ignored"))

			// Verify the borrowed entry's charge is released, and the successor
			// stays queued once and readable. A failed publication also
			// requeues the child it borrowed.
			settled := accountingOf(store)
			wantSettled := bufferedAccounting{
				bytes:         len(data),
				metadataBytes: successor.metadataBytes,
				pending:       1,
				queued:        1,
			}
			if tc.publishErr != nil {
				wantSettled.bytes += len("child")
				wantSettled.metadataBytes += pendingEntry(t, store, child).metadataBytes
				wantSettled.pending++
				wantSettled.queued++
			}
			if settled != wantSettled {
				t.Fatalf("settled accounting = %+v, want %+v", settled, wantSettled)
			}
			if stored, err := store.GetStoredBlock(ctx, ref); err != nil || stored == nil || len(stored.Refs) != 1 || !stored.Refs[0].EqualsRef(child) {
				t.Fatalf("successor lost its dependency: %+v %v", stored, err)
			}
			if got, found, err := store.GetBlock(ctx, ref); err != nil || !found || !bytes.Equal(got, data) {
				t.Fatalf("read after completion: %q %v %v", got, found, err)
			}

			// Drain the successor and verify nothing stays charged or lost.
			if _, err := store.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if final := accountingOf(store); final != (bufferedAccounting{}) {
				t.Fatalf("final accounting = %+v, want zero", final)
			}
			if got, found, err := inner.GetBlock(ctx, ref); err != nil || !found || !bytes.Equal(got, data) {
				t.Fatalf("inner block: %q %v %v", got, found, err)
			}
		})
	}
}

// TestBufferedStoreBorrowedEntryStaysChargedAgainstBudget proves a superseded
// borrowed entry still counts against the byte budget until its publication
// completes, so a write that needs its room waits for capacity, not for it.
func TestBufferedStoreBorrowedEntryStaysChargedAgainstBudget(t *testing.T) {
	// Size the budget to hold exactly the borrowed entry and its successor.
	ctx := t.Context()
	inner := newCountStore(hash.HashType_HashType_BLAKE3)
	store := NewBufferedStore(ctx, inner)
	data := []byte("0123456789")
	store.maxPendingBytes = 2 * len(data)
	ref, _, err := store.PutBlock(ctx, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := store.TakePending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.PutBlock(ctx, data, &PutOpts{Refs: []*BlockRef{ref}}); err != nil {
		t.Fatal(err)
	}
	if got := accountingOf(store).bytes; got != store.maxPendingBytes {
		t.Fatalf("bytes = %d, want the full budget %d", got, store.maxPendingBytes)
	}

	// Hold the capacity drain a third distinct put needs, and verify the put
	// waits: an undercounted budget would admit it without a drain.
	started := inner.setBatchBlocker()
	done := putAsync(ctx, store, []byte("abcdefghij"), nil)
	waitSignal(t, started, "capacity drain")
	select {
	case res := <-done:
		t.Fatalf("third put fit a full budget: %+v", res)
	case <-time.After(50 * time.Millisecond):
	}

	// Release the drain and verify the third put completes within the budget
	// while the borrowed entry is still held.
	inner.releaseBatchBlocker()
	select {
	case res := <-done:
		if res.err != nil {
			t.Fatal(res.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("third put did not complete after the drain")
	}
	if got := accountingOf(store); got.bytes > store.maxPendingBytes || got.superseded != 1 {
		t.Fatalf("accounting beside the held borrow = %+v", got)
	}

	// Complete the publication and verify the budget empties.
	batch.Complete(nil)
	if _, err := store.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if final := accountingOf(store); final != (bufferedAccounting{}) {
		t.Fatalf("final accounting = %+v, want zero", final)
	}
}

// TestBufferedStoreRepeatedPutsBesideSuccessiveBorrows proves a key borrowed
// again after its successor queued stacks superseded entries, each released by
// its own publication in any completion order.
func TestBufferedStoreRepeatedPutsBesideSuccessiveBorrows(t *testing.T) {
	// Borrow the key, supersede it, then borrow and supersede the successor.
	ctx := t.Context()
	inner := newCountStore(hash.HashType_HashType_BLAKE3)
	store := NewBufferedStore(ctx, inner)
	data := []byte("page")
	ref, _, err := store.PutBlock(ctx, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.TakePending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.PutBlock(ctx, data, nil); err != nil {
		t.Fatal(err)
	}
	second, err := store.TakePending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.PutBlock(ctx, data, nil); err != nil {
		t.Fatal(err)
	}
	if got := accountingOf(store); got.superseded != 2 || got.bytes != 3*len(data) || got.pending != 1 {
		t.Fatalf("stacked accounting = %+v", got)
	}

	// Complete the later publication first, failing it, then the earlier one.
	second.Complete(errors.New("second failed"))
	if got := accountingOf(store); got.superseded != 1 || got.bytes != 2*len(data) {
		t.Fatalf("after second = %+v", got)
	}
	first.Complete(nil)
	if got := accountingOf(store); got.superseded != 0 || got.bytes != len(data) || got.queued != 1 {
		t.Fatalf("after first = %+v", got)
	}

	// Drain the last successor and verify the key is stored once and uncharged.
	if _, err := store.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if final := accountingOf(store); final != (bufferedAccounting{}) {
		t.Fatalf("final accounting = %+v, want zero", final)
	}
	if found, err := inner.GetBlockExists(ctx, ref); err != nil || !found {
		t.Fatalf("block lost: %v %v", found, err)
	}
}

// waitsUntil proves a call stays blocked while the publication it conflicts
// with is held, and returns its error once release runs.
func waitsUntil(t *testing.T, done <-chan error, what string, release func()) {
	t.Helper()

	// Verify the call has not returned while the publication is held.
	select {
	case err := <-done:
		t.Fatalf("%s returned before the borrowing publication completed: %v", what, err)
	case <-time.After(100 * time.Millisecond):
	}

	// Complete the publication and verify the call then finishes.
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%s did not finish after the publication completed", what)
	}
}

// TestBufferedStoreRemoveWaitsForBorrowedPut proves a delete of a key whose put
// is borrowed waits for that publication, so the tombstone never reaches the
// inner store before the write it deletes.
func TestBufferedStoreRemoveWaitsForBorrowedPut(t *testing.T) {
	for _, publishErr := range []error{nil, errors.New("publication failed")} {
		name := "published"
		if publishErr != nil {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			// Borrow a pending block into a held publication.
			ctx := t.Context()
			inner := newCountStore(hash.HashType_HashType_BLAKE3)
			store := NewBufferedStore(ctx, inner)
			ref, _, err := store.PutBlock(ctx, []byte("doomed"), nil)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := store.TakePending(ctx)
			if err != nil {
				t.Fatal(err)
			}

			// Remove the block and verify the delete waits for the publication,
			// which writes the block only when it succeeds.
			done := make(chan error, 1)
			go func() { done <- store.RmBlock(ctx, ref) }()
			waitsUntil(t, done, "remove", func() {
				if publishErr == nil {
					if _, err := inner.PutBlockBatch(ctx, batch.Entries); err != nil {
						t.Error(err)
					}
				}
				batch.Complete(publishErr)
			})

			// Verify the delete reads as done and wins after it drains.
			if found, err := store.GetBlockExists(ctx, ref); err != nil || found {
				t.Fatalf("removed block still reads present: %v %v", found, err)
			}
			if _, err := store.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if found, err := inner.GetBlockExists(ctx, ref); err != nil || found {
				t.Fatalf("tombstone did not follow the publication: %v %v", found, err)
			}
			if final := accountingOf(store); final != (bufferedAccounting{}) {
				t.Fatalf("final accounting = %+v, want zero", final)
			}
		})
	}
}

// TestBufferedStorePutWaitsForBorrowedRemove proves a put of a key whose
// tombstone is borrowed waits for that publication, so the block is not
// written before the delete and then lost to it.
func TestBufferedStorePutWaitsForBorrowedRemove(t *testing.T) {
	for _, publishErr := range []error{nil, errors.New("publication failed")} {
		name := "published"
		if publishErr != nil {
			name = "failed"
		}
		t.Run(name, func(t *testing.T) {
			// Store a block, then borrow its queued tombstone into a held publication.
			ctx := t.Context()
			inner := newCountStore(hash.HashType_HashType_BLAKE3)
			store := NewBufferedStore(ctx, inner)
			data := []byte("restored")
			ref, _, err := store.PutBlock(ctx, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if err := store.RmBlock(ctx, ref); err != nil {
				t.Fatal(err)
			}
			batch, err := store.TakePending(ctx)
			if err != nil {
				t.Fatal(err)
			}

			// Put the block again and verify the put waits for the publication,
			// which deletes the block only when it succeeds.
			done := make(chan error, 1)
			go func() {
				_, _, err := store.PutBlock(ctx, data, nil)
				done <- err
			}()
			waitsUntil(t, done, "put", func() {
				if publishErr == nil {
					if _, err := inner.PutBlockBatch(ctx, batch.Entries); err != nil {
						t.Error(err)
					}
				}
				batch.Complete(publishErr)
			})

			// Verify the put wins after it drains, and nothing stays charged.
			if _, err := store.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if got, found, err := inner.GetBlock(ctx, ref); err != nil || !found || !bytes.Equal(got, data) {
				t.Fatalf("put lost to the borrowed delete: %q %v %v", got, found, err)
			}
			if final := accountingOf(store); final != (bufferedAccounting{}) {
				t.Fatalf("final accounting = %+v, want zero", final)
			}
		})
	}
}

// releaseStore is an inner store that holds roots and records the blocks
// released from it.
type releaseStore struct {
	*countStore

	relMtx   sync.Mutex
	released []*BlockRef
}

// HoldsRoots reports that the store holds roots.
func (s *releaseStore) HoldsRoots() bool { return true }

// PinRoot holds nothing.
func (s *releaseStore) PinRoot(context.Context, *BlockRef) (func(), error) {
	return func() {}, nil
}

// OpenStage returns the store itself.
func (s *releaseStore) OpenStage(context.Context) (StoreOps, func(), error) {
	return s, func() {}, nil
}

// ReleaseRoots records the released refs.
func (s *releaseStore) ReleaseRoots(_ context.Context, refs []*BlockRef) error {
	s.relMtx.Lock()
	s.released = append(s.released, refs...)
	s.relMtx.Unlock()
	return nil
}

// TestBufferedStoreSupersededWriteKeepsSuccessorRefs proves a superseded write
// that completes after its successor does not narrow the recorded refs, so
// reachability and release still see the successor's dependency.
func TestBufferedStoreSupersededWriteKeepsSuccessorRefs(t *testing.T) {
	// Queue a parent that references the first child and borrow it as E1.
	ctx := t.Context()
	inner := &releaseStore{countStore: newCountStore(hash.HashType_HashType_BLAKE3)}
	store := NewBufferedStoreWithSettings(ctx, inner, &BufferedStoreSettings{RecordWrites: true})
	childOne, _, err := store.PutBlock(ctx, []byte("child one"), nil)
	if err != nil {
		t.Fatal(err)
	}
	childTwo, _, err := store.PutBlock(ctx, []byte("child two"), nil)
	if err != nil {
		t.Fatal(err)
	}
	parent, _, err := store.PutBlock(ctx, []byte("parent"), &PutOpts{Refs: []*BlockRef{childOne}})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.TakePending(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Supersede E1 with E2, which references both children, and drain E2 first.
	if _, _, err := store.PutBlock(ctx, []byte("parent"), &PutOpts{Refs: []*BlockRef{childOne, childTwo}}); err != nil {
		t.Fatal(err)
	}
	if drained, err := store.drainNextBatch(ctx); err != nil || !drained {
		t.Fatalf("drain E2: %v %v", drained, err)
	}
	key, err := marshalRefKey(parent)
	if err != nil {
		t.Fatal(err)
	}
	recorded := func() int {
		var n int
		store.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			n = len(store.written[key].refs)
		})
		return n
	}
	if got := recorded(); got != 2 {
		t.Fatalf("E2 recorded %d refs, want 2", got)
	}

	// Complete E1, whose refs are narrower, after E2 and verify they stay.
	if _, err := inner.PutBlockBatch(ctx, first.Entries); err != nil {
		t.Fatal(err)
	}
	first.Complete(nil)
	if got := recorded(); got != 2 {
		t.Fatalf("E1 narrowed the recorded refs to %d, want 2", got)
	}

	// Verify reachability from the parent keeps a pending copy of the second child.
	if _, _, err := store.PutBlock(ctx, []byte("child two"), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.keepReachable(ctx, []*BlockRef{parent}); err != nil {
		t.Fatal(err)
	}
	if p, err := store.getPending(childTwo); err != nil || p == nil {
		t.Fatalf("reachable child dropped: %v %v", p, err)
	}

	// Verify release treats the second child as reached from the parent.
	if err := store.ReleaseUnreached(ctx, parent); err != nil {
		t.Fatal(err)
	}
	for _, ref := range inner.released {
		if ref.EqualsRef(childTwo) || ref.EqualsRef(childOne) {
			t.Fatalf("reached child released: %v", ref)
		}
	}
}

// TestBufferedStoreConcurrentRepeatedPutsReadsAndFlushes exercises repeated
// puts of shared keys against publications, reads and flushes under -race.
func TestBufferedStoreConcurrentRepeatedPutsReadsAndFlushes(t *testing.T) {
	// Build a store with small limits so puts also meet capacity drains.
	ctx := t.Context()
	inner := newCountStore(hash.HashType_HashType_BLAKE3)
	store := NewBufferedStore(ctx, inner)
	store.maxPendingBlocks = 6
	pages := [][]byte{[]byte("page one"), []byte("page two"), []byte("page three")}
	refs := make([]*BlockRef, len(pages))
	for i, page := range pages {
		ref, err := BuildBlockRef(page, &PutOpts{HashType: hash.HashType_HashType_BLAKE3})
		if err != nil {
			t.Fatal(err)
		}
		refs[i] = ref
	}

	// Write the shared pages repeatedly from several owners.
	const writers, rounds = 4, 60
	var wg sync.WaitGroup
	var written atomic.Int32
	errCh := make(chan error, 16)
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				page := (w + i) % len(pages)
				opts := &PutOpts{}
				if i%2 == 1 {
					opts.Refs = []*BlockRef{refs[(page+1)%len(pages)]}
				}
				if _, _, err := store.PutBlock(ctx, pages[page], opts); err != nil {
					errCh <- err
					return
				}
				written.Add(1)
			}
		}()
	}

	// Publish borrowed entries the way a publisher does, writing then
	// completing, and failing every third publication.
	stop := make(chan struct{})
	var bg sync.WaitGroup
	bg.Add(3)
	go func() {
		defer bg.Done()
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			batch, err := store.TakePending(ctx)
			if err != nil {
				errCh <- err
				return
			}
			var pubErr error
			if n%3 == 2 {
				pubErr = errors.New("publication failed")
			} else if len(batch.Entries) != 0 {
				if _, err := inner.PutBlockBatch(ctx, batch.Entries); err != nil {
					errCh <- err
					return
				}
			}
			batch.Complete(pubErr)
		}
	}()

	// Read every page whenever it is pending or stored, and flush.
	go func() {
		defer bg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for i, ref := range refs {
				if _, _, err := store.GetBlock(ctx, ref); err != nil {
					errCh <- err
					return
				}
				if _, err := store.GetStoredBlock(ctx, ref); err != nil {
					errCh <- err
					return
				}
				_ = i
			}
		}
	}()
	go func() {
		defer bg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := store.Flush(ctx); err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(stop)
	bg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := written.Load(); got != writers*rounds {
		t.Fatalf("writes = %d, want %d", got, writers*rounds)
	}

	// Drain the rest and verify every page is stored with nothing charged.
	if _, err := store.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if final := accountingOf(store); final != (bufferedAccounting{}) {
		t.Fatalf("final accounting = %+v, want zero", final)
	}
	for i, ref := range refs {
		if got, found, err := store.GetBlock(ctx, ref); err != nil || !found || !bytes.Equal(got, pages[i]) {
			t.Fatalf("page %d lost: %q %v %v", i, got, found, err)
		}
	}
}
