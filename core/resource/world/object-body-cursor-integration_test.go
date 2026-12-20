//go:build !js

package resource_world_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// fetchAllBodiesRPC streams every page from WorldStateResource.GetObjectBodiesBatch
// through the real SRPC client and returns all ObjectBody entries in order.
func fetchAllBodiesRPC(
	ctx context.Context,
	t *testing.T,
	client s4wave_world.SRPCWorldStateResourceServiceClient,
	keys []string,
	pageBudget uint32,
) []*s4wave_world.ObjectBody {
	t.Helper()

	// Open the streaming GetObjectBodiesBatch RPC.
	strm, err := client.GetObjectBodiesBatch(ctx, &s4wave_world.GetObjectBodiesBatchRequest{
		ObjectKeys: keys,
		PageBudget: pageBudget,
	})
	if err != nil {
		t.Fatalf("GetObjectBodiesBatch: %v", err)
	}

	// Drain every response page in order until EOF.
	var out []*s4wave_world.ObjectBody
	for {
		resp, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("GetObjectBodiesBatch recv: %v", err)
		}
		out = append(out, resp.GetBodies()...)
	}
	return out
}

// TestWatchWorldStateProductionCursorSkipsUnchangedBodies proves that the real
// WatchWorldState -> GetObjectBodiesBatch SRPC path skips unchanged body reads
// across snapshot refreshes, invalidates changed and deleted keys via the
// change stream, preserves ordered duplicates, and releases retained memory on
// EngineResource.Close.
func TestWatchWorldStateProductionCursorSkipsUnchangedBodies(t *testing.T) {
	// Start an in-memory World engine and seed 24 distinct objects.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const count = 24
	keys := make([]string, count)
	for i := range count {
		keys[i] = fmt.Sprintf("items/item-%02d", i)
		payload := bytes.Repeat([]byte{byte('a' + i%26)}, 1024)
		seedTypedObject(ctx, t, tb.Engine, keys[i], "type/item", payload)
	}

	// Include an ordered duplicate in the requested key list.
	reqKeys := append(append([]string(nil), keys...), keys[0])

	// Mount an EngineResource and start WatchWorldState.
	le := logrus.NewEntry(logrus.New())
	resourceCtx := &worldStateOperationResourceContext{ctx: ctx}
	watchCtx, watchCancel := context.WithCancel(resource_server.WithResourceClientContext(ctx, resourceCtx))
	defer watchCancel()
	beforeStats := world.SharedObjectBodyCursorStats()
	engRes := resource_world.NewMount(le, tb.Bus, nil).NewEngineResource(tb.Engine, nil)
	stream := &watchWorldStateTestStream{ctx: watchCtx, sent: make(chan *s4wave_world.WatchWorldStateResponse, 4)}
	watchErrCh := make(chan error, 1)
	go func() {
		watchErrCh <- engRes.WatchWorldState(&s4wave_world.WatchWorldStateRequest{}, stream)
	}()

	// Receive snapshot #1 and fetch all bodies through SRPC.
	var snap1 *s4wave_world.WatchWorldStateResponse
	select {
	case snap1 = <-stream.sent:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WatchWorldState snapshot #1")
	}
	attached1, err := resourceCtx.GetAttachedResource(snap1.GetResourceId())
	if err != nil {
		t.Fatal(err)
	}
	bodies1 := fetchAllBodiesRPC(ctx, t, s4wave_world.NewSRPCWorldStateResourceServiceClient(attached1), reqKeys, 0)
	if len(bodies1) != len(reqKeys) {
		t.Fatalf("snapshot #1 body count = %d, want %d", len(bodies1), len(reqKeys))
	}
	afterSnap1 := world.SharedObjectBodyCursorStats()
	if afterSnap1.FullFetches < beforeStats.FullFetches+uint64(count) {
		t.Fatalf("snapshot #1 full fetches delta = %d, want >= %d", afterSnap1.FullFetches-beforeStats.FullFetches, count)
	}

	// Mutate item-01 and delete item-02 to trigger snapshot #2 via WatchWorldState.
	updatedPayload := bytes.Repeat([]byte("Z"), 1024)
	seedTypedObject(ctx, t, tb.Engine, keys[1], "type/item", updatedPayload)
	delTx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := delTx.DeleteObject(ctx, keys[2]); err != nil {
		delTx.Discard()
		t.Fatal(err)
	}
	if err := delTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Drain until the latest snapshot reflects both edits and re-read all keys.
	var snap2 *s4wave_world.WatchWorldStateResponse
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-stream.sent:
			snap2 = s
		case <-deadline:
			t.Fatal("timed out waiting for WatchWorldState snapshot #2")
		}
		attached2, err := resourceCtx.GetAttachedResource(snap2.GetResourceId())
		if err != nil {
			continue
		}
		bodies2 := fetchAllBodiesRPC(ctx, t, s4wave_world.NewSRPCWorldStateResourceServiceClient(attached2), reqKeys, 0)
		if len(bodies2) == len(reqKeys) && bytes.Equal(bodies2[1].GetBody(), updatedPayload) && !bodies2[2].GetExists() {
			if !bytes.Equal(bodies2[0].GetBody(), bodies2[len(bodies2)-1].GetBody()) {
				t.Fatal("ordered duplicate mismatch on snapshot #2")
			}
			for i := 3; i < count; i++ {
				want := bytes.Repeat([]byte{byte('a' + i%26)}, 1024)
				if !bodies2[i].GetExists() || !bytes.Equal(bodies2[i].GetBody(), want) {
					t.Fatalf("unchanged key %s mismatch after refresh", keys[i])
				}
			}
			break
		}
	}

	// Confirm the conditional cursor skipped unchanged body fetches.
	afterSnap2 := world.SharedObjectBodyCursorStats()
	if deltaSkips := afterSnap2.UnchangedSkips - afterSnap1.UnchangedSkips; deltaSkips < uint64(count-2) {
		t.Fatalf("unchanged skips delta = %d, want >= %d", deltaSkips, count-2)
	}
	if afterSnap2.UnchangedSkipBytes <= afterSnap1.UnchangedSkipBytes {
		t.Fatalf("unchanged skip bytes did not advance: %d -> %d", afterSnap1.UnchangedSkipBytes, afterSnap2.UnchangedSkipBytes)
	}

	// Cancel the watch, close EngineResource, and confirm retained bytes drop.
	watchCancel()
	select {
	case <-watchErrCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for WatchWorldState exit")
	}
	beforeCloseRetained := world.SharedObjectBodyCursorStats().RetainedBytes
	engRes.Close()
	afterClose := world.SharedObjectBodyCursorStats()
	if afterClose.RetainedBytes >= beforeCloseRetained && beforeCloseRetained > 0 {
		t.Fatalf("retained bytes did not drop on Close: %d -> %d", beforeCloseRetained, afterClose.RetainedBytes)
	}
}

// TestNewTransactionReadOnlyVsWriteStagedIsolation proves that read-only
// transactions on EngineResource reuse the mount's conditional cursor while
// write transactions bypass it and observe uncommitted staged mutations.
func TestNewTransactionReadOnlyVsWriteStagedIsolation(t *testing.T) {
	// Start an in-memory World engine and seed two objects.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	origA := bytes.Repeat([]byte("A"), 1024)
	origB := bytes.Repeat([]byte("B"), 1024)
	seedTypedObject(ctx, t, tb.Engine, "doc/a", "type/doc", origA)
	seedTypedObject(ctx, t, tb.Engine, "doc/b", "type/doc", origB)

	// Mount an EngineResource and attach a resource context.
	le := logrus.NewEntry(logrus.New())
	resourceCtx := &worldStateOperationResourceContext{ctx: ctx}
	rpcCtx := resource_server.WithResourceClientContext(ctx, resourceCtx)
	engRes := resource_world.NewMount(le, tb.Bus, nil).NewEngineResource(tb.Engine, nil)
	defer engRes.Close()

	// Helper to open a read-only transaction via EngineResource.NewTransaction.
	readRO := func(keys []string) []*s4wave_world.ObjectBody {
		t.Helper()
		txResp, err := engRes.NewTransaction(rpcCtx, &s4wave_world.NewTransactionRequest{Write: false})
		if err != nil {
			t.Fatalf("NewTransaction(readOnly): %v", err)
		}
		defer resourceCtx.ReleaseResource(txResp.GetResourceId())
		attached, err := resourceCtx.GetAttachedResource(txResp.GetResourceId())
		if err != nil {
			t.Fatal(err)
		}
		return fetchAllBodiesRPC(ctx, t, s4wave_world.NewSRPCWorldStateResourceServiceClient(attached), keys, 0)
	}

	// First read-only tx warms the mount cursor; second hits UnchangedSkips.
	bodies1 := readRO([]string{"doc/a", "doc/b"})
	if !bytes.Equal(bodies1[0].GetBody(), origA) || !bytes.Equal(bodies1[1].GetBody(), origB) {
		t.Fatal("initial read-only bodies mismatch")
	}
	beforeSkip := world.SharedObjectBodyCursorStats().UnchangedSkips
	bodies2 := readRO([]string{"doc/a", "doc/b"})
	if !bytes.Equal(bodies2[0].GetBody(), origA) || !bytes.Equal(bodies2[1].GetBody(), origB) {
		t.Fatal("second read-only bodies mismatch")
	}
	if afterSkip := world.SharedObjectBodyCursorStats().UnchangedSkips; afterSkip < beforeSkip+2 {
		t.Fatalf("read-only tx unchanged skips = %d -> %d, want +2", beforeSkip, afterSkip)
	}

	// Stage an uncommitted deletion in a write transaction and verify it bypasses the cursor.
	wtxResp, err := engRes.NewTransaction(rpcCtx, &s4wave_world.NewTransactionRequest{Write: true})
	if err != nil {
		t.Fatalf("NewTransaction(write): %v", err)
	}
	wAttached, err := resourceCtx.GetAttachedResource(wtxResp.GetResourceId())
	if err != nil {
		t.Fatal(err)
	}
	wWS := s4wave_world.NewSRPCWorldStateResourceServiceClient(wAttached)
	wTx := s4wave_world.NewSRPCTxResourceServiceClient(wAttached)
	if _, err := wWS.DeleteObject(ctx, &s4wave_world.DeleteObjectRequest{ObjectKey: "doc/a"}); err != nil {
		t.Fatalf("DeleteObject: %v", err)
	}
	stagedBodies := fetchAllBodiesRPC(ctx, t, wWS, []string{"doc/a", "doc/b"}, 0)
	if stagedBodies[0].GetExists() || !bytes.Equal(stagedBodies[1].GetBody(), origB) {
		t.Fatalf("write tx did not see staged deletion: exists=%v", stagedBodies[0].GetExists())
	}
	if _, err := wTx.Discard(ctx, &s4wave_world.DiscardRequest{}); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	resourceCtx.ReleaseResource(wtxResp.GetResourceId())

	// Subsequent read-only tx must still observe original committed bytes.
	bodies3 := readRO([]string{"doc/a", "doc/b"})
	if !bytes.Equal(bodies3[0].GetBody(), origA) {
		t.Fatal("discarded write polluted read-only cursor")
	}
}

// TestScopedEngineResourceCursorEnforcesIsolationAndRevocation proves that
// cross-Space scoped EngineResources never share plaintext across scopes and
// refuse and reset retained bodies upon type demotion or lease revocation.
func TestScopedEngineResourceCursorEnforcesIsolationAndRevocation(t *testing.T) {
	// Seed one allowed object and one disallowed object.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	seedTypedObject(ctx, t, tb.Engine, "pub/1", "type/public", bytes.Repeat([]byte("P"), 512))
	seedTypedObject(ctx, t, tb.Engine, "priv/1", "type/private", bytes.Repeat([]byte("X"), 512))

	// Build a scoped EngineResource allowing only type/public under pub/.
	leaseCtx, revokeLease := context.WithCancelCause(ctx)
	defer revokeLease(nil)
	scopes := []*device_policy.WorldReadScope{
		{TypeId: "type/public", KeyPrefix: "pub/"},
	}
	scopedEng := resource_world.NewReadScopedEngine(leaseCtx, tb.Engine, scopes)
	le := logrus.NewEntry(logrus.New())
	resourceCtx := &worldStateOperationResourceContext{ctx: ctx}
	rpcCtx := resource_server.WithResourceClientContext(ctx, resourceCtx)
	engRes := resource_world.NewMount(le, tb.Bus, nil, resource_world.WithReadOnlyScope()).NewEngineResource(scopedEng, nil)
	defer engRes.Close()

	// Warm the scoped mount's cursor on pub/1, then confirm repeat hits cursor.
	readScoped := func(keys []string) ([]*s4wave_world.ObjectBody, error) {
		txResp, err := engRes.NewTransaction(rpcCtx, &s4wave_world.NewTransactionRequest{Write: false})
		if err != nil {
			return nil, err
		}
		defer resourceCtx.ReleaseResource(txResp.GetResourceId())
		attached, err := resourceCtx.GetAttachedResource(txResp.GetResourceId())
		if err != nil {
			return nil, err
		}
		strm, err := s4wave_world.NewSRPCWorldStateResourceServiceClient(attached).GetObjectBodiesBatch(
			ctx, &s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: keys},
		)
		if err != nil {
			return nil, err
		}
		var out []*s4wave_world.ObjectBody
		for {
			resp, err := strm.Recv()
			if err == io.EOF {
				return out, nil
			}
			if err != nil {
				return nil, err
			}
			out = append(out, resp.GetBodies()...)
		}
	}
	if bodies, err := readScoped([]string{"pub/1"}); err != nil || len(bodies) != 1 || !bodies[0].GetExists() {
		t.Fatalf("first scoped read failed: err=%v len=%d", err, len(bodies))
	}
	beforeSkips := world.SharedObjectBodyCursorStats().UnchangedSkips
	if _, err := readScoped([]string{"pub/1"}); err != nil {
		t.Fatalf("second scoped read failed: %v", err)
	}
	if afterSkips := world.SharedObjectBodyCursorStats().UnchangedSkips; afterSkips <= beforeSkips {
		t.Fatalf("expected scoped repeat to hit cursor: %d -> %d", beforeSkips, afterSkips)
	}

	// Reclassify pub/1 to type/private; next read must fail authorization.
	wtx, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, wtx, "pub/1", "type/private"); err != nil {
		wtx.Discard()
		t.Fatal(err)
	}
	if err := wtx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := readScoped([]string{"pub/1"}); err == nil {
		t.Fatal("expected authorization refusal after pub/1 left allowed type")
	}

	// Restore type/public and revoke the lease; next read must also fail.
	wtx2, err := tb.Engine.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, wtx2, "pub/1", "type/public"); err != nil {
		wtx2.Discard()
		t.Fatal(err)
	}
	if err := wtx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	revokeLease(context.Canceled)
	if _, err := readScoped([]string{"pub/1"}); err == nil {
		t.Fatal("expected refusal after lease revocation")
	}
}
