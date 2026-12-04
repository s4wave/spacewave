package provider_spacewave

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/provider/spacewave/packfile/manifest"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	packfile_store "github.com/s4wave/spacewave/db/packfile/store"
	"github.com/s4wave/spacewave/db/packfile/writer"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/sirupsen/logrus"
)

// TestPendingUploadCommitFailure preserves the durable queue and its projection.
func TestPendingUploadCommitFailure(t *testing.T) {
	ctx := t.Context()
	store := &syncMeasuredStore{store: newSyncTestKvStore()}
	syncer := &syncController{store: store, upper: newSyncTestBlockStore()}
	ref, _, err := syncer.upper.PutBlock(ctx, []byte("pending"), nil)
	if err != nil {
		t.Fatal(err)
	}
	marks := []block_store_writeback.Mark{{Hash: ref.GetHash(), Size: 7}}
	injected := errors.New("failed durable commit")
	store.commitErr = injected
	if err := syncer.MarkDirty(ctx, marks); !errors.Is(err, injected) {
		t.Fatalf("mark error: %v", err)
	}
	if first, size, _ := syncer.pendingSnapshot(); !first.IsZero() || size != 0 {
		t.Fatal("failed commit published pending state")
	}
	store.commitErr = nil
	if err := syncer.MarkDirty(ctx, marks); err != nil {
		t.Fatal(err)
	}
	first, size, _ := syncer.pendingSnapshot()
	acquired, err := syncer.scanDirtyCandidates(ctx)
	if err != nil || len(acquired) != 1 {
		t.Fatalf("acquire: %d %v", len(acquired), err)
	}

	// An acknowledgement failure retains both accounting and recoverable work.
	store.commitErr = injected
	if err := syncer.cleanupDirtyCandidates(ctx, acquired); !errors.Is(err, injected) {
		t.Fatalf("ack error: %v", err)
	}
	if at, bytes, _ := syncer.pendingSnapshot(); !at.Equal(first) || bytes != size {
		t.Fatal("failed acknowledgement changed the published queue")
	}
	reopened := &syncController{store: store}
	if err := reopened.updateDirtyState(ctx); err != nil {
		t.Fatal(err)
	}
	if at, bytes, _ := reopened.pendingSnapshot(); !at.Equal(first) || bytes != size {
		t.Fatal("failed acknowledgement changed the reopened queue")
	}
	store.commitErr = nil
	if err := syncer.cleanupDirtyCandidates(ctx, acquired); err != nil {
		t.Fatal(err)
	}
	if err := syncer.MarkDirty(ctx, marks); err != nil {
		t.Fatal(err)
	}
	if err := syncer.cleanupDirtyCandidates(ctx, acquired); err != nil {
		t.Fatal(err)
	}
	if at, bytes, _ := syncer.pendingSnapshot(); at.IsZero() || bytes != size {
		t.Fatal("stale acknowledgement removed a later insertion")
	}
}

// TestPendingUploadCutoff drains its captured backlog while new writes keep arriving.
func TestPendingUploadCutoff(t *testing.T) {
	// Fail any payload read or pack handoff made while a page transaction is open.
	ctx := t.Context()
	store := &syncMeasuredStore{store: newSyncTestKvStore()}
	assertClosed := func() {
		if store.reading.Load() != 0 {
			t.Error("remote work started with a metadata read transaction open")
		}
	}
	syncer := &syncController{
		le: logrus.NewEntry(logrus.New()), store: store, resourceID: "cutoff",
		upper: &syncCountingBlockStore{StoreOps: newSyncTestBlockStore(), onGet: func(*block.BlockRef) { assertClosed() }},
		lower: packfile_store.NewPackfileStore(nil, nil, nil),
	}
	const count = syncDirtyPageLimit*2 + 17
	if err := syncer.MarkDirty(ctx, putQueueBlocks(t, syncer.upper, "", count)); err != nil {
		t.Fatal(err)
	}
	seen := make(map[uint64]bool, count)
	chunks := 0
	_, err := syncer.prepareChunks(ctx, count, false, func(chunk *preparedSyncChunk) error {
		assertClosed()
		chunks++
		for _, queued := range chunk.blocks {
			if queued.sequence > count || seen[queued.sequence] {
				t.Fatalf("invalid captured insertion %d", queued.sequence)
			}
			seen[queued.sequence] = true
		}
		// New writes arrive after every pack.
		// They cannot replace initial work.
		return syncer.MarkDirty(ctx, putQueueBlocks(t, syncer.upper, "later-"+strconv.Itoa(chunks)+"-", 1))
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != count || chunks != 3 {
		t.Fatalf("captured %d/%d in %d packs", len(seen), count, chunks)
	}
}

// TestPendingUploadPagesFillPacks keeps a byte-limited pack open across a page boundary.
func TestPendingUploadPagesFillPacks(t *testing.T) {
	// Size each recorded block so exactly 3000 fit one pack.
	// Pages hold 4096.
	ctx := t.Context()
	const perPack = 3000
	syncer := &syncController{
		le: logrus.NewEntry(logrus.New()), store: newSyncTestKvStore(), resourceID: "fill",
		upper: newSyncTestBlockStore(), lower: packfile_store.NewPackfileStore(nil, nil, nil),
	}
	marks := putQueueBlocks(t, syncer.upper, "", 3*perPack)
	for i := range marks {
		marks[i].Size = syncFlushMaxPackBytes / perPack
	}
	if err := syncer.MarkDirty(ctx, marks); err != nil {
		t.Fatal(err)
	}

	// The second pack spans the first page boundary, so no pack may end there.
	var sizes []int
	_, err := syncer.prepareChunks(ctx, uint64(len(marks)), false, func(chunk *preparedSyncChunk) error {
		sizes = append(sizes, len(chunk.blocks))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sizes) != 3 || sizes[0] != perPack || sizes[1] != perPack || sizes[2] != perPack {
		t.Fatalf("pack sizes %v, want three of %d", sizes, perPack)
	}
}

// TestPendingUploadFlushKeepsConcurrentMarks acknowledges exactly the captured backlog.
func TestPendingUploadFlushKeepsConcurrentMarks(t *testing.T) {
	// Queue two packs of blocks and record the pending deadline.
	ctx := t.Context()
	store := newSyncTestKvStore()
	push := startTestPushServer(t)
	syncer := newPushQueueController(t, store, push)
	const count = int(writer.DefaultMaxBlocksPerPack) + 5
	if err := syncer.MarkDirty(ctx, putQueueBlocks(t, syncer.upper, "initial-", count)); err != nil {
		t.Fatal(err)
	}
	first, _, _ := syncer.pendingSnapshot()

	// Mark one more block while the first pack uploads.
	later := putQueueBlocks(t, syncer.upper, "later-", 1)
	var once sync.Once
	var laterErr error
	push.onUpload = func(*packfile.PushRequest) {
		once.Do(func() { laterErr = syncer.MarkDirty(ctx, later) })
	}
	if err := syncer.FlushNowUnordered(ctx); err != nil {
		t.Fatal(err)
	}
	if laterErr != nil {
		t.Fatal(laterErr)
	}

	// Every captured block uploaded. Only the later block remains, under
	// the original deadline, in the persisted counters and the records.
	var uploaded int
	for _, pack := range push.committed() {
		uploaded += int(pack.req.GetBlockCount()) //nolint:gosec // test counts are small
	}
	if uploaded != count {
		t.Fatalf("uploaded %d blocks, want %d", uploaded, count)
	}
	state := readPersistedPending(t, store)
	if state.GetCount() != 1 || state.GetSizeBytes() != later[0].Size || state.GetPendingSinceNanos() != first.UnixNano() {
		t.Fatalf("persisted queue %v, want one later block pending since %v", state, first)
	}
	remaining, err := syncer.scanDirtyCandidates(ctx)
	if err != nil || len(remaining) != 1 || remaining[0].hash.MarshalString() != later[0].Hash.MarshalString() {
		t.Fatalf("remaining records %d: %v", len(remaining), err)
	}
}

// TestPendingUploadRefusesUnaccountedRecords keeps a store whose queue has no summary.
func TestPendingUploadRefusesUnaccountedRecords(t *testing.T) {
	// Leave a pending record in a store written before queue summaries existed.
	ctx := t.Context()
	store := newSyncTestKvStore()
	syncer := &syncController{store: store, upper: newSyncTestBlockStore()}
	marks := putQueueBlocks(t, syncer.upper, "", 1)
	err := kvtx.RunTransaction(ctx, true,
		func(ctx context.Context) (kvtx.Tx, error) { return store.NewTransaction(ctx, true) },
		func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, []byte("dirty/"+marks[0].Hash.MarshalString()), nil)
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Marking refuses the store instead of replacing the unaccounted record.
	if err := syncer.MarkDirty(ctx, marks); err == nil {
		t.Fatal("mark accepted a queue with no summary")
	}
	if n := countSyncDirtyKeys(t, ctx, store); n != 1 {
		t.Fatalf("refused mark left %d records, want the original 1", n)
	}
}

// putQueueBlocks stores n small blocks and returns their marks.
func putQueueBlocks(t *testing.T, upper block.StoreOps, prefix string, n int) []block_store_writeback.Mark {
	t.Helper()
	marks := make([]block_store_writeback.Mark, 0, n)
	for i := range n {
		data := []byte(prefix + strconv.Itoa(i))
		ref, _, err := upper.PutBlock(t.Context(), data, nil)
		if err != nil {
			t.Fatal(err)
		}
		marks = append(marks, block_store_writeback.Mark{Hash: ref.GetHash(), Size: int64(len(data))})
	}
	return marks
}

// newPushQueueController returns a controller that uploads through the production client.
func newPushQueueController(t *testing.T, store kvtx.Store, push *testPushServer) *syncController {
	t.Helper()
	catalog, err := manifest.New(t.Context(), newSyncTestKvStore())
	if err != nil {
		t.Fatal(err)
	}
	key, peer := generateTestKeypair(t)
	logger := logrus.New()
	logger.SetOutput(io.Discard)
	return &syncController{
		le: logrus.NewEntry(logger), store: store, resourceID: "queue",
		client: func() (*SessionClient, error) {
			return NewSessionClient(http.DefaultClient, push.base, DefaultSigningEnvPrefix, key, peer.String()), nil
		},
		mfst: catalog, lower: push.lower(t), upper: newSyncTestBlockStore(),
	}
}

// readPersistedPending reads the committed queue summary.
func readPersistedPending(t *testing.T, store kvtx.Store) *PendingUploadState {
	t.Helper()
	var state *PendingUploadState
	err := kvtx.RunTransaction(t.Context(), false,
		func(ctx context.Context) (kvtx.Tx, error) { return store.NewTransaction(ctx, false) },
		func(ctx context.Context, tx kvtx.Tx) error {
			var err error
			state, err = readPendingUploadState(ctx, tx)
			return err
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// TestSessionPeerFillClosesAttestGate checks that a block a Session read
// fills from a peer joins the upload queue and closes the attest gate. A
// root attested while the cache held an unqueued peer-served block the cloud
// lacks would let the collector free the only copy of a block that root
// reaches. The gate acknowledges a queued block only once a resident index of
// the catalog holds it, so the peer-served block the catalog lacks stays
// queued.
func TestSessionPeerFillClosesAttestGate(t *testing.T) {
	// Wrap an empty cache as the block store tracker does, over a catalog of
	// one block.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lower := newSyncTestLowerPackfileStore(t, map[string][]byte{"held": []byte("catalog-held")})
	syncer := &syncController{le: logrus.NewEntry(logrus.New()), store: newSyncTestKvStore(), upper: newSyncTestBlockStore(), lower: lower}
	writes, fills := syncer.markCache(syncer.upper)
	cloud := newSyncTestBlockStore()
	store := &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("test", block.NewWriteCacheOverlay(ctx, nil, cloud, writes, syncer.uploadsSettled))},
		cacheStore:      syncer.upper,
		peerFills:       fills,
		cloudStore:      cloud,
	}
	if settled, err := syncer.uploadsSettled(ctx); err != nil || !settled {
		t.Fatalf("empty cache settled %v err %v, want settled", settled, err)
	}

	// Serve a block only the cloud holds with no peer: the fill leaves the
	// gate open.
	cloudRef, _, err := cloud.PutBlock(ctx, []byte("cloud-served"), nil)
	if err != nil {
		t.Fatal(err)
	}
	cloudOnly, err := store.newSessionBlockStore(func() block.StoreOps { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if data, found, err := cloudOnly.GetBlock(ctx, cloudRef); err != nil || !found || string(data) != "cloud-served" {
		t.Fatalf("cloud read = %q/%v/%v", data, found, err)
	}
	if found, err := syncer.upper.GetBlockExists(ctx, cloudRef); err != nil || !found {
		t.Fatalf("cloud fill cached %v err %v, want cached", found, err)
	}
	if settled, err := syncer.uploadsSettled(ctx); err != nil || !settled {
		t.Fatalf("cloud fill settled %v err %v, want settled", settled, err)
	}

	// Serve a block only a peer holds through a Session.
	peer := newSyncTestBlockStore()
	ref, _, err := peer.PutBlock(ctx, []byte("peer-served"), nil)
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.newSessionBlockStore(func() block.StoreOps { return peer })
	if err != nil {
		t.Fatal(err)
	}
	if data, found, err := session.GetBlock(ctx, ref); err != nil || !found || string(data) != "peer-served" {
		t.Fatalf("peer read = %q/%v/%v", data, found, err)
	}

	// The fill marks the block before the read returns, which closes the
	// gate.
	if settled, err := syncer.uploadsSettled(ctx); err != nil || settled {
		t.Fatalf("peer fill settled %v err %v, want the attest gate closed", settled, err)
	}
	if found, err := syncer.upper.GetBlockExists(ctx, ref); err != nil || !found {
		t.Fatalf("peer fill cached %v err %v, want cached", found, err)
	}
	if count := readPersistedPending(t, syncer.store).GetCount(); count != 1 {
		t.Fatalf("peer fill queued %d blocks, want 1", count)
	}

	// Write a block the catalog holds: it stays queued while no index of the
	// catalog is resident, since the gate loads none.
	heldRef, _, err := store.Store.PutBlock(ctx, []byte("catalog-held"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if settled, err := syncer.uploadsSettled(ctx); err != nil || settled {
		t.Fatalf("catalog-held write settled %v err %v, want closed", settled, err)
	}
	if count := readPersistedPending(t, syncer.store).GetCount(); count != 2 {
		t.Fatalf("catalog-held write queued %d blocks, want 2", count)
	}

	// With the catalog's index resident the gate acknowledges the held
	// block, and the peer-served block keeps it closed and stays queued.
	if exists, err := lower.GetBlockExistsBatch(ctx, []*block.BlockRef{heldRef}); err != nil || !exists[0] {
		t.Fatalf("catalog probe = %v/%v, want held", exists, err)
	}
	if settled, err := syncer.uploadsSettled(ctx); err != nil || settled {
		t.Fatalf("resident catalog settled %v err %v, want closed on the peer-served block", settled, err)
	}
	if count := readPersistedPending(t, syncer.store).GetCount(); count != 1 {
		t.Fatalf("resident catalog left %d blocks queued, want the peer-served block", count)
	}
}

// queueReadingVolume stores each block in a Volume, owned by the cache bucket,
// then reads the upload queue before the write returns: a read between a
// cache write and anything that follows it.
type queueReadingVolume struct {
	*volume_kvtx.Volume
	// read reads the queue.
	read func()
}

// PutBlock stores the block, then reads the queue.
func (g queueReadingVolume) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, existed, err := g.PrepareOwnedBlock(ctx, "cache", data, opts)
	g.read()
	return ref, existed, err
}

// TestCacheWriteQueuesInItsTransaction checks that a cache write and a cache
// fill are queued for upload in the Volume transaction that stores them, so
// no read of the queue sees the block stored and unqueued, and a crash cannot
// keep one without the other.
func TestCacheWriteQueuesInItsTransaction(t *testing.T) {
	for _, opts := range []*block.PutOpts{{RefsKnown: true}, {RefsKnown: true, CacheFill: true}} {
		// Open a Volume holding the cache's blocks and the upload queue.
		ctx := t.Context()
		vol, err := volume_kvtx.NewVolume(ctx, "test/cache", store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), &store_kvtx.Config{}, false, false, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = vol.Close() })
		queue, release, err := vol.AccessObjectStore(ctx, "test/queue", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		syncer := &syncController{le: logrus.NewEntry(logrus.New()), store: queue, queueID: "test/queue"}

		// Read the queue as the Volume's write returns.
		var queued []bool
		upper := queueReadingVolume{Volume: vol, read: func() {
			tx, err := queue.NewTransaction(ctx, false)
			if err != nil {
				t.Error(err)
				return
			}
			defer tx.Discard()
			mark, err := readUploadWatermark(ctx, tx)
			if err != nil {
				t.Error(err)
			}
			queued = append(queued, mark.low <= mark.last)
		}}
		syncer.upper = upper
		writes, fills := syncer.markCache(upper)
		store := writes
		if opts.GetCacheFill() {
			store = fills
		}
		if _, _, err := store.PutBlock(ctx, []byte("cached"), opts); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(queued, []bool{true}) {
			t.Fatalf("cache fill %v: queue reads %v as the block is stored, want [true]", opts.GetCacheFill(), queued)
		}
	}
}

// gateReadingStore stores each block in a store that runs no Volume
// transaction, so the write's marker stays unapplied, then reads the attest
// gate before the write returns and MarkDirty queues the block.
type gateReadingStore struct {
	block.StoreOps
	// read reads the gate.
	read func()
}

// PutBlock stores the block, then reads the gate.
func (g gateReadingStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	ref, existed, err := g.StoreOps.PutBlock(ctx, data, opts)
	g.read()
	return ref, existed, err
}

// TestUnmarkedCacheWriteClosesAttestGate checks that a cache write the store
// below stores without applying its marker keeps the attest gate closed until
// MarkDirty has queued it, and that the Land's own write does not close the
// gate on itself. A root attested in between would let the collector free the
// only copy of the unqueued block.
func TestUnmarkedCacheWriteClosesAttestGate(t *testing.T) {
	// Read the gate as a write that reached no Volume transaction returns.
	ctx := t.Context()
	syncer := &syncController{le: logrus.NewEntry(logrus.New()), store: newSyncTestKvStore(), queueID: "test/queue"}
	var settled []bool
	upper := gateReadingStore{StoreOps: newSyncTestBlockStore(), read: func() {
		ok, err := syncer.uploadsSettled(ctx)
		if err != nil {
			t.Error(err)
		}
		settled = append(settled, ok)
	}}
	syncer.upper = upper
	writes, _ := syncer.markCache(upper)
	if _, _, err := writes.PutBlock(ctx, []byte("unmarked"), &block.PutOpts{RefsKnown: true}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(settled, []bool{false}) {
		t.Fatalf("gate reads %v as the unmarked block is stored, want [false]", settled)
	}

	// On an empty queue, a Land's own write leaves the gate settled, and any
	// other write in flight closes it.
	empty := &syncController{le: logrus.NewEntry(logrus.New()), store: newSyncTestKvStore(), queueID: "test/queue"}
	tx, err := empty.store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	end := empty.BeginWrite()
	landCtx, _ := kvtx.WithBlockMarker(ctx, empty)
	if ok, err := empty.AttestSettled(landCtx, tx); err != nil || !ok {
		t.Fatalf("Land's own write: settled %v err %v, want settled", ok, err)
	}
	if ok, err := empty.AttestSettled(ctx, tx); err != nil || ok {
		t.Fatalf("other write in flight: settled %v err %v, want closed", ok, err)
	}
	end()
	if ok, err := empty.AttestSettled(ctx, tx); err != nil || !ok {
		t.Fatalf("no write in flight: settled %v err %v, want settled", ok, err)
	}
}
