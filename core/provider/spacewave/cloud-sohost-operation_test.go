package provider_spacewave

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestCloudPublicationSurvivesRestart exercises local acceptance, failed
// persistence, cloud loss, checkpoint coalescing, and blocks-before-checkpoint
// acknowledgment.
func TestCloudPublicationSurvivesRestart(t *testing.T) {
	// Serve publication routes that fail until released, checking blocks precede
	// checkpoints.
	var requests, checkpoints, uploads atomic.Int32
	var unavailable atomic.Bool
	unavailable.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fail while unavailable, then count each publication route.
		requests.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/sync/push") {
			uploads.Add(1)
		} else if strings.HasSuffix(r.URL.Path, "/checkpoint") {
			if uploads.Load() == 0 {
				t.Error("checkpoint reached the cloud before its blocks")
			}
			checkpoints.Add(1)
		} else {
			t.Errorf("unexpected publication route: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	// Open a session client and syncer for the owner of a genesis state.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}

	// Hold a cache store that fails at first.
	persistErr := errors.New("metadata unavailable")
	failPersist := true
	persist := func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if failPersist {
			return persistErr
		}
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
	}
	mount := func() *cloudSOHost {
		return &cloudSOHost{
			le: logrus.New().WithField("test", t.Name()), client: client,
			soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
			verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
			cloudState: initial.CloneVT(), persistVerifiedStateCache: persist, syncer: syncer,
		}
	}
	host := mount()

	// Failed persistence acknowledges nothing and retires the mount, since the
	// write's outcome is unknown.
	if err := writeLocalOperation(t, host, key); !errors.Is(err, persistErr) || !errors.Is(err, sobject.ErrStateWriteUnknown) || len(host.stateCtr.GetValue().GetOps()) != 0 {
		t.Fatalf("failed persistence acknowledged local work: %v", err)
	}
	if err := writeLocalOperation(t, host, key); !errors.Is(err, sobject.ErrMountReloading) {
		t.Fatalf("retired mount accepted a write: %v", err)
	}

	// The next mount finds nothing stored, and later operations stay local.
	failPersist = false
	host = mount()
	for range 2 {
		if err := writeLocalOperation(t, host, key); err != nil {
			t.Fatal(err)
		}
	}
	if requests.Load() != 0 {
		t.Fatal("ordinary local acceptance contacted the cloud")
	}
	first := host.pending.GetFirstPendingUnixMilli()

	// The owner's checkpoint coalesces both operations.
	base := host.stateCtr.GetValue()
	written := base.CloneVT()
	checkpoint, err := written.BuildNextCheckpoint(testSharedObjectID, key, []byte("state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := written.AdoptCheckpoint(testSharedObjectID, checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := host.acceptLocalWrite(t.Context(), base, written); err != nil {
		t.Fatal(err)
	}
	if len(host.pending.Operations) != 0 || host.pending.GetFirstPendingUnixMilli() != first {
		t.Fatal("coalescing retained covered operations or extended the deadline")
	}

	// Restart from serialized storage, retaining the cloud delta base and timer.
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	reopened := &cloudSOHost{
		le: host.le, client: client, soID: testSharedObjectID, peerID: peerID,
		stateCtr: ccontainer.NewCContainer[*sobject.SOState](nil), persistVerifiedStateCache: persist, syncer: syncer,
	}
	reopened.hydrateVerifiedStateCache(cache)
	syncer.setPublication(host, nil)
	syncer.setPublication(reopened, reopened.pending)

	// The reopened host keeps accepted state over a lagging cloud.
	if reopened.stateCtr.GetValue() == nil || reopened.pending.GetFirstPendingUnixMilli() != first {
		t.Fatal("restart lost accepted state or first-pending deadline")
	}
	if err := reopened.verifyPulledState(initial); err != nil {
		t.Fatal(err)
	}
	if err := reopened.acceptCloudSnapshot(t.Context(), initial, 1); err != nil {
		t.Fatal(err)
	}
	if !reopened.stateCtr.GetValue().GetCheckpoint().EqualVT(checkpoint) {
		t.Fatal("cloud lag rolled back accepted local state")
	}

	// A cloud outage keeps the publication pending.
	if err := syncer.FlushNowUnordered(t.Context()); err == nil {
		t.Fatal("cloud outage was acknowledged")
	}
	if reopened.pending == nil || checkpoints.Load() != 0 {
		t.Fatal("failed upload lost publication or exposed its checkpoint")
	}

	// Once the cloud returns, one checkpoint acknowledges the publication durably.
	unavailable.Store(false)
	if err := syncer.FlushNowUnordered(t.Context()); err != nil {
		t.Fatal(err)
	}
	if checkpoints.Load() != 1 || reopened.pending != nil {
		t.Fatal("flush did not acknowledge exactly one coalesced checkpoint")
	}
	cache, err = account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil || cache.GetPendingPublication().SizeVT() != 0 {
		t.Fatalf("acknowledgment was not durable: %v", err)
	}
}

// TestCloudPublicationPostsOperationsAtOnce checks that a local operation
// reaches the cloud without waiting for the checkpoint interval, and only
// after the blocks dirty before it, so a member that applies it at once finds
// every block it references.
func TestCloudPublicationPostsOperationsAtOnce(t *testing.T) {
	// Record the order of block pushes and operation posts.
	var pushes atomic.Int32
	posted := make(chan struct{}, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sync/push"):
			pushes.Add(1)
		case strings.HasSuffix(r.URL.Path, "/ops"):
			if pushes.Load() == 0 {
				t.Error("operation reached the cloud before its blocks")
			}
			posted <- struct{}{}
		default:
			t.Errorf("unexpected publication route: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	// Run the scheduler with a dirty block behind an interval the test never
	// reaches.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	syncer.conf = &SyncConfig{SizeThresholdBytes: 1 << 30, CheckpointIntervalSecs: 3600}
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: client,
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(), syncer: syncer,
		persistVerifiedStateCache: func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
			return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- syncer.Execute(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// Each operation posts at once and leaves nothing pending.
	for range 2 {
		if err := writeLocalOperation(t, host, key); err != nil {
			t.Fatal(err)
		}
		select {
		case <-posted:
		case <-time.After(syncExecuteRequestTimeout):
			t.Fatal("operation waited for the checkpoint interval")
		}
	}
	timeout := time.After(syncExecuteRequestTimeout)
	for {
		var pending bool
		var changed <-chan struct{}
		host.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			pending, changed = host.pending != nil, getWait()
		})
		if !pending {
			return
		}
		select {
		case <-changed:
		case <-timeout:
			t.Fatal("posted operations stayed pending")
		}
	}
}

// TestCloudPublicationHoldsPastCorruptBlock checks that a flush which holds
// back a corrupt dirty block uploads the intact blocks but publishes nothing,
// keeps the corrupt block's marker, local copy and count, and resumes
// publication once the block is removed and written again while mounted.
// A write alone keeps the stored bytes, so the removal comes first.
func TestCloudPublicationHoldsPastCorruptBlock(t *testing.T) {
	// Serve block pushes and checkpoints, counting each.
	var uploads, checkpoints atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sync/push"):
			uploads.Add(1)
		case strings.HasSuffix(r.URL.Path, "/checkpoint"):
			checkpoints.Add(1)
		default:
			t.Errorf("unexpected publication route: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	// Queue three dirty blocks and read the last as corrupt.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	inner := syncer.upper
	var marks []block_store_writeback.Mark
	var bad *block.BlockRef
	for _, body := range []string{"intact block", "corrupt block"} {
		ref, _, err := inner.PutBlock(t.Context(), []byte(body), nil)
		if err != nil {
			t.Fatal(err)
		}
		marks = append(marks, block_store_writeback.Mark{Hash: ref.GetHash(), Size: int64(len(body))})
		bad = ref
	}
	if err := syncer.MarkDirty(t.Context(), marks); err != nil {
		t.Fatal(err)
	}
	syncer.upper = &corruptUpperStore{StoreOps: inner, bad: bad.GetHash()}

	// Accept a local checkpoint so a publication is pending.
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	persist := func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
	}
	host := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: client,
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(), persistVerifiedStateCache: persist, syncer: syncer,
	}
	base := host.stateCtr.GetValue()
	written := base.CloneVT()
	checkpoint, err := written.BuildNextCheckpoint(testSharedObjectID, key, []byte("state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := written.AdoptCheckpoint(testSharedObjectID, checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := host.acceptLocalWrite(t.Context(), base, written); err != nil {
		t.Fatal(err)
	}

	// The flush uploads the intact block, holds the corrupt one and
	// publishes nothing.
	err = syncer.FlushNow(t.Context())
	var held *heldError
	if !errors.As(err, &held) || held.count != 1 || !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("flush = %v; want held with 1 block", err)
	}
	if uploads.Load() == 0 || checkpoints.Load() != 0 || host.pending == nil {
		t.Fatalf("uploads = %d, checkpoints = %d, pending = %v; want pushed and nothing published",
			uploads.Load(), checkpoints.Load(), host.pending)
	}

	// The corrupt block keeps its marker, its local copy and its count.
	pending, err := syncer.scanDirtyCandidates(t.Context())
	if err != nil || len(pending) != 1 || !pending[0].hash.EqualVT(bad.GetHash()) {
		t.Fatalf("dirty after flush = %d blocks, %v; want only the corrupt block", len(pending), err)
	}
	if state := readPersistedPending(t, syncer.store); state.GetCount() != 1 {
		t.Fatalf("pending count = %d, want 1", state.GetCount())
	}
	if found, err := inner.GetBlockExists(t.Context(), bad); err != nil || !found {
		t.Fatalf("corrupt block local copy: found = %v, err = %v", found, err)
	}

	// A later flush holds it without reading it: the store now reads good data,
	// but nothing wrote the hash.
	syncer.upper = &corruptUpperStore{StoreOps: inner, bad: nil}
	if err := syncer.FlushNow(t.Context()); !errors.As(err, &held) || checkpoints.Load() != 0 {
		t.Fatalf("second flush = %v, checkpoints = %d; want held unread", err, checkpoints.Load())
	}

	// Remove the block and write it again: the write clears its entry, so
	// the next flush reads the rewritten block, uploads it and publishes.
	if err := inner.RmBlock(t.Context(), bad); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inner.PutBlock(t.Context(), []byte("corrupt block"), nil); err != nil {
		t.Fatal(err)
	}
	if err := syncer.MarkDirty(t.Context(), marks[1:]); err != nil {
		t.Fatal(err)
	}
	if err := syncer.FlushNow(t.Context()); err != nil {
		t.Fatalf("flush after rewrite: %v", err)
	}
	if checkpoints.Load() != 1 || host.pending != nil {
		t.Fatalf("checkpoints = %d, pending = %v; want one published", checkpoints.Load(), host.pending)
	}
	if pending, err := syncer.scanDirtyCandidates(t.Context()); err != nil || len(pending) != 0 {
		t.Fatalf("dirty after rewrite = %d blocks, %v; want none", len(pending), err)
	}
}

// newLanePublicationServer serves block pushes, operation posts and
// checkpoints, counting each. onOps runs before each operation post answers,
// and a non-zero checkpointStatus refuses every checkpoint with that status.
func newLanePublicationServer(t *testing.T, ops, checkpoints *atomic.Int32, onOps func(), checkpointStatus int) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/sync/push"):
		case strings.HasSuffix(r.URL.Path, "/ops"):
			ops.Add(1)
			if onOps != nil {
				onOps()
			}
		case strings.HasSuffix(r.URL.Path, "/checkpoint"):
			checkpoints.Add(1)
			if checkpointStatus != 0 {
				w.WriteHeader(checkpointStatus)
				return
			}
		default:
			t.Errorf("unexpected publication route: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server
}

// newLaneTestHost builds a lane-path host on syncer whose verified state
// persists to account.
func newLaneTestHost(t *testing.T, client *SessionClient, syncer *syncController, account *ProviderAccount, initial *sobject.SOState, peerID peer.ID) *cloudSOHost {
	syncer.conf = &SyncConfig{SizeThresholdBytes: 1, CheckpointIntervalSecs: 1, PublicationLanes: true}
	return &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: client,
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(), syncer: syncer,
		persistVerifiedStateCache: func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
			return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
		},
	}
}

// writeLocalCheckpoint adopts the owner's next checkpoint on host.
func writeLocalCheckpoint(t *testing.T, host *cloudSOHost, key crypto.PrivKey) *sobject.SOCheckpoint {
	t.Helper()
	base := host.stateCtr.GetValue()
	written := base.CloneVT()
	checkpoint, err := written.BuildNextCheckpoint(testSharedObjectID, key, []byte("state"))
	if err != nil {
		t.Fatal(err)
	}
	if err := written.AdoptCheckpoint(testSharedObjectID, checkpoint); err != nil {
		t.Fatal(err)
	}
	if err := host.acceptLocalWrite(t.Context(), base, written); err != nil {
		t.Fatal(err)
	}
	return checkpoint
}

// holdCorruptBlock queues a dirty block that the store reads as corrupt and
// returns a function that writes it again intact.
func holdCorruptBlock(t *testing.T, syncer *syncController) func() {
	t.Helper()
	inner := syncer.upper
	body := []byte("corrupt block")
	ref, _, err := inner.PutBlock(t.Context(), body, nil)
	if err != nil {
		t.Fatal(err)
	}
	marks := []block_store_writeback.Mark{{Hash: ref.GetHash(), Size: int64(len(body))}}
	if err := syncer.MarkDirty(t.Context(), marks); err != nil {
		t.Fatal(err)
	}
	syncer.upper = &corruptUpperStore{StoreOps: inner, bad: ref.GetHash()}
	return func() {
		syncer.upper = inner
		if err := inner.RmBlock(t.Context(), ref); err != nil {
			t.Fatal(err)
		}
		if _, _, err := inner.PutBlock(t.Context(), body, nil); err != nil {
			t.Fatal(err)
		}
		if err := syncer.MarkDirty(t.Context(), marks); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCloudPublicationLanesMigrateAndRestart switches a store with pending
// whole-queue work to the lane path and back across restarts. Each switch
// keeps every operation and the checkpoint; a local checkpoint leaves the
// operation lane alone; migrated work waits behind a held block with its
// derived dependencies stored; and only the cloud's acknowledgment of the
// checkpoint supersedes the operations it covers. An unmigrated restart
// keeps the stored lanes and their fences, so only a stored aggregate
// migrates.
func TestCloudPublicationLanesMigrateAndRestart(t *testing.T) {
	// Serve publication routes and build the store's syncer.
	var ops, checkpoints atomic.Int32
	server := newLanePublicationServer(t, &ops, &checkpoints, nil, 0)
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	persist := func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
	}

	// mount reopens the host from serialized storage with the switch set.
	var host *cloudSOHost
	mount := func(lanes bool) {
		t.Helper()
		syncer.conf = &SyncConfig{SizeThresholdBytes: 1, CheckpointIntervalSecs: 1, PublicationLanes: lanes}
		cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
		if err != nil {
			t.Fatal(err)
		}
		if host != nil {
			syncer.setPublication(host, nil)
		}
		host = &cloudSOHost{
			le: logrus.New().WithField("test", t.Name()), client: client,
			soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
			verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
			cloudState: initial.CloneVT(), persistVerifiedStateCache: persist, syncer: syncer,
		}
		host.hydrateVerifiedStateCache(cache)
		syncer.setPublication(host, host.pending)
	}

	// Retain two operations on the whole-queue path.
	mount(false)
	for range 2 {
		if err := writeLocalOperation(t, host, key); err != nil {
			t.Fatal(err)
		}
	}
	first := host.pending.GetFirstPendingUnixMilli()

	// Switching moves both operations into one batch with unknown deps.
	mount(true)
	batches := host.pending.GetLanes().GetBatches()
	if len(host.pending.GetOperations()) != 0 || len(batches) != 1 || len(batches[0].GetOperations()) != 2 ||
		batches[0].GetDeps() != nil || host.pending.GetFirstPendingUnixMilli() != first {
		t.Fatalf("migration = %v; want one batch of both operations with unknown deps", host.pending)
	}

	// A local checkpoint covering both leaves the operation lane alone.
	checkpoint := writeLocalCheckpoint(t, host, key)
	lanes := host.pending.GetLanes()
	if len(lanes.GetBatches()) != 1 || len(lanes.GetBatches()[0].GetOperations()) != 2 ||
		!lanes.GetCheckpoint().GetCheckpoint().EqualVT(checkpoint) || lanes.GetCheckpoint().GetDeps() == nil {
		t.Fatalf("local checkpoint changed the operation lane: %v", lanes)
	}

	// A lagging cloud snapshot keeps the local checkpoint and supersedes
	// nothing, since only the cloud's checkpoint may.
	if err := host.verifyPulledState(initial); err != nil {
		t.Fatal(err)
	}
	if err := host.acceptCloudSnapshot(t.Context(), initial, 1); err != nil {
		t.Fatal(err)
	}
	lanes = host.pending.GetLanes()
	if len(lanes.GetBatches()) != 1 || len(lanes.GetBatches()[0].GetOperations()) != 2 || lanes.GetCheckpoint().SizeVT() == 0 {
		t.Fatalf("lagging cloud snapshot dropped pending work: %v", lanes)
	}

	// Switching back keeps both operations and the checkpoint, and a write
	// on the whole-queue path stores the aggregate with a third operation.
	mount(false)
	if host.pending.GetLanes().SizeVT() != 0 || len(host.pending.GetOperations()) != 2 || !host.pending.GetCheckpoint().EqualVT(checkpoint) {
		t.Fatalf("rollback = %v; want both operations and the checkpoint", host.pending)
	}
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}

	// Switching again migrates all three operations and the checkpoint with
	// unknown deps.
	mount(true)
	lanes = host.pending.GetLanes()
	if len(lanes.GetBatches()) != 1 || len(lanes.GetBatches()[0].GetOperations()) != 3 ||
		!lanes.GetCheckpoint().GetCheckpoint().EqualVT(checkpoint) || lanes.GetCheckpoint().GetDeps() != nil {
		t.Fatalf("second migration = %v; want three operations and the checkpoint", lanes)
	}

	// A held block keeps the migrated work waiting and posts nothing, while
	// the pass stores the derived deps.
	repair := holdCorruptBlock(t, syncer)
	var held *heldError
	if err := syncer.FlushNow(t.Context()); !errors.As(err, &held) {
		t.Fatalf("flush = %v; want held", err)
	}
	if ops.Load() != 0 || checkpoints.Load() != 0 {
		t.Fatalf("ops = %d, checkpoints = %d; want nothing posted past the held block", ops.Load(), checkpoints.Load())
	}
	mount(true)
	lanes = host.pending.GetLanes()
	if len(lanes.GetBatches()) != 1 || len(lanes.GetBatches()[0].GetOperations()) != 3 ||
		lanes.GetBatches()[0].GetDeps() == nil || lanes.GetCheckpoint().GetDeps() == nil {
		t.Fatalf("restart lost waiting work or its derived deps: %v", lanes)
	}

	// Once the block uploads, the checkpoint posts, its acknowledgment
	// supersedes the two operations it covers, and the third posts.
	repair()
	if err := syncer.FlushNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if checkpoints.Load() != 1 || ops.Load() != 1 || host.pending != nil {
		t.Fatalf("checkpoints = %d, ops = %d, pending = %v; want the checkpoint and one operation post", checkpoints.Load(), ops.Load(), host.pending)
	}
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil || cache.GetPendingPublication().SizeVT() != 0 {
		t.Fatalf("acknowledgment was not durable: %v", err)
	}
}

// TestCloudPublicationLanesAckScope tries to make an acknowledgment erase
// work accepted while its request was in flight: a cloud checkpoint
// supersedes the posted batch, emptying the lane, before a second operation
// is accepted. It also checks that an operation posts past a held block
// queued after it.
func TestCloudPublicationLanesAckScope(t *testing.T) {
	// While the first post is in flight, supersede it and accept a second
	// operation into the emptied lane.
	var ops, checkpoints atomic.Int32
	var host *cloudSOHost
	initial, key := newTestGenesisState(t)
	onOps := func() {
		if ops.Load() != 1 {
			return
		}
		if err := supersedeByCloudCheckpoint(t, host, key); err != nil {
			t.Errorf("supersede during post: %v", err)
			return
		}
		if host.pending != nil {
			t.Errorf("cloud checkpoint left the posted batch pending: %v", host.pending)
		}
		if err := writeLocalOperation(t, host, key); err != nil {
			t.Errorf("write during post: %v", err)
		}
	}
	server := newLanePublicationServer(t, &ops, &checkpoints, onOps, 0)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host = newLaneTestHost(t, client, syncer, account, initial, peerID)

	// Retain one operation, then queue a corrupt block after it.
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}
	sentID := host.pending.GetLanes().GetBatches()[0].GetId()
	holdCorruptBlock(t, syncer)

	// The first operation posts past the held block, and its acknowledgment
	// removes only itself, not the second batch the emptied lane received.
	var held *heldError
	if err := syncer.FlushNow(t.Context()); !errors.As(err, &held) {
		t.Fatalf("flush = %v; want held", err)
	}
	lanes := host.pending.GetLanes()
	if ops.Load() != 1 || len(lanes.GetBatches()) != 1 || lanes.GetBatches()[0].GetId() == sentID ||
		len(lanes.GetBatches()[0].GetOperations()) != 1 {
		t.Fatalf("ops = %d, lanes = %v; want the first posted and the second pending", ops.Load(), lanes)
	}
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil || len(cache.GetPendingPublication().GetLanes().GetBatches()) != 1 {
		t.Fatalf("stored lanes = %v, %v; want the second operation pending", cache.GetPendingPublication(), err)
	}
}

// supersedeByCloudCheckpoint accepts a cloud snapshot whose checkpoint covers
// every operation host holds.
func supersedeByCloudCheckpoint(t *testing.T, host *cloudSOHost, key crypto.PrivKey) error {
	cloud := host.stateCtr.GetValue().CloneVT()
	checkpoint, err := cloud.BuildNextCheckpoint(testSharedObjectID, key, []byte("cloud"))
	if err != nil {
		return err
	}
	if err := cloud.AdoptCheckpoint(testSharedObjectID, checkpoint); err != nil {
		return err
	}
	if err := host.verifyPulledState(cloud); err != nil {
		return err
	}
	release, err := host.lockAccept(t.Context())
	if err != nil {
		return err
	}
	defer release()
	return host.acceptCloudSnapshot(t.Context(), cloud, 1)
}

// TestCloudPublicationLanesCheckpointRefusalKeepsOps checks that a checkpoint
// the cloud keeps refusing does not hold the operation lane, and that the
// refusal supersedes nothing.
func TestCloudPublicationLanesCheckpointRefusalKeepsOps(t *testing.T) {
	// Refuse every checkpoint as a conflict.
	var ops, checkpoints atomic.Int32
	server := newLanePublicationServer(t, &ops, &checkpoints, nil, http.StatusConflict)
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host := newLaneTestHost(t, client, syncer, account, initial, peerID)

	// Retain an operation and a local checkpoint covering it.
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}
	checkpoint := writeLocalCheckpoint(t, host, key)

	// The pass returns the refusal, posts the operation, and keeps the
	// checkpoint pending.
	if err := syncer.FlushNow(t.Context()); err == nil {
		t.Fatal("flush succeeded; want the checkpoint refusal")
	}
	lanes := host.pending.GetLanes()
	if checkpoints.Load() == 0 || ops.Load() != 1 || len(lanes.GetBatches()) != 0 ||
		!lanes.GetCheckpoint().GetCheckpoint().EqualVT(checkpoint) {
		t.Fatalf("checkpoints = %d, ops = %d, lanes = %v; want the operation posted and the checkpoint pending",
			checkpoints.Load(), ops.Load(), lanes)
	}
}

// TestCloudPublicationLanesFenceReset gives an operation a fence read from
// another upload queue, as a reset of the block store's sync state leaves
// it. The fence lies below the current queue's held block, so comparing it
// with the current queue would post the work early. The pass must derive the
// fence again from the current queue instead: the work waits behind the held
// block and posts once it uploads, instead of posting early or waiting
// forever.
func TestCloudPublicationLanesFenceReset(t *testing.T) {
	// Retain an operation and give it a fence from another queue epoch.
	var ops, checkpoints atomic.Int32
	server := newLanePublicationServer(t, &ops, &checkpoints, nil, 0)
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host := newLaneTestHost(t, client, syncer, account, initial, peerID)
	for _, body := range []string{"uploaded one", "uploaded two"} {
		ref, _, err := syncer.upper.PutBlock(t.Context(), []byte(body), nil)
		if err != nil {
			t.Fatal(err)
		}
		marks := []block_store_writeback.Mark{{Hash: ref.GetHash(), Size: int64(len(body))}}
		if err := syncer.MarkDirty(t.Context(), marks); err != nil {
			t.Fatal(err)
		}
	}
	if err := syncer.FlushNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}
	repair := holdCorruptBlock(t, syncer)
	mark, err := syncer.uploadWatermark(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = host.updateLanes(t.Context(), time.Time{}, func(lanes *api.PublicationLanes) error {
		lanes.Batches[0].DepsPresence = &api.PublicationBatch_Deps{Deps: &api.PublicationDeps{UploadFence: mark.low - 1, UploadEpoch: mark.epoch + 1}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// The block queued before the pass keeps the re-derived work waiting.
	var held *heldError
	if err := syncer.FlushNow(t.Context()); !errors.As(err, &held) {
		t.Fatalf("flush = %v; want held", err)
	}
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	batches := cache.GetPendingPublication().GetLanes().GetBatches()
	if ops.Load() != 0 || len(batches) != 1 || !batches[0].GetDeps().EqualVT(mark.deps()) {
		t.Fatalf("ops = %d, stored batches = %v; want deps %v and nothing posted", ops.Load(), batches, mark.deps())
	}

	// Once the block uploads, the operation posts.
	repair()
	if err := syncer.FlushNow(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ops.Load() != 1 || host.pending != nil {
		t.Fatalf("ops = %d, pending = %v; want the operation posted", ops.Load(), host.pending)
	}
}

// TestCloudPublicationMissingBlockCannotPublish keeps checkpoint visibility
// behind the complete dirty-block fence even when all state metadata is already
// durable.
func TestCloudPublicationMissingBlockCannotPublish(t *testing.T) {
	// Mark a block dirty that the store cannot supply.
	syncer := newDirtySyncExecuteTestController(t, nil, nil)
	ref, err := block.BuildBlockRef([]byte("unavailable dependency"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := syncer.MarkDirty(t.Context(), []block_store_writeback.Mark{{Hash: ref.GetHash(), Size: 22}}); err != nil {
		t.Fatal(err)
	}

	// A pending publication cannot flush past the missing block.
	host := &cloudSOHost{pending: &api.PendingSOPublication{FirstPendingUnixMilli: 1}}
	syncer.setPublication(host, host.pending)
	if err := syncer.FlushNowUnordered(t.Context()); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("missing dependency fence: %v", err)
	}
}

// TestCloudPublicationWaitsForEveryPack flushes a tree larger than one pack,
// which the flush orders root first, and pauses the cloud once it has
// cataloged the first pack. On both publication paths nothing posts until
// every pack is cataloged. While paused, the catalog holds the root but not
// every child, and a write-cache overlay whose cache lacks the root accepts a
// pin of it from the catalog. Only the publication order keeps such a root
// from reaching that fallback as a head.
func TestCloudPublicationWaitsForEveryPack(t *testing.T) {
	for _, lanes := range []bool{false, true} {
		name := "whole-queue"
		if lanes {
			name = "lanes"
		}
		t.Run(name, func(t *testing.T) { testPublicationWaitsForEveryPack(t, lanes) })
	}
}

// testPublicationWaitsForEveryPack runs TestCloudPublicationWaitsForEveryPack
// on the whole-queue or the lane publication path.
func testPublicationWaitsForEveryPack(t *testing.T, lanes bool) {
	// Catalog packs as the cloud does, hold the second push until released,
	// and record how many packs the catalog held at each post.
	push := newTestPushServer(t, "")
	paused, release := make(chan struct{}), make(chan struct{})
	var pushes atomic.Int32
	var postsMtx sync.Mutex
	var postedAt []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/ops"), strings.HasSuffix(r.URL.Path, "/checkpoint"):
			postsMtx.Lock()
			postedAt = append(postedAt, len(push.committed()))
			postsMtx.Unlock()
			w.Header().Set("Content-Type", "application/protobuf")
			w.WriteHeader(http.StatusOK)
			return
		case strings.HasSuffix(r.URL.Path, "/sync/push") && pushes.Add(1) == 2:
			close(paused)
			<-release
		}
		push.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	push.base = server.URL
	var releaseOnce sync.Once
	unpause := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unpause)

	// Queue a tree whose children fill more than one pack, then accept an
	// operation and a checkpoint, as a write that reaches the tree does.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	syncer.lower = push.lower(t)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host := newLaneTestHost(t, client, syncer, account, initial, peerID)
	syncer.conf.PublicationLanes = lanes
	root, children := queueTestTree(t, syncer, 3)
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}
	writeLocalCheckpoint(t, host, key)

	// Flush until the cloud holds the second push.
	flushed := make(chan error, 1)
	go func() { flushed <- syncer.FlushNow(t.Context()) }()
	select {
	case <-paused:
	case err := <-flushed:
		t.Fatalf("flush ended before a second pack: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("flush never pushed a second pack")
	}

	// The catalog holds the root and lacks a child.
	if found, err := syncer.lower.GetBlockExists(t.Context(), root); err != nil || !found {
		t.Fatalf("root in the first pack: found = %v, err = %v", found, err)
	}
	missing := slices.IndexFunc(children, func(ref *block.BlockRef) bool {
		found, err := syncer.lower.GetBlockExists(t.Context(), ref)
		if err != nil {
			t.Fatal(err)
		}
		return !found
	})
	if missing < 0 {
		t.Fatal("the first pack holds the whole tree; want a child in a later pack")
	}

	// An overlay over that catalog accepts the root all the same, and
	// nothing has posted.
	cache := &rootPinningTestStore{StoreOps: newSyncTestBlockStore()}
	overlay := block.NewOverlay(t.Context(), nil, syncer.lower, cache, block.OverlayMode_UPPER_WRITE_CACHE, 0, nil)
	if _, err := block.PinRoot(t.Context(), overlay, root); err != nil {
		t.Fatalf("pin of the cataloged root = %v; want it accepted", err)
	}
	postsMtx.Lock()
	early := len(postedAt)
	postsMtx.Unlock()
	if early != 0 {
		t.Fatalf("%d posts before the last pack was cataloged; want none", early)
	}

	// Released, the flush catalogs the rest, then publishes everything.
	unpause()
	if err := <-flushed; err != nil {
		t.Fatalf("flush: %v", err)
	}
	packs := len(push.committed())
	postsMtx.Lock()
	defer postsMtx.Unlock()
	if len(postedAt) == 0 || host.pending != nil {
		t.Fatalf("posts = %d, pending = %v; want the work published", len(postedAt), host.pending)
	}
	for _, at := range postedAt {
		if at != packs {
			t.Fatalf("posted with %d of %d packs cataloged", at, packs)
		}
	}
}

// queueTestTree stores a root and n chunk-sized children in the syncer's
// cache, queues them for upload, and lists the children under the root in
// the child lists the flush orders by.
func queueTestTree(t *testing.T, syncer *syncController, n int) (*block.BlockRef, []*block.BlockRef) {
	// Store and queue the children, then the root that lists them.
	t.Helper()
	var marks []block_store_writeback.Mark
	put := func(data []byte) *block.BlockRef {
		ref, _, err := syncer.upper.PutBlock(t.Context(), data, nil)
		if err != nil {
			t.Fatal(err)
		}
		marks = append(marks, block_store_writeback.Mark{Hash: ref.GetHash(), Size: int64(len(data))})
		return ref
	}
	children := make([]*block.BlockRef, n)
	for i := range children {
		children[i] = put(bytes.Repeat([]byte{byte(0x80 + i)}, syncTestChunkBlockBytes))
	}
	root := put([]byte("tree root"))
	if err := syncer.MarkDirty(t.Context(), marks); err != nil {
		t.Fatal(err)
	}
	syncer.childLists = syncTestLists{root.MarshalString(): children}
	return root, children
}

// rootPinningTestStore holds roots and refuses a pin on a block it lacks, as
// a session's cache Volume does.
type rootPinningTestStore struct {
	block.StoreOps
}

// HoldsRoots reports that the store holds roots.
func (s *rootPinningTestStore) HoldsRoots() bool { return true }

// PinRoot pins a stored root and refuses a missing one.
func (s *rootPinningTestStore) PinRoot(ctx context.Context, ref *block.BlockRef) (func(), error) {
	found, err := s.GetBlockExists(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, block.NotFoundError(ref)
	}
	return func() {}, nil
}

// OpenStage returns the store itself.
func (s *rootPinningTestStore) OpenStage(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// ReleaseRoots releases nothing.
func (s *rootPinningTestStore) ReleaseRoots(context.Context, []*block.BlockRef) error { return nil }

// TestCloudPublicationConcurrentAcceptance preserves work accepted during a
// publication.
func TestCloudPublicationConcurrentAcceptance(t *testing.T) {
	// Hold the first operation upload until released.
	started := make(chan struct{})
	resume := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/ops") {
			t.Errorf("unexpected route: %s", r.URL.Path)
		}
		select {
		case <-started:
		default:
			close(started)
			select {
			case <-resume:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/protobuf")
	}))
	t.Cleanup(server.Close)

	// Open a host as the owner of a genesis state.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: newTestPublicationClient(server, key, peerID),
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		persistVerifiedStateCache: func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
			return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
		},
	}

	// Write a second operation while the first publication is in flight.
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}
	sent := host.pendingPublication()
	sentAt := time.Now()
	done := make(chan error, 1)
	go func() { done <- host.publishCheckpoint(t.Context(), sent, sentAt) }()
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// The acknowledgment keeps the concurrent operation, and dates it from the
	// snapshot, which precedes the operation's write.
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	pending := cache.GetPendingPublication()
	if len(pending.GetOperations()) != 1 {
		t.Fatal("acknowledgment lost concurrent work")
	}
	if want := max(sent.GetFirstPendingUnixMilli(), sentAt.UnixMilli()); pending.GetFirstPendingUnixMilli() != want {
		t.Fatalf("first pending time %d, want %d from the snapshot", pending.GetFirstPendingUnixMilli(), want)
	}
	kept := pending.Operations[0]
	if kept.EqualVT(sent.GetOperations()[0]) || !slices.ContainsFunc(host.stateCtr.GetValue().GetOps(), kept.EqualVT) {
		t.Fatal("acknowledgment kept the wrong operation")
	}
}

// TestCloudHostWriteBarrier checks that a mount's write of the verified
// state cache never lands after the next mount loaded the cache. Host A
// models the ended mount and host B the next one, over one account store and
// one sync controller, as a tracker restart leaves them.
func TestCloudHostWriteBarrier(t *testing.T) {
	// Fail any request: acceptance never contacts the cloud.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s", r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	// Open host A as the owner of a genesis state, with a persist that can
	// pause past its context checks.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	var hold func()
	persist := func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if hold != nil {
			hold()
		}
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
	}
	a := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: client,
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(), persistVerifiedStateCache: persist, syncer: syncer,
	}
	if err := writeLocalOperation(t, a, key); err != nil {
		t.Fatal(err)
	}

	// Pause A's next write inside its persist.
	paused, resume := make(chan struct{}), make(chan struct{})
	hold = func() {
		hold = nil
		close(paused)
		<-resume
	}
	written := make(chan error, 1)
	go func() { written <- writeLocalOperation(t, a, key) }()
	<-paused

	// End A's run as the tracker does, closing before detaching, then load B
	// from the cache.
	loaded := make(chan *cloudSOHost, 1)
	go func() {
		a.close()
		syncer.setPublication(a, nil)
		cache, err := account.loadVerifiedSOStateCache(context.Background(), testSharedObjectID)
		if err != nil {
			t.Error(err)
		}
		b := &cloudSOHost{
			le: a.le, client: client, soID: testSharedObjectID, peerID: peerID,
			stateCtr: ccontainer.NewCContainer[*sobject.SOState](nil), persistVerifiedStateCache: persist, syncer: syncer,
		}
		b.hydrateVerifiedStateCache(cache)
		loaded <- b
	}()

	// Release A's persist once B loaded, or after a moment if B waits for it.
	var b *cloudSOHost
	select {
	case b = <-loaded:
	case <-time.After(200 * time.Millisecond):
	}
	close(resume)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if b == nil {
		b = <-loaded
	}

	// B holds the write A acknowledged, and A did not register again.
	if got, want := len(b.stateCtr.GetValue().GetOps()), len(a.stateCtr.GetValue().GetOps()); got != want {
		t.Errorf("next mount loaded %d operations, want the %d the ended mount acknowledged", got, want)
	}
	syncer.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if _, ok := syncer.publications[a]; ok {
			t.Error("ended host registered its publication again")
		}
	})

	// A late write of A stores nothing, so B's acknowledged write survives in
	// the cache.
	if err := writeLocalOperation(t, b, key); err != nil {
		t.Fatal(err)
	}
	if err := writeLocalOperation(t, a, key); !errors.Is(err, errHostClosed) {
		t.Errorf("ended host accepted a write: %v", err)
	}

	// A config change the cloud committed reaches A after it closed: A reports
	// it written with an unknown outcome, never as unwritten.
	err := a.applyConfigMutation(t.Context(), &sobject.SOConfigChange{}, nil, nil)
	if !errors.Is(err, sobject.ErrStateWriteUnknown) || errors.Is(err, sobject.ErrMountReloading) {
		t.Errorf("ended host's committed config change = %v, want sobject.ErrStateWriteUnknown", err)
	}
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := len(cache.GetPendingPublication().GetOperations()), len(b.stateCtr.GetValue().GetOps()); got != want {
		t.Errorf("cache holds %d pending operations, want B's %d", got, want)
	}

	// A failed persist is unknown and ends B.
	ctx, cancel := context.WithCancel(t.Context())
	b.ctxCancel = cancel
	persistErr := errors.New("commit failed")
	b.persistVerifiedStateCache = func(context.Context, *api.VerifiedSOStateCache, []*sobject.SOConfigChange) error {
		return persistErr
	}
	if err := writeLocalOperation(t, b, key); !errors.Is(err, sobject.ErrStateWriteUnknown) || !errors.Is(err, persistErr) {
		t.Fatalf("failed persist returned %v, want an unknown outcome", err)
	}
	if ctx.Err() == nil {
		t.Fatal("failed persist left the host running")
	}
}

// TestCloudHostWriteBarrierAcrossKeyRemoval checks the barrier when a mount
// is removed and added again. keyed starts the new routine at once, without
// waiting for the old one, so only the run slot keeps run B's load behind run
// A's paused persist. The routine below follows the tracker's order: take the
// slot, load, run the host, close it, then leave the slot.
func TestCloudHostWriteBarrierAcrossKeyRemoval(t *testing.T) {
	// Fail any request: acceptance never contacts the cloud.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s", r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	// Seed the cache with a genesis state and one operation, as an earlier
	// run leaves it.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	var hold atomic.Pointer[func()]
	persist := func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if fn := hold.Swap(nil); fn != nil {
			(*fn)()
		}
		return account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes)
	}
	seed := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: client,
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(), persistVerifiedStateCache: persist,
	}
	if err := writeLocalOperation(t, seed, key); err != nil {
		t.Fatal(err)
	}
	seed.close()

	// Run each mount the way the tracker does.
	mounted := make(chan *cloudSOHost, 2)
	runs := keyed.NewKeyedRefCount(func(string) (keyed.Routine, struct{}) {
		return func(ctx context.Context) error {
			slot := account.sobjectRuns.take(testSharedObjectID)
			defer slot.release()
			if err := slot.wait(ctx); err != nil {
				return err
			}
			cache, err := account.loadVerifiedSOStateCache(ctx, testSharedObjectID)
			if err != nil {
				return err
			}
			host := &cloudSOHost{
				le: seed.le, client: client, soID: testSharedObjectID, peerID: peerID,
				stateCtr: ccontainer.NewCContainer[*sobject.SOState](nil), persistVerifiedStateCache: persist,
			}
			host.hydrateVerifiedStateCache(cache)
			mounted <- host
			<-ctx.Done()
			host.close()
			return context.Canceled
		}, struct{}{}
	})
	runs.SetContext(t.Context(), false)
	refA, _, _ := runs.AddKeyRef(testSharedObjectID)
	a := <-mounted

	// Pause A's write inside its persist.
	paused, resume := make(chan struct{}), make(chan struct{})
	pause := func() {
		close(paused)
		<-resume
	}
	hold.Store(&pause)
	written := make(chan error, 1)
	go func() { written <- writeLocalOperation(t, a, key) }()
	<-paused

	// Remove the key, which cancels run A without waiting for it, and add it
	// again, which starts run B at once.
	refA.Release()
	refB, _, _ := runs.AddKeyRef(testSharedObjectID)
	t.Cleanup(refB.Release)

	// Release A's persist once B loaded, or after a moment if B waits for it.
	var b *cloudSOHost
	select {
	case b = <-mounted:
	case <-time.After(200 * time.Millisecond):
	}
	close(resume)
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	if b == nil {
		b = <-mounted
	}

	// B loaded the write A acknowledged, and B's next write keeps it.
	acked := len(a.stateCtr.GetValue().GetOps())
	if got := len(b.stateCtr.GetValue().GetOps()); got != acked {
		t.Errorf("run B loaded %d operations, want the %d run A acknowledged", got, acked)
	}
	if err := writeLocalOperation(t, b, key); err != nil {
		t.Fatal(err)
	}
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(cache.GetPendingPublication().GetOperations()); got != acked+1 {
		t.Errorf("cache holds %d pending operations, want run A's %d and B's one", got, acked)
	}
}

// TestCloudMountReleasedAfterRestart checks a tracker restart in place after
// a write whose persist failed after it committed. The write is unknown and
// ends the run, the mounted handle reports itself released, a write to the
// ended host asks the World to remount, and the next mount holds the unknown
// write and accepts a new one. The test stands in for the tracker's run: it
// seeds the tracker's SharedObject result, and the host's cancel ends that
// run's context, as host.execute returning does.
func TestCloudMountReleasedAfterRestart(t *testing.T) {
	// Fail any request: acceptance never contacts the cloud.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request: %s", r.URL.Path)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)

	// Mount run A over a genesis state through MountSharedObject.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	account := NewTestProviderAccount(t, server.URL)
	account.objStore = newSyncTestKvStore()
	persistErr := errors.New("commit failed after the write landed")
	var failNext atomic.Bool
	persist := func(ctx context.Context, cache *api.VerifiedSOStateCache, changes []*sobject.SOConfigChange) error {
		if err := account.writeVerifiedSOStateCache(ctx, testSharedObjectID, cache, changes); err != nil {
			return err
		}
		if failNext.Swap(false) {
			return persistErr
		}
		return nil
	}
	runCtx, runCancel := context.WithCancel(t.Context())
	t.Cleanup(runCancel)
	a := &cloudSOHost{
		le: logrus.New().WithField("test", t.Name()), client: client,
		soID: testSharedObjectID, peerID: peerID, stateCtr: ccontainer.NewCContainer(initial),
		verifiedConfig: initial.GetConfig(), lastConfigChainHash: initial.GetConfig().GetConfigChainHash(),
		cloudState: initial.CloneVT(), persistVerifiedStateCache: persist, ctxCancel: runCancel,
	}
	ref := account.buildSharedObjectRef(testSharedObjectID)
	trackerRef, tracker, _ := account.sobjects.AddKeyRef(testSharedObjectID)
	t.Cleanup(trackerRef.Release)
	tracker.ref.SetResult(ref, nil)
	tracker.sobjectProm.SetResult(&SharedObject{tkr: tracker, ctx: runCtx, host: a}, nil)
	released := make(chan struct{})
	soA, releaseA, err := account.MountSharedObject(t.Context(), ref, func() { close(released) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseA)
	if soA.(*SharedObject).host != a {
		t.Fatal("mount returned another host")
	}

	// A write whose persist fails after committing is unknown and ends run A.
	failNext.Store(true)
	if err := writeLocalOperation(t, a, key); !errors.Is(err, sobject.ErrStateWriteUnknown) {
		t.Errorf("failed persist returned %v, want an unknown outcome", err)
	}
	unknownOps := len(a.stateCtr.GetValue().GetOps()) + 1
	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Error("ended run did not report its mount released")
	}

	// The run closes A on its way out, and a write to it asks for a remount.
	a.close()
	if err := writeLocalOperation(t, a, key); !errors.Is(err, sobject.ErrMountReloading) {
		t.Errorf("write to the ended host returned %v, want a remount", err)
	}

	// Run B loads the cache, which settles the unknown write as written.
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	b := &cloudSOHost{
		le: a.le, client: client, soID: testSharedObjectID, peerID: peerID,
		stateCtr: ccontainer.NewCContainer[*sobject.SOState](nil), persistVerifiedStateCache: persist,
	}
	b.hydrateVerifiedStateCache(cache)
	if got := len(b.stateCtr.GetValue().GetOps()); got != unknownOps {
		t.Errorf("next mount loaded %d operations, want the %d the unknown write left", got, unknownOps)
	}

	// The remount reaches run B, and B accepts the next write.
	tracker.sobjectProm.SetResult(&SharedObject{tkr: tracker, ctx: t.Context(), host: b}, nil)
	soB, releaseB, err := account.MountSharedObject(t.Context(), ref, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseB)
	if soB.(*SharedObject).host != b {
		t.Fatal("remount returned the ended host")
	}
	if err := writeLocalOperation(t, b, key); err != nil {
		t.Errorf("next mount refused a write: %v", err)
	}
}

// newTestPublicationClient returns a session client for server.
func newTestPublicationClient(server *httptest.Server, key crypto.PrivKey, peerID peer.ID) *SessionClient {
	return NewSessionClient(server.Client(), server.URL, DefaultSigningEnvPrefix, key, peerID.String())
}

// writeLocalOperation writes one operation signed with key to the accepted
// state of host, as the local Shared Object host does.
func writeLocalOperation(t *testing.T, host *cloudSOHost, key crypto.PrivKey) error {
	// Write an operation onto a copy of the host state and accept it.
	t.Helper()
	base := host.stateCtr.GetValue()
	written := base.CloneVT()
	writeTestOperation(t, written, key)
	return host.acceptLocalWrite(t.Context(), base, written)
}

// mustPeerID returns the peer ID of key.
func mustPeerID(t *testing.T, key crypto.PrivKey) peer.ID {
	t.Helper()
	peerID, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return peerID
}

// TestCloudConfigChangeRefusedWhileHeld checks that a configuration change
// on a store holding a corrupt dirty block returns the held error, posts
// nothing, and leaves no lock held: the write lock and the flush are both
// free afterwards.
func TestCloudConfigChangeRefusedWhileHeld(t *testing.T) {
	// Count every request but block pushes. A refused change posts nothing.
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sync/push") {
			requests.Add(1)
		}
		w.Header().Set("Content-Type", "application/protobuf")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	// Hold the store's only dirty block as corrupt.
	initial, key := newTestGenesisState(t)
	peerID := mustPeerID(t, key)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	held, err := block.BuildBlockRef([]byte("dirty block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	syncer.upper = &corruptUpperStore{StoreOps: syncer.upper, bad: held.GetHash()}
	host := newCloudSOHost(
		logrus.New().WithField("test", t.Name()),
		client,
		testSharedObjectID,
		"",
		nil,
		key,
		peerID,
		nil,
		nil,
		cloudSOHostHooks{},
		syncer,
	)
	acceptTestState(host, initial)

	// Write a configuration change through the host's state lock.
	err = host.soHost.UpdateSOState(t.Context(), func(*sobject.SOState) error { return nil }, &sobject.SOConfigChange{})
	var heldErr *heldError
	if !errors.As(err, &heldErr) || !errors.Is(err, block.ErrBlockCorrupt) {
		t.Fatalf("config change = %v; want the held error", err)
	}
	if requests.Load() != 0 || !host.stateCtr.GetValue().EqualVT(initial) {
		t.Fatalf("requests = %d; want none and the state unchanged", requests.Load())
	}

	// The write lock and the flush are free.
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	relLock, err := host.writeMu.Lock(ctx)
	if err != nil {
		t.Fatalf("write lock after refusal: %v", err)
	}
	relLock()
	if err := syncer.FlushNow(ctx); !errors.As(err, &heldErr) {
		t.Fatalf("flush after refusal = %v; want held, not blocked", err)
	}
}

// newTestGenesisChain builds a genesis state with the genesis entry that
// starts its config chain.
func newTestGenesisChain(t *testing.T) (*sobject.SOState, *sobject.SOConfigChange, crypto.PrivKey) {
	t.Helper()
	owner, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := owner.GetPrivKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	state, genesis, err := sobject.BuildGenesisSOState(logrus.NewEntry(logrus.New()), testStepFactorySet(), testSharedObjectID, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	return state, genesis, key
}

// signInviteChange signs an invite change of the config state holds.
func signInviteChange(t *testing.T, state *sobject.SOState, key crypto.PrivKey) *sobject.SOConfigChange {
	t.Helper()
	cfg := state.GetConfig()
	entry, err := sobject.BuildSOConfigChange(testSharedObjectID, cfg, cfg, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, key, nil)
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

// TestConfigChainSyncKeepsPendingPublication checks that verifying a newer
// config chain keeps the stored pending publication and cloud-delta base: the
// sync rewrites the whole cache record.
func TestConfigChainSyncKeepsPendingPublication(t *testing.T) {
	// Retain one operation for publication.
	initial, genesis, key := newTestGenesisChain(t)
	peerID := mustPeerID(t, key)
	server := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(server.Close)
	client := newTestPublicationClient(server, key, peerID)
	syncer := newDirtySyncExecuteTestController(t, client, nil)
	account := &ProviderAccount{objStore: newSyncTestKvStore()}
	host := newLaneTestHost(t, client, syncer, account, initial, peerID)
	host.lastSeqno = 7
	if err := writeLocalOperation(t, host, key); err != nil {
		t.Fatal(err)
	}

	// Verify a chain one invite change past the held head.
	change := signInviteChange(t, initial, key)
	head, err := sobject.HashSOConfigChange(change)
	if err != nil {
		t.Fatal(err)
	}
	resp := &sobject.SOConfigChainResponse{ConfigChanges: []*sobject.SOConfigChange{genesis, change}, KeyEpochs: initial.GetKeyEpochs()}
	if err := host.syncConfigChainResponse(t.Context(), resp, head); err != nil {
		t.Fatal(err)
	}

	// The stored record still holds the operation and the cloud base.
	cache, err := account.loadVerifiedSOStateCache(t.Context(), testSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cache.GetPendingPublication().GetLanes().GetBatches()) != 1 || cache.GetCloudState().SizeVT() == 0 || cache.GetCloudSequence() != 7 {
		t.Fatalf("stored cache = %v; want the pending operation and the cloud base kept", cache)
	}
	if !bytes.Equal(cache.GetVerifiedConfigChainHash(), head) {
		t.Fatalf("stored head = %x; want %x", cache.GetVerifiedConfigChainHash(), head)
	}
}
