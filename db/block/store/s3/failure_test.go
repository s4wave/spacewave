//go:build !tinygo

package block_store_s3

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/sirupsen/logrus"
)

// TestObjectVersionsNeedsMarker checks that a version listing that says it is
// truncated and names no next key is an error, rather than the first page read
// again forever.
func TestObjectVersionsNeedsMarker(t *testing.T) {
	// Answer every listing with the same truncated page.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "<ListVersionsResult><IsTruncated>true</IsTruncated>"+
			"<Version><Key>p/a</Key><VersionId>v1</VersionId></Version></ListVersionsResult>")
	}))
	t.Cleanup(srv.Close)

	// The listing fails before the deadline a repeating one would reach.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	versions, err := newTestClient(t, srv).ObjectVersions(ctx, "bucket", "p/a")
	if err == nil || ctx.Err() != nil {
		t.Fatalf("versions = %d entries, %v, context %v; want an error at once", len(versions), err, ctx.Err())
	}
}

// stoppingKV is a store whose write transactions fail once left of them
// opened, as a process stopped there leaves it.
type stoppingKV struct {
	kvtx.Store
	left atomic.Int64
}

// NewTransaction opens a transaction, or fails a write past the last one left.
func (s *stoppingKV) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	if write && s.left.Add(-1) < 0 {
		return nil, errors.New("stopped")
	}
	return s.Store.NewTransaction(ctx, write)
}

// TestInterruptedFirstListing stops the first listing of a bucket after each
// of its index writes. The next load, in the same process or after a restart,
// must find the packs the stopped listing left out: a sole writer's table that
// holds a pack is not listed again on its own.
func TestInterruptedFirstListing(t *testing.T) {
	// Write more packs than one index write records.
	ctx := t.Context()
	_, client := newFakeBucket(t, nil)
	writer := newTestPackStore(t, client)
	var refs []*block.BlockRef
	for i := range indexFlushEntries + 8 {
		ref, _, err := writer.PutBlock(ctx, []byte("block "+strconv.Itoa(i)), nil)
		if err != nil {
			t.Fatal(err)
		}
		refs = append(refs, ref)
	}

	// Stop the listing after each write, then read every block.
	for stop := range int64(6) {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("stop=%d/restart=%v", stop, restart), func(t *testing.T) {
				// Stop the first load partway.
				kv := &stoppingKV{Store: hashmap.NewHashmapKvtx(hashmap.NewBTreeMap[[]byte]())}
				kv.left.Store(stop)
				s := newIndexedStore(t, client, kv)
				stopped := s.Preload(ctx)

				// Load again with the index writable.
				kv.left.Store(1 << 30)
				if restart {
					s.Close()
					s = newIndexedStore(t, client, kv)
				}
				exists, err := s.GetBlockExistsBatch(ctx, refs)
				if err != nil {
					t.Fatal(err)
				}
				missing := 0
				for _, ok := range exists {
					if !ok {
						missing++
					}
				}
				if missing != 0 {
					t.Fatalf("%d of %d blocks read as missing after a listing stopped with %v", missing, len(refs), stopped)
				}
			})
		}
	}
}

// holdingPack holds the range reads of one object until release closes or
// their context ends.
type holdingPack struct {
	ObjectStore
	key     atomic.Pointer[string]
	release chan struct{}
	holding atomic.Int64
}

// GetObjectRange reads a range, holding the read of the held object.
func (h *holdingPack) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	// Hold a read of the held object.
	if held := h.key.Load(); held != nil && *held == key {
		h.holding.Add(1)
		select {
		case <-h.release:
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		}
	}

	// Read the range.
	return h.ObjectStore.GetObjectRange(ctx, bucket, key, off, length)
}

// TestFailedBatchKeepsJoinedRead ends a batch over two packs with its
// callback's error while a second reader waits on the batch's read of the
// other pack. That reader reads its block afresh rather than fail with the
// batch's cancel.
func TestFailedBatchKeepsJoinedRead(t *testing.T) {
	// Write two packs, and open a reader that holds reads of the second.
	ctx := t.Context()
	_, client := newFakeBucket(t, nil)
	kv := hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]())
	w := newIndexedStore(t, client, kv)
	a, b := adoptBlocks(ctx, t, w, "a", 1)[0], adoptBlocks(ctx, t, w, "b", 1)[0]
	objs := &holdingPack{ObjectStore: client, release: make(chan struct{})}
	s := NewPackStore(logrus.NewEntry(logrus.New()), objs, "bucket", "p/", &PackStoreOptions{KeepPacks: true, Index: kv, RefreshInterval: time.Hour})
	t.Cleanup(s.Close)
	if err := s.Preload(ctx); err != nil {
		t.Fatal(err)
	}
	held := PackObjectKey("p/", packOf(t, s, b))
	objs.key.Store(&held)

	// Start the batch. Its callback fails on a once a reader joined b.
	errStop, joined, batch := errors.New("stop"), make(chan struct{}), make(chan error, 1)
	go func() {
		batch <- s.GetStoredBlockBatch(ctx, []*block.BlockRef{a, b}, func(i int, _ *block.StoredBlock, err error) error {
			if i != 0 {
				return err
			}
			<-joined
			return errStop
		})
	}()
	waiters := func() int {
		s.extentReads.mtx.Lock()
		defer s.extentReads.mtx.Unlock()
		f := s.extentReads.m[string(packfile.BlockKey(b.GetHash()))]
		if f == nil || !f.owned {
			return -1
		}
		return f.waiters
	}
	waitFor(t, "the batch reads b", func() bool { return objs.holding.Load() == 1 && waiters() == 0 })

	// Join b, then end the batch.
	type result struct {
		stored *block.StoredBlock
		err    error
	}
	alone := make(chan result, 1)
	go func() {
		stored, err := s.GetStoredBlock(ctx, b)
		alone <- result{stored, err}
	}()
	waitFor(t, "the single read joins the batch", func() bool { return waiters() == 1 })
	close(joined)
	if err := <-batch; !errors.Is(err, errStop) {
		t.Fatalf("batch = %v, want its callback's error", err)
	}

	// The joined reader reads b itself.
	close(objs.release)
	if got := <-alone; got.err != nil || got.stored == nil || string(got.stored.Data) != "b block 0" {
		t.Fatalf("joined read = %v, %v; want b block 0", got.stored, got.err)
	}
}

// TestCleanerKeepsUnreadablePack retires two sparse packs, one with a live
// block whose bytes are damaged. The cleaner must reclaim the sound one, keep
// the damaged one registered with its readable blocks, and not download it
// again each step.
func TestCleanerKeepsUnreadablePack(t *testing.T) {
	// Run the continuous cleaner without its waits.
	ctx := t.Context()
	prev := SwapReclaimMode(ReclaimContinuous)
	t.Cleanup(func() { SetReclaimMode(prev) })
	bucket, client := newFakeBucket(t, nil)
	s := continuousStore(t, client, newIndexKV(t, "sqlite"))
	defer s.Close()

	// Write two packs and free most of each.
	l := newLiveSet()
	bad := l.put(ctx, t, s, churnDatas("bad", 10, 200)...)
	good := l.put(ctx, t, s, churnDatas("good", 10, 200)...)
	badPack, goodPack := packOf(t, s, bad[0]), packOf(t, s, good[0])
	for _, freed := range [][]*block.BlockRef{bad[:6], good[:6]} {
		l.free(freed...)
		s.ObserveRemoved(freed)
	}
	if err := s.drainRemoved(ctx, l.live); err != nil {
		t.Fatal(err)
	}
	recountRound(t, s, l)

	// Damage one live block of the first pack, and count its later reads.
	var reads atomic.Int64
	badKey := PackObjectKey(s.prefix, badPack)
	bucket.mtx.Lock()
	damaged := strings.Replace(bucket.objects[badKey], "bad block 7", "BAD block 7", 1)
	if damaged == bucket.objects[badKey] {
		t.Fatal("the pack holds no plain bytes to damage")
	}
	bucket.objects[badKey] = damaged
	bucket.before = func(r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, badKey) {
			reads.Add(1)
		}
	}
	bucket.mtx.Unlock()

	// Step until the sound pack is gone, and note the reads of the damaged
	// one. Later steps read it no more.
	now := time.Now()
	step := func(n int) int64 {
		for range n {
			if err := s.continuousStep(ctx, l.live, now); err != nil {
				t.Fatalf("cleaner step: %v", err)
			}
		}
		return reads.Load()
	}
	tried := step(4)
	if later := step(4); tried == 0 || later != tried {
		t.Fatalf("the cleaner read the damaged pack %d times, then %d more", tried, later-tried)
	}
	if _, known := s.index.heldState(goodPack); known {
		t.Fatal("the sound pack is still held beside the damaged one")
	}
	if st := heldStateOf(t, s, badPack); st != PackRegistered {
		t.Fatalf("damaged pack state = %v, want registered", st)
	}

	// Every other live block still reads.
	l.free(bad[7])
	assertAllLiveReadable(t, s, l)
}
