package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/bstore"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	block_store_filesegment "github.com/s4wave/spacewave/db/block/store/filesegment"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/db/packfile"
)

// TestDurabilityFenceUnsettledWhileLinkedLanePendingAfterFlush verifies that
// the durability fence reports NOT settled while linkedLane still has pending
// or in-flight chunks even after FlushNow succeeds, and reports settled only
// after both FlushNow and linkedLane finish uploading.
func TestDurabilityFenceUnsettledWhileLinkedLanePendingAfterFlush(t *testing.T) {
	// Hold the linked lane upload in flight while allowing the dirty flush.
	ctx := t.Context()
	push := startTestPushServer(t)
	laneUploading, releaseLane := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseLane) })
	t.Cleanup(release)
	var held atomic.Bool
	push.onUpload = func(*packfile.PushRequest) {
		if held.CompareAndSwap(false, true) {
			close(laneUploading)
			<-releaseLane
		}
	}

	// Link a multi-chunk file and wait for the linked lane upload to block.
	s, xfrm := newLinkedTestController(t, push, newSyncTestKvStore())
	idx := s.linked.files.GetIndex()
	linkTestFile(t, idx, xfrm, "", testFileData(3<<20, 11))
	chunks := indexedRefs(t, s.linked)
	if len(chunks) < 2 {
		t.Fatalf("linked %d chunks, want at least 2", len(chunks))
	}
	startLinkedLane(t, s.linked)
	select {
	case <-laneUploading:
	case <-time.After(10 * time.Second):
		t.Fatal("linked lane did not start uploading")
	}

	// Flush a dirty cache block while the linked lane pack is still in flight.
	addSyncChunkBlocks(t, ctx, s.store, s.upper, 1)
	if err := s.FlushNow(ctx); err != nil {
		t.Fatalf("FlushNow while linked lane uploads: %v", err)
	}

	// Confirm CheckDurabilityFence reports NOT settled even after FlushNow.
	bs := &BlockStore{syncer: s}
	st, err := bs.CheckDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("CheckDurabilityFence error: %v", err)
	}
	if st.Settled {
		t.Fatalf("CheckDurabilityFence reported settled while linked chunks are in flight: %+v", st)
	}
	if st.DirtyPendingCount != 0 {
		t.Fatalf("DirtyPendingCount = %d, want 0 after FlushNow", st.DirtyPendingCount)
	}
	if st.LinkedPendingCount == 0 {
		t.Fatalf("LinkedPendingCount = 0, want > 0 while linked chunks are in flight")
	}

	// Start WaitDurabilityFence and confirm it blocks until linkedLane completes.
	waitDone := make(chan struct {
		st  DurabilityFenceStatus
		err error
	}, 1)
	go func() {
		wst, werr := bs.WaitDurabilityFence(ctx)
		waitDone <- struct {
			st  DurabilityFenceStatus
			err error
		}{st: wst, err: werr}
	}()
	select {
	case res := <-waitDone:
		t.Fatalf("WaitDurabilityFence returned before linked lane settled: %+v, err=%v", res.st, res.err)
	case <-time.After(100 * time.Millisecond):
	}

	// Release the linked upload and verify WaitDurabilityFence settles cleanly.
	release()
	select {
	case res := <-waitDone:
		if res.err != nil {
			t.Fatalf("WaitDurabilityFence error: %v", res.err)
		}
		if !res.st.Settled || res.st.DirtyPendingCount != 0 || res.st.LinkedPendingCount != 0 || res.st.LinkedReconciling {
			t.Fatalf("WaitDurabilityFence status = %+v, want settled with zero pending", res.st)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WaitDurabilityFence did not return after releasing linked lane")
	}

	// Confirm every linked chunk is in the cloud catalog and Check agrees.
	requireInCloud(t, s, chunks, true)
	st, err = bs.CheckDurabilityFence(ctx)
	if err != nil || !st.Settled {
		t.Fatalf("CheckDurabilityFence after settle = %+v, err=%v; want settled", st, err)
	}
}

// TestDurabilityFenceUnsettledWhileLinkedReconcilePendingOrRunning verifies
// that a pending or in-progress linked-lane reconcile prevents reporting
// settled even when both dirty and linked queues report zero entries.
func TestDurabilityFenceUnsettledWhileLinkedReconcilePendingOrRunning(t *testing.T) {
	// Link a file directly into the index without queueing its chunks, leaving
	// only the initial reconcile flag to discover and upload them.
	ctx := t.Context()
	push := startTestPushServer(t)
	kv := newSyncTestKvStore()
	pausing := &pausingReadStore{Store: kv, paused: make(chan struct{}), release: make(chan struct{})}
	s, xfrm := newLinkedTestController(t, push, pausing)
	unqueued := block_store_filesegment.NewIndex(kv, nil)
	linkTestFile(t, unqueued, xfrm, "", testFileData(2<<20, 12))
	kept := indexedRefs(t, s.linked)
	bs := &BlockStore{syncer: s}

	// Check before reconcile runs: pending is 0, but reconcile is still due.
	st, err := bs.CheckDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("CheckDurabilityFence before reconcile: %v", err)
	}
	if st.Settled || !st.LinkedReconciling {
		t.Fatalf("status before reconcile = %+v, want Settled=false LinkedReconciling=true", st)
	}

	// Pause reconcile mid-read and confirm CheckDurabilityFence stays unsettled.
	pausing.pauseAt.Store(pausing.reads.Load() + 1)
	startLinkedLane(t, s.linked)
	release := sync.OnceFunc(func() { close(pausing.release) })
	t.Cleanup(release)
	select {
	case <-pausing.paused:
	case <-time.After(10 * time.Second):
		t.Fatal("linked reconcile did not pause")
	}
	st, err = bs.CheckDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("CheckDurabilityFence while reconciling: %v", err)
	}
	if st.Settled || !st.LinkedReconciling {
		t.Fatalf("status while reconciling = %+v, want Settled=false LinkedReconciling=true", st)
	}

	// Release reconcile, advance the manifest pull sequence, and wait to settle.
	release()
	if err := s.applyManifestDelta(ctx, nil, nil, 42); err != nil {
		t.Fatalf("apply manifest cursor: %v", err)
	}
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("WaitDurabilityFence after reconcile release: %v", err)
	}
	if !st.Settled || st.LinkedReconciling || st.CatalogSequence != 42 {
		t.Fatalf("status after settle = %+v, want Settled=true CatalogSequence=42", st)
	}
	requireInCloud(t, s, kept, true)
}

// TestDurabilityFencePropagatesLinkedLaneUploadError verifies that a linked
// upload failure fails closed on both WaitDurabilityFence and
// CheckDurabilityFence, and clears once the upload succeeds.
func TestDurabilityFencePropagatesLinkedLaneUploadError(t *testing.T) {
	// Serve a push server that rejects uploads while failPush is true.
	ctx := t.Context()
	push := newTestPushServer(t, "")
	var failPush atomic.Bool
	failPush.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failPush.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		push.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	push.base = srv.URL

	// Link a file and run WaitDurabilityFence while the server fails pushes.
	s, xfrm := newLinkedTestController(t, push, newSyncTestKvStore())
	linkTestFile(t, s.linked.files.GetIndex(), xfrm, "", testFileData(2<<20, 13))
	bs := &BlockStore{syncer: s}
	st, err := bs.WaitDurabilityFence(ctx)
	if err == nil {
		t.Fatalf("WaitDurabilityFence succeeded while linked upload failed: %+v", st)
	}
	if st.Settled || st.LinkedErr == nil || st.LinkedPendingCount == 0 {
		t.Fatalf("status on linked error = %+v, want Settled=false LinkedErr!=nil LinkedPendingCount>0", st)
	}

	// CheckDurabilityFence must also report the recorded linked upload error.
	st, err = bs.CheckDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("CheckDurabilityFence error: %v", err)
	}
	if st.Settled || st.LinkedErr == nil || st.LinkedPendingCount == 0 {
		t.Fatalf("CheckDurabilityFence after linked error = %+v, want unsettled with LinkedErr", st)
	}

	// Restore the server and verify WaitDurabilityFence uploads and clears LinkedErr.
	failPush.Store(false)
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("WaitDurabilityFence after server recovery: %v", err)
	}
	if !st.Settled || st.LinkedErr != nil || st.LinkedPendingCount != 0 {
		t.Fatalf("status after recovery = %+v, want Settled=true LinkedErr=nil", st)
	}
	requireInCloud(t, s, indexedRefs(t, s.linked), true)
}

// TestDurabilityFencePropagatesLinkedStaleError verifies that a linked file
// mutated on disk without re-linking fails closed with errLinkedStale until
// the changed file is linked again and uploaded.
func TestDurabilityFencePropagatesLinkedStaleError(t *testing.T) {
	// Link a file, then overwrite its contents on disk so indexed ranges go stale.
	ctx := t.Context()
	push := startTestPushServer(t)
	s, xfrm := newLinkedTestController(t, push, newSyncTestKvStore())
	idx := s.linked.files.GetIndex()
	path := linkTestFile(t, idx, xfrm, "", testFileData(2<<20, 14))
	updated := testFileData(2<<20, 15)
	if err := os.WriteFile(path, updated, 0o644); err != nil {
		t.Fatalf("overwrite linked file: %v", err)
	}

	// WaitDurabilityFence must propagate errLinkedStale and leave Settled false.
	bs := &BlockStore{syncer: s}
	st, err := bs.WaitDurabilityFence(ctx)
	if !errors.Is(err, errLinkedStale) {
		t.Fatalf("WaitDurabilityFence err = %v, want errLinkedStale", err)
	}
	if st.Settled || !errors.Is(st.LinkedErr, errLinkedStale) {
		t.Fatalf("status on stale file = %+v, want Settled=false LinkedErr=errLinkedStale", st)
	}

	// Re-link the mutated file and verify WaitDurabilityFence now settles cleanly.
	linkTestFile(t, idx, xfrm, path, updated)
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil {
		t.Fatalf("WaitDurabilityFence after re-link: %v", err)
	}
	if !st.Settled || st.LinkedErr != nil {
		t.Fatalf("status after re-link = %+v, want settled with LinkedErr=nil", st)
	}
	requireInCloud(t, s, indexedRefs(t, s.linked), true)
}

// TestDurabilityFencePropagatesSyncControllerFlushErrorAndHeldCorruptBlock
// verifies both dirty-lane upload failures and held corrupt dirty blocks fail
// closed and surface through FlushErr until resolved.
func TestDurabilityFencePropagatesSyncControllerFlushErrorAndHeldCorruptBlock(t *testing.T) {
	// Inject a dirty-lane upload error first.
	ctx := t.Context()
	push := newTestPushServer(t, "")
	var failPush atomic.Bool
	failPush.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failPush.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		push.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	push.base = srv.URL

	// Add a dirty block and confirm WaitDurabilityFence fails closed with FlushErr.
	s, _ := newLinkedTestController(t, push, newSyncTestKvStore())
	addSyncChunkBlocks(t, ctx, s.store, s.upper, 1)
	bs := &BlockStore{syncer: s}
	st, err := bs.WaitDurabilityFence(ctx)
	if err == nil {
		t.Fatalf("WaitDurabilityFence succeeded during dirty push outage: %+v", st)
	}
	if st.Settled || st.FlushErr == nil || st.DirtyPendingCount == 0 {
		t.Fatalf("status during outage = %+v, want Settled=false FlushErr!=nil DirtyPendingCount>0", st)
	}
	chk, err := bs.CheckDurabilityFence(ctx)
	if err != nil || chk.Settled || chk.FlushErr == nil {
		t.Fatalf("CheckDurabilityFence during outage = %+v, err=%v; want unsettled with FlushErr", chk, err)
	}

	// Recover the server and verify WaitDurabilityFence settles cleanly.
	failPush.Store(false)
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil || !st.Settled || st.FlushErr != nil {
		t.Fatalf("WaitDurabilityFence after recovery = %+v, err=%v; want settled", st, err)
	}

	// Corrupt a new dirty block in upper and verify *heldError fails closed.
	goodUpper := s.upper
	badData := []byte("corrupt dirty durability block")
	badRef, _, err := goodUpper.PutBlock(ctx, badData, nil)
	if err != nil {
		t.Fatalf("put dirty block: %v", err)
	}
	if err := s.MarkDirty(ctx, []block_store_writeback.Mark{{Hash: badRef.GetHash(), Size: int64(len(badData))}}); err != nil {
		t.Fatalf("mark dirty: %v", err)
	}
	s.upper = &corruptUpperStore{StoreOps: goodUpper, bad: badRef.GetHash()}
	st, err = bs.WaitDurabilityFence(ctx)
	if !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("WaitDurabilityFence on corrupt block err = %v, want ErrBlockCorrupt", err)
	}
	if st.Settled || !errors.Is(st.FlushErr, block.ErrBlockCorrupt) {
		t.Fatalf("status on corrupt block = %+v, want Settled=false FlushErr=ErrBlockCorrupt", st)
	}
	chk, err = bs.CheckDurabilityFence(ctx)
	if err != nil || chk.Settled || !errors.Is(chk.FlushErr, block.ErrBlockCorrupt) {
		t.Fatalf("CheckDurabilityFence on corrupt block = %+v, err=%v; want ErrBlockCorrupt", chk, err)
	}
}

// TestDurabilityFenceRespectsInFlightWriteAndPendingPublications verifies that
// an in-flight BeginWrite or an unpublished SharedObject obligation prevents
// reporting settled until cleared.
func TestDurabilityFenceRespectsInFlightWriteAndPendingPublications(t *testing.T) {
	// Start from a settled controller with no linked chunks.
	ctx := t.Context()
	push := startTestPushServer(t)
	s, _ := newLinkedTestController(t, push, newSyncTestKvStore())
	bs := &BlockStore{syncer: s}
	if st, err := bs.WaitDurabilityFence(ctx); err != nil || !st.Settled {
		t.Fatalf("initial WaitDurabilityFence = %+v, err=%v; want settled", st, err)
	}

	// Hold BeginWrite open and confirm CheckDurabilityFence reports unsettled.
	endWrite := s.BeginWrite()
	st, err := bs.CheckDurabilityFence(ctx)
	if err != nil || st.Settled {
		t.Fatalf("CheckDurabilityFence during BeginWrite = %+v, err=%v; want unsettled", st, err)
	}

	// WaitDurabilityFence must wait for endWrite rather than returning early.
	waitDone := make(chan error, 1)
	go func() {
		wst, werr := bs.WaitDurabilityFence(ctx)
		if werr == nil && !wst.Settled {
			werr = errors.New("wait returned unsettled without error")
		}
		waitDone <- werr
	}()
	select {
	case werr := <-waitDone:
		t.Fatalf("WaitDurabilityFence returned while BeginWrite active: %v", werr)
	case <-time.After(50 * time.Millisecond):
	}
	endWrite()
	select {
	case werr := <-waitDone:
		if werr != nil {
			t.Fatalf("WaitDurabilityFence after endWrite: %v", werr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitDurabilityFence did not wake after endWrite")
	}

	// Register a pending SharedObject publication and verify unsettled status.
	host := &cloudSOHost{}
	s.setPublication(host, &api.PendingSOPublication{FirstPendingUnixMilli: time.Now().UnixMilli()})
	st, err = bs.CheckDurabilityFence(ctx)
	if err != nil || st.Settled || st.PendingPublications != 1 {
		t.Fatalf("CheckDurabilityFence with pending publication = %+v, err=%v; want PendingPublications=1", st, err)
	}

	// Clear the publication and verify WaitDurabilityFence settles cleanly.
	s.setPublication(host, nil)
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil || !st.Settled || st.PendingPublications != 0 {
		t.Fatalf("WaitDurabilityFence after clearing publication = %+v, err=%v; want settled", st, err)
	}
}

// TestDurabilityFenceCallerCancelDoesNotPoisonErrors verifies that a short
// caller timeout on WaitDurabilityFence returns context.DeadlineExceeded
// without recording a false upload error on the sync controller or linked lane.
func TestDurabilityFenceCallerCancelDoesNotPoisonErrors(t *testing.T) {
	// Hold the linked upload in flight while a bounded WaitDurabilityFence times out.
	ctx := t.Context()
	push := startTestPushServer(t)
	laneUploading, releaseLane := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseLane) })
	t.Cleanup(release)
	var held atomic.Bool
	push.onUpload = func(*packfile.PushRequest) {
		if held.CompareAndSwap(false, true) {
			close(laneUploading)
			<-releaseLane
		}
	}
	s, xfrm := newLinkedTestController(t, push, newSyncTestKvStore())
	linkTestFile(t, s.linked.files.GetIndex(), xfrm, "", testFileData(2<<20, 16))
	startLinkedLane(t, s.linked)
	select {
	case <-laneUploading:
	case <-time.After(10 * time.Second):
		t.Fatal("linked lane did not start uploading")
	}

	// Time out WaitDurabilityFence and check that LinkedErr stays nil.
	bs := &BlockStore{syncer: s}
	shortCtx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	st, err := bs.WaitDurabilityFence(shortCtx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitDurabilityFence err = %v, want DeadlineExceeded", err)
	}
	if st.Settled || st.LinkedErr != nil || st.FlushErr != nil {
		t.Fatalf("status after caller timeout = %+v, want Settled=false FlushErr=nil LinkedErr=nil", st)
	}

	// Release the upload and confirm the fence settles with no lingering error.
	release()
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil || !st.Settled || st.LinkedErr != nil || st.FlushErr != nil {
		t.Fatalf("WaitDurabilityFence after release = %+v, err=%v; want settled", st, err)
	}
}

// TestBlockStoreAndProviderAccountDurabilityFenceFailClosed verifies that nil,
// unconfigured, unmounted, and closed BlockStore or ProviderAccount handles
// fail closed with ErrDurabilityFenceUnavailable, while mounted stores work.
func TestBlockStoreAndProviderAccountDurabilityFenceFailClosed(t *testing.T) {
	// Nil and unconfigured BlockStore handles must fail closed.
	ctx := t.Context()
	var nilStore *BlockStore
	for name, bs := range map[string]*BlockStore{
		"nil-store":          nilStore,
		"unconfigured-store": {},
	} {
		if st, err := bs.CheckDurabilityFence(ctx); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
			t.Fatalf("%s CheckDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", name, st, err)
		}
		if st, err := bs.WaitDurabilityFence(ctx); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
			t.Fatalf("%s WaitDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", name, st, err)
		}
	}

	// Nil, zero-value, empty-ID, and unmounted ProviderAccount checks must fail closed.
	var nilAccount *ProviderAccount
	if st, err := nilAccount.CheckDurabilityFence(ctx, "so-1"); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("nil account CheckDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
	zeroAccount := &ProviderAccount{}
	if st, err := zeroAccount.WaitDurabilityFence(ctx, "so-1"); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("zero account WaitDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}

	// Mount a tracker whose handle is withdrawn (nil value) and one that is live.
	push := startTestPushServer(t)
	s, xfrm := newLinkedTestController(t, push, newSyncTestKvStore())
	mounted := &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("mounted", newSyncTestBlockStore())},
		syncer:          s,
	}
	acc := &ProviderAccount{}
	acc.bstores = keyed.NewKeyedRefCount(func(id string) (keyed.Routine, *bstoreTracker) {
		tkr := &bstoreTracker{
			a:         acc,
			id:        id,
			bstoreCtr: ccontainer.NewCContainer[*BlockStore](nil),
			errCh:     make(chan error, 1),
		}
		if id == SobjectBlockStoreID("live-space") {
			tkr.bstoreCtr.SetValue(mounted)
		}
		return func(rctx context.Context) error { <-rctx.Done(); return nil }, tkr
	})
	acc.bstores.SetContext(ctx, true)
	t.Cleanup(acc.bstores.ClearContext)

	// Unmounted and empty-ID requests must fail closed without creating a tracker.
	if st, err := acc.CheckDurabilityFence(ctx, ""); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("empty ID CheckDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
	if st, err := acc.CheckDurabilityFence(ctx, "missing-space"); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("unmounted CheckDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
	if st, err := acc.WaitDurabilityFence(ctx, "missing-space"); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("unmounted WaitDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
	if _, ok := acc.bstores.GetKey(SobjectBlockStoreID("missing-space")); ok {
		t.Fatal("durability fence mounted an unmounted block store")
	}

	// A mounted tracker with a nil handle (closed or access-gated) must fail closed.
	closedRef, _, _ := acc.bstores.AddKeyRef(SobjectBlockStoreID("closed-space"))
	t.Cleanup(closedRef.Release)
	if st, err := acc.CheckDurabilityFence(ctx, "closed-space"); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("closed tracker CheckDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
	if st, err := acc.WaitDurabilityFence(ctx, "closed-space"); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("closed tracker WaitDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}

	// A live mounted tracker reports unsettled while linked chunks wait, then settles.
	liveRef, _, _ := acc.bstores.AddKeyRef(SobjectBlockStoreID("live-space"))
	t.Cleanup(liveRef.Release)
	linkTestFile(t, s.linked.files.GetIndex(), xfrm, "", testFileData(2<<20, 17))
	st, err := acc.CheckDurabilityFence(ctx, "live-space")
	if err != nil || st.Settled || st.LinkedPendingCount == 0 {
		t.Fatalf("live CheckDurabilityFence before wait = %+v, %v; want unsettled", st, err)
	}
	st, err = acc.WaitDurabilityFence(ctx, "live-space")
	if err != nil || !st.Settled || st.LinkedPendingCount != 0 {
		t.Fatalf("live WaitDurabilityFence = %+v, %v; want settled", st, err)
	}

	// Read-scoped BlockStore handles preserve syncer and report the same fence.
	scoped, releaseScope, err := mounted.BeginReadOperation(ctx)
	if err != nil {
		t.Fatalf("BeginReadOperation: %v", err)
	}
	defer releaseScope()
	scopedBS, ok := scoped.(*BlockStore)
	if !ok {
		t.Fatalf("BeginReadOperation returned %T, want *BlockStore", scoped)
	}
	st, err = scopedBS.CheckDurabilityFence(ctx)
	if err != nil || !st.Settled {
		t.Fatalf("scoped CheckDurabilityFence = %+v, %v; want settled", st, err)
	}
}

// TestBlockStoreDurabilityFenceBYOPlacement verifies BYO writeback stores
// report unsettled while queued, propagate remote upload errors, fail closed
// when disabled, and settle once uploads drain cleanly.
func TestBlockStoreDurabilityFenceBYOPlacement(t *testing.T) {
	// Build a writeback store over in-memory upper and remote block stores.
	ctx := t.Context()
	upper := newSyncTestBlockStore()
	remote := &durabilityFailingRemoteStore{StoreOps: newSyncTestBlockStore()}
	wb, err := block_store_writeback.NewStore(ctx, upper, upper, newSyncTestKvStore(), "byo-test", true)
	if err != nil {
		t.Fatalf("new writeback store: %v", err)
	}
	bs := &BlockStore{
		ForwardingStore: bstore.ForwardingStore{Store: block_store.NewStore("byo", wb)},
		wb:              wb,
	}

	// Write a block before starting upload and verify Check reports unsettled.
	if _, _, err := wb.PutBlock(ctx, []byte("byo durability block"), nil); err != nil {
		t.Fatalf("put block to writeback: %v", err)
	}
	st, err := bs.CheckDurabilityFence(ctx)
	if err != nil || st.Settled || st.DirtyPendingCount == 0 {
		t.Fatalf("CheckDurabilityFence before upload = %+v, %v; want unsettled", st, err)
	}

	// Start the uploader against a failing remote and confirm error propagation.
	injectedErr := errors.New("byo remote write failed")
	remote.setError(injectedErr)
	uploadCtx, stopUpload := context.WithCancel(ctx)
	var uploadWG sync.WaitGroup
	uploadWG.Add(1)
	go func() {
		defer uploadWG.Done()
		_ = wb.Upload(uploadCtx, remote)
	}()
	t.Cleanup(func() {
		stopUpload()
		uploadWG.Wait()
	})
	st, err = bs.WaitDurabilityFence(ctx)
	if !errors.Is(err, injectedErr) {
		t.Fatalf("WaitDurabilityFence on remote error = %+v, %v; want injectedErr", st, err)
	}
	if st.Settled || !errors.Is(st.FlushErr, injectedErr) {
		t.Fatalf("status on BYO remote error = %+v, want Settled=false FlushErr=injectedErr", st)
	}

	// Restart upload against the healthy remote, write another block, and
	// confirm WaitDurabilityFence waits for the queue to drain and clears FlushErr.
	stopUpload()
	uploadWG.Wait()
	remote.setError(nil)
	if _, _, err := wb.PutBlock(ctx, []byte("byo durability block 2"), nil); err != nil {
		t.Fatalf("put second block to writeback: %v", err)
	}
	uploadCtx, stopUpload = context.WithCancel(ctx)
	uploadWG.Add(1)
	go func() {
		defer uploadWG.Done()
		_ = wb.Upload(uploadCtx, remote)
	}()
	for {
		cur, changed := wb.GetStatus()
		if cur.Err == nil {
			break
		}
		select {
		case <-changed:
		case <-time.After(5 * time.Second):
			t.Fatalf("writeback did not clear previous error: %+v", cur)
		}
	}
	st, err = bs.WaitDurabilityFence(ctx)
	if err != nil || !st.Settled || st.DirtyPendingCount != 0 || st.FlushErr != nil {
		t.Fatalf("WaitDurabilityFence after BYO recovery = %+v, %v; want settled", st, err)
	}

	// Confirm read-scoped BYO handle preserves wb and reports settled.
	scoped, releaseScope, err := bs.BeginReadOperation(ctx)
	if err != nil {
		t.Fatalf("BYO BeginReadOperation: %v", err)
	}
	defer releaseScope()
	if sst, serr := scoped.(*BlockStore).CheckDurabilityFence(ctx); serr != nil || !sst.Settled {
		t.Fatalf("scoped BYO CheckDurabilityFence = %+v, %v; want settled", sst, serr)
	}

	// Disabling writeback queueing must fail closed with ErrDurabilityFenceUnavailable.
	stopUpload()
	uploadWG.Wait()
	if err := wb.SetEnabled(ctx, false); err != nil {
		t.Fatalf("disable writeback: %v", err)
	}
	if st, err := bs.CheckDurabilityFence(ctx); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("disabled BYO CheckDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
	if st, err := bs.WaitDurabilityFence(ctx); !errors.Is(err, ErrDurabilityFenceUnavailable) || st.Settled {
		t.Fatalf("disabled BYO WaitDurabilityFence = %+v, %v; want ErrDurabilityFenceUnavailable", st, err)
	}
}
