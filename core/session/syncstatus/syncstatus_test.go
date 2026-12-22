package session_syncstatus

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/sobject"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	resource_state "github.com/s4wave/spacewave/bldr/resource/state"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/provider/spacewave/synctelemetry"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

type testSyncStatusSession struct {
	acc provider.ProviderAccount
}

func (s *testSyncStatusSession) GetBus() bus.Bus {
	return nil
}

func (s *testSyncStatusSession) GetSessionRef() *session.SessionRef {
	return nil
}

func (s *testSyncStatusSession) GetPeerId() peer.ID {
	return ""
}

func (s *testSyncStatusSession) GetPrivKey() crypto.PrivKey {
	return nil
}

func (s *testSyncStatusSession) GetProviderAccount() provider.ProviderAccount {
	return s.acc
}

func (s *testSyncStatusSession) AccessStateAtomStore(
	context.Context,
	string,
) (resource_state.StateAtomStore, error) {
	return nil, errors.New("not implemented")
}

func (s *testSyncStatusSession) SnapshotStateAtomStoreIDs(context.Context) ([]string, error) {
	return nil, errors.New("not implemented")
}

func (s *testSyncStatusSession) WatchStateAtomStoreIDs(
	context.Context,
	func(storeIDs []string) error,
) error {
	return errors.New("not implemented")
}

func (s *testSyncStatusSession) GetLockState(
	context.Context,
) (session.SessionLockMode, bool, error) {
	return session.SessionLockMode_SESSION_LOCK_MODE_AUTO_UNLOCK, false, errors.New("not implemented")
}

func (s *testSyncStatusSession) WatchLockState(
	context.Context,
	func(mode session.SessionLockMode, locked bool),
) error {
	return errors.New("not implemented")
}

func (s *testSyncStatusSession) UnlockSession(context.Context, []byte) error {
	return errors.New("not implemented")
}

func (s *testSyncStatusSession) SetLockMode(
	context.Context,
	session.SessionLockMode,
	[]byte,
) error {
	return errors.New("not implemented")
}

func (s *testSyncStatusSession) LockSession(context.Context) error {
	return errors.New("not implemented")
}

func TestWatchSyncStatusInitialSnapshots(t *testing.T) {
	// Run the initial snapshot cases in parallel.
	t.Parallel()

	// Project an initial synced snapshot for each account kind.
	spacewaveAcc := &provider_spacewave.ProviderAccount{}
	spacewaveAcc.SetAccountStatus(provider.ProviderAccountStatus_ProviderAccountStatus_READY)
	tests := []struct {
		name   string
		acc    provider.ProviderAccount
		access s4wave_session.SyncAccountAccessState
	}{
		{
			name:   "local",
			acc:    openLocalAccount{},
			access: s4wave_session.SyncAccountAccessState_SyncAccountAccessState_LOCAL,
		},
		{
			name:   "spacewave",
			acc:    spacewaveAcc,
			access: s4wave_session.SyncAccountAccessState_SyncAccountAccessState_READY,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Run this account case in parallel.
			t.Parallel()

			// Watch sync status for this account.
			ctx, cancel := context.WithCancel(context.Background())
			msgs := make(chan *s4wave_session.WatchSyncStatusResponse, 4)
			errCh := make(chan error, 1)
			go func() {
				errCh <- Watch(ctx, &testSyncStatusSession{acc: test.acc}, func(resp *s4wave_session.WatchSyncStatusResponse) error {
					msgs <- resp
					return nil
				})
			}()

			// Require a synced, idle snapshot with no transfer rate.
			resp := recvSyncStatusResponse(t, msgs)
			transfer := resp.GetCloud().GetTransfer()
			if test.name == "local" {
				transfer = resp.GetPeer().GetTransfer()
			}
			if transfer.GetState() != s4wave_session.SyncStatusState_SyncStatusState_SYNCED {
				t.Fatalf("state = %v, want synced", transfer.GetState())
			}
			if transfer.GetDirection() != s4wave_session.SyncActivityDirection_SyncActivityDirection_NONE {
				t.Fatalf("direction = %v, want none", transfer.GetDirection())
			}
			if resp.GetAccess() != test.access {
				t.Fatalf("access = %v, want %v", resp.GetAccess(), test.access)
			}
			if resp.GetPeer().GetState() != s4wave_session.SyncP2PState_SyncP2PState_NO_PEERS {
				t.Fatalf("p2p = %v, want no peers", resp.GetPeer().GetState())
			}
			if transfer.GetUploadBytesPerSecond() != 0 || transfer.GetDownloadBytesPerSecond() != 0 {
				t.Fatalf(
					"throughput = %d/%d, want idle",
					transfer.GetUploadBytesPerSecond(),
					transfer.GetDownloadBytesPerSecond(),
				)
			}

			// Cancel the watch and expect the stream to end.
			cancel()
			if err := <-errCh; err != context.Canceled {
				t.Fatalf("Watch() = %v, want context canceled", err)
			}
		})
	}
}

// openLocalAccount is an idle account whose readings never change.
type openLocalAccount struct{ provider.ProviderAccount }

// GetTransportSnapshotWithWait implements localAccount.
func (openLocalAccount) GetTransportSnapshotWithWait() (bool, <-chan struct{}) {
	return false, make(<-chan struct{})
}

// GetP2PSyncSnapshotWithWait implements localAccount.
func (openLocalAccount) GetP2PSyncSnapshotWithWait() (bool, <-chan struct{}) {
	return false, make(<-chan struct{})
}

// GetAccountCopyProgress implements localAccount.
func (openLocalAccount) GetAccountCopyProgress() ([]*provider_local.AccountReplicaCopyState, <-chan struct{}) {
	return nil, make(chan struct{})
}

// GetAccountTransferSnapshot implements localAccount.
func (openLocalAccount) GetAccountTransferSnapshot() (dex_solicit.TransferSnapshot, []<-chan struct{}) {
	return dex_solicit.TransferSnapshot{}, []<-chan struct{}{make(chan struct{})}
}

// GetSharedObjectList implements localAccount.
func (openLocalAccount) GetSharedObjectList() *sobject.SharedObjectList {
	return nil
}

func TestBuildLocalSyncStatusSnapshotWaitsForP2P(t *testing.T) {
	// Run the P2P wait check in parallel.
	t.Parallel()

	// Build a local sync snapshot with no pairing engine.
	acc := openLocalAccount{}
	sess := &testSyncStatusSession{acc: acc}

	// Wait on pairing, transport, P2P, copy, and transfer sources.
	_, waitChs := buildLocalSyncStatusSnapshot(sess, acc, nil, time.Now())
	if len(waitChs) != 5 {
		t.Fatalf("wait channel count = %d, want 5", len(waitChs))
	}
}

func TestWaitSyncStatusWaitsForEverySource(t *testing.T) {
	t.Parallel()

	for sourceIdx := range 5 {
		t.Run(fmt.Sprintf("source-%d", sourceIdx), func(t *testing.T) {
			// Run this wait case in parallel.
			t.Parallel()

			// Start a wait over the sync-status channels.
			waitChs, closeSource := testWaitChannels(5, sourceIdx)
			done := make(chan error, 1)
			go func() {
				done <- waitSyncStatus(t.Context(), waitChs)
			}()

			// Time out while every source is still open.
			select {
			case err := <-done:
				t.Fatalf("waitSyncStatus returned before source %d woke: %v", sourceIdx, err)
			case <-time.After(10 * time.Millisecond):
			}

			// Close one source.
			closeSource()

			// Confirm the wait returned.
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("waitSyncStatus returned %v after source %d woke", err, sourceIdx)
				}
			case <-time.After(time.Second):
				t.Fatalf("waitSyncStatus ignored source %d", sourceIdx)
			}
		})
	}
}

func TestSyncStatusSpacewaveAggregation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		telemetry provider_spacewave.SyncTelemetrySnapshot
		state     s4wave_session.SyncStatusState
		direction s4wave_session.SyncActivityDirection
	}{
		{
			name:      "synced",
			state:     s4wave_session.SyncStatusState_SyncStatusState_SYNCED,
			direction: s4wave_session.SyncActivityDirection_SyncActivityDirection_NONE,
		},
		{
			name: "uploading",
			telemetry: provider_spacewave.SyncTelemetrySnapshot{
				PendingUploadBytes: 128,
				PendingUploadCount: 1,
				ActiveUploadBytes:  64,
				InFlightPushes:     1,
			},
			state:     s4wave_session.SyncStatusState_SyncStatusState_ACTIVE,
			direction: s4wave_session.SyncActivityDirection_SyncActivityDirection_UPLOAD,
		},
		{
			name: "downloading",
			telemetry: provider_spacewave.SyncTelemetrySnapshot{
				InFlightFetches: 1,
			},
			state:     s4wave_session.SyncStatusState_SyncStatusState_ACTIVE,
			direction: s4wave_session.SyncActivityDirection_SyncActivityDirection_DOWNLOAD,
		},
		{
			name: "mixed",
			telemetry: provider_spacewave.SyncTelemetrySnapshot{
				PendingUploadBytes: 128,
				InFlightFetches:    1,
			},
			state:     s4wave_session.SyncStatusState_SyncStatusState_ACTIVE,
			direction: s4wave_session.SyncActivityDirection_SyncActivityDirection_UPLOAD_DOWNLOAD,
		},
		{
			name: "error",
			telemetry: provider_spacewave.SyncTelemetrySnapshot{
				LastError: "sync failed",
			},
			state:     s4wave_session.SyncStatusState_SyncStatusState_ERROR,
			direction: s4wave_session.SyncActivityDirection_SyncActivityDirection_NONE,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Run this telemetry case in parallel.
			t.Parallel()

			// Project Spacewave telemetry into the expected sync state.
			resp := syncStatusFromSpacewaveTelemetry(test.telemetry, &syncStatusRateState{}, time.Unix(20, 0))
			if resp.GetTransfer().GetState() != test.state {
				t.Fatalf("state = %v, want %v", resp.GetTransfer().GetState(), test.state)
			}
			if resp.GetTransfer().GetDirection() != test.direction {
				t.Fatalf("direction = %v, want %v", resp.GetTransfer().GetDirection(), test.direction)
			}
			if test.name == "uploading" {
				if resp.GetTransfer().GetActiveUploadBytes() != 64 || resp.GetTransfer().GetInFlightUploadCount() != 1 {
					t.Fatalf("active upload fields = %d/%d, want 64/1",
						resp.GetTransfer().GetActiveUploadBytes(),
						resp.GetTransfer().GetInFlightUploadCount(),
					)
				}
			}
		})
	}
}

func TestSyncStatusLocalNoPeerAggregation(t *testing.T) {
	// Run the no-peer aggregation in parallel.
	t.Parallel()

	// Project an unavailable local transport as synced with no peers.
	resp := syncStatusFromLocalState(
		pairing.Snapshot{Status: pairing.StatusIdle},
		false,
		false,
	)
	if resp.GetTransfer().GetState() != s4wave_session.SyncStatusState_SyncStatusState_SYNCED {
		t.Fatalf("state = %v, want synced", resp.GetTransfer().GetState())
	}
	if resp.GetNetworkState() != s4wave_session.SyncTransportState_SyncTransportState_UNAVAILABLE {
		t.Fatalf("transport = %v, want unavailable", resp.GetNetworkState())
	}
	if resp.GetState() != s4wave_session.SyncP2PState_SyncP2PState_NO_PEERS {
		t.Fatalf("p2p = %v, want no peers", resp.GetState())
	}
}

func TestSyncStatusLocalP2PLifecycleAggregation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		pairing    pairing.Snapshot
		transport  bool
		p2pRunning bool
		state      s4wave_session.SyncStatusState
		p2p        s4wave_session.SyncP2PState
		errMsg     string
	}{
		{
			name:      "transport idle",
			transport: true,
			state:     s4wave_session.SyncStatusState_SyncStatusState_SYNCED,
			p2p:       s4wave_session.SyncP2PState_SyncP2PState_IDLE,
		},
		{
			name: "pairing active",
			pairing: pairing.Snapshot{
				Status: pairing.StatusWaitingForPeer,
			},
			transport: true,
			state:     s4wave_session.SyncStatusState_SyncStatusState_SYNCED,
			p2p:       s4wave_session.SyncP2PState_SyncP2PState_ACTIVE,
		},
		{
			name:       "p2p sync running",
			transport:  true,
			p2pRunning: true,
			state:      s4wave_session.SyncStatusState_SyncStatusState_SYNCED,
			p2p:        s4wave_session.SyncP2PState_SyncP2PState_ACTIVE,
		},
		{
			name: "pairing error",
			pairing: pairing.Snapshot{
				Status: pairing.StatusFailed,
				ErrMsg: "pairing failed",
			},
			transport: true,
			state:     s4wave_session.SyncStatusState_SyncStatusState_ERROR,
			p2p:       s4wave_session.SyncP2PState_SyncP2PState_ERROR,
			errMsg:    "pairing failed",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Run this lifecycle case in parallel.
			t.Parallel()

			// Project the local pairing and transport into the expected P2P state.
			resp := syncStatusFromLocalState(test.pairing, test.transport, test.p2pRunning)
			if resp.GetTransfer().GetState() != test.state {
				t.Fatalf("state = %v, want %v", resp.GetTransfer().GetState(), test.state)
			}
			if resp.GetState() != test.p2p {
				t.Fatalf("p2p = %v, want %v", resp.GetState(), test.p2p)
			}
			if resp.GetLastError() != test.errMsg {
				t.Fatalf("last error = %q, want %q", resp.GetLastError(), test.errMsg)
			}
			if resp.GetTransfer().GetUploadBytesPerSecond() != 0 || resp.GetTransfer().GetDownloadBytesPerSecond() != 0 {
				t.Fatalf(
					"throughput = %d/%d, want no p2p throughput",
					resp.GetTransfer().GetUploadBytesPerSecond(),
					resp.GetTransfer().GetDownloadBytesPerSecond(),
				)
			}
		})
	}
}

func TestSyncStatusRateStateLimitsRateUpdates(t *testing.T) {
	// Run the rate-window check in parallel.
	t.Parallel()

	// Keep the first active sample at zero until the window elapses.
	rate := &syncStatusRateState{}
	first := syncStatusFromSpacewaveTelemetry(provider_spacewave.SyncTelemetrySnapshot{
		InFlightPushes: 1,
		PushedBytes:    0,
	}, rate, time.Unix(30, 0))
	if first.GetTransfer().GetUploadBytesPerSecond() != 0 {
		t.Fatalf("initial upload rate = %d, want 0", first.GetTransfer().GetUploadBytesPerSecond())
	}

	// Ignore a sample inside the rate window.
	limited := syncStatusFromSpacewaveTelemetry(provider_spacewave.SyncTelemetrySnapshot{
		InFlightPushes: 1,
		PushedBytes:    512,
	}, rate, time.Unix(30, int64(500*time.Millisecond)))
	if limited.GetTransfer().GetUploadBytesPerSecond() != 0 {
		t.Fatalf("limited upload rate = %d, want previous 0", limited.GetTransfer().GetUploadBytesPerSecond())
	}

	// Publish the rate after the window elapses.
	updated := syncStatusFromSpacewaveTelemetry(provider_spacewave.SyncTelemetrySnapshot{
		InFlightPushes: 1,
		PushedBytes:    1024,
	}, rate, time.Unix(31, 0))
	if updated.GetTransfer().GetUploadBytesPerSecond() != 1024 {
		t.Fatalf("updated upload rate = %d, want 1024", updated.GetTransfer().GetUploadBytesPerSecond())
	}
}

func TestSyncStatusRateStateIncludesActiveUploadProgress(t *testing.T) {
	// Run the active-upload rate check in parallel.
	t.Parallel()

	// Start the rate window from the first upload sample.
	rate := &syncStatusRateState{}
	_ = syncStatusFromSpacewaveTelemetry(provider_spacewave.SyncTelemetrySnapshot{
		InFlightPushes:               1,
		ActiveUploadBytes:            4096,
		ActiveUploadTransferredBytes: 0,
	}, rate, time.Unix(40, 0))

	// Include in-flight upload progress in the next rate.
	resp := syncStatusFromSpacewaveTelemetry(provider_spacewave.SyncTelemetrySnapshot{
		InFlightPushes:               1,
		ActiveUploadBytes:            4096,
		ActiveUploadTransferredBytes: 2048,
	}, rate, time.Unix(41, 0))
	if resp.GetTransfer().GetUploadBytesPerSecond() != 2048 {
		t.Fatalf("active upload rate = %d, want 2048", resp.GetTransfer().GetUploadBytesPerSecond())
	}
}

func TestSyncStatusSpacewavePackTelemetryFields(t *testing.T) {
	// Run the pack telemetry check in parallel.
	t.Parallel()

	// Copy pack, bloom, lookup, and index counters onto the snapshot.
	resp := syncStatusFromSpacewaveTelemetry(provider_spacewave.SyncTelemetrySnapshot{
		RangeRequestCount:         3,
		RangeResponseBytes:        3072,
		FullResponseFallbackCount: 1,
		FullResponseFallbackBytes: 16,
		LastFullResponseFallback:  16,
		ManifestEntries:           2,
		PackBlockCountTotal:       12,
		PackBlockCountMin:         2,
		PackBlockCountMax:         10,
		PackSizeBytesTotal:        4096,
		PackSizeBytesMin:          1024,
		PackSizeBytesMax:          3072,
		BloomFilterCount:          2,
		BloomMaxFalsePositiveRate: 0.02,
		BloomRiskPackCount:        1,
		LookupCount:               4,
		CandidatePacks:            9,
		OpenedPacks:               5,
		NegativePacks:             3,
		TargetHits:                1,
		LastCandidatePacks:        3,
		LastOpenedPacks:           2,
		LastNegativePacks:         1,
		LastTargetHit:             true,
		IndexCacheHits:            6,
		IndexCacheMisses:          7,
		IndexCacheReadErrors:      1,
		IndexCacheWriteErrors:     2,
		RemoteIndexLoads:          8,
		RemoteIndexBytes:          8192,
		LastRemoteIndexBytes:      512,
		IndexTailFetchCount:       9,
		IndexTailFetchBytes:       2048,
		IndexTailResponseBytes:    1024,
	}, &syncStatusRateState{}, time.Unix(40, 0))
	if resp.GetPackRangeRequestCount() != 3 || resp.GetPackRangeResponseBytes() != 3072 {
		t.Fatalf("unexpected range telemetry: %+v", resp)
	}
	if resp.GetPackManifestEntries() != 2 ||
		resp.GetPackBlockCountTotal() != 12 ||
		resp.GetPackBlockCountMin() != 2 ||
		resp.GetPackBlockCountMax() != 10 {
		t.Fatalf("unexpected manifest telemetry: %+v", resp)
	}
	if resp.GetPackBloomMaxFalsePositiveRate() != 0.02 || resp.GetPackBloomRiskPackCount() != 1 {
		t.Fatalf("unexpected bloom telemetry: %+v", resp)
	}
	if resp.GetPackLookupCount() != 4 ||
		resp.GetPackCandidatePacks() != 9 ||
		resp.GetPackOpenedPacks() != 5 ||
		resp.GetPackNegativePacks() != 3 ||
		resp.GetPackTargetHits() != 1 ||
		!resp.GetPackLastTargetHit() {
		t.Fatalf("unexpected lookup telemetry: %+v", resp)
	}
	if resp.GetPackIndexCacheHits() != 6 ||
		resp.GetPackIndexCacheMisses() != 7 ||
		resp.GetPackRemoteIndexLoads() != 8 ||
		resp.GetPackRemoteIndexBytes() != 8192 ||
		resp.GetPackLastRemoteIndexBytes() != 512 ||
		resp.GetPackIndexTailFetchCount() != 9 ||
		resp.GetPackIndexTailFetchBytes() != 2048 ||
		resp.GetPackIndexTailResponseBytes() != 1024 {
		t.Fatalf("unexpected index telemetry: %+v", resp)
	}
}

func TestSyncStatusProjectsCloudCompositionAndSourceMechanics(t *testing.T) {
	// Run the composition projection in parallel.
	t.Parallel()

	// Project cloud composition and block-store source counters.
	resp := syncStatusFromSpacewaveTelemetry(
		provider_spacewave.SyncTelemetrySnapshot{
			BlockStores: []provider_spacewave.SyncTelemetryBlockStoreSnapshot{{
				BlockStoreID:             "store",
				SharedObjectID:           "object",
				DirectHitCount:           2,
				CloudHitCount:            1,
				CacheHitCount:            3,
				LastSource:               provider_spacewave.SyncTelemetryBlockSourceDirect,
				AcceptedCheckpointHeight: 7,
				CloudRemoteSequence:      9,
			}},
		},
		nil,
		time.Time{})

	// A direct-path failure stays in the peer observation after cloud completion.
	peer := syncStatusFromSpacewaveComposition(provider_spacewave.TransportCompositionSnapshot{
		P2PState:  provider_spacewave.TransportCompositionP2PStateError,
		LastError: "direct link failed",
	})
	if peer.GetState() != s4wave_session.SyncP2PState_SyncP2PState_ERROR || peer.GetLastError() != "direct link failed" {
		t.Fatalf("peer failure = %v", peer)
	}
	if resp.GetTransfer().GetState() != s4wave_session.SyncStatusState_SyncStatusState_SYNCED || resp.GetTransfer().GetLastError() != "" {
		t.Fatalf("cloud progress inherited peer failure: %v", resp)
	}

	// Check that source and convergence counters retain their store identity.
	stores := resp.GetBlockStores()
	if len(stores) != 1 {
		t.Fatalf("block store projections = %d, want 1", len(stores))
	}
	store := stores[0]
	if store.GetBlockStoreId() != "store" ||
		store.GetSharedObjectId() != "object" ||
		store.GetDirectHitCount() != 2 ||
		store.GetCloudHitCount() != 1 ||
		store.GetCacheHitCount() != 3 ||
		store.GetLastSource() != s4wave_session.SyncBlockSource_SyncBlockSource_DIRECT ||
		store.GetAcceptedCheckpointHeight() != 7 ||
		store.GetCloudRemoteSequence() != 9 {
		t.Fatalf("unexpected block store projection: %+v", store)
	}
}

func recvSyncStatusResponse(
	t *testing.T,
	msgs <-chan *s4wave_session.WatchSyncStatusResponse,
) *s4wave_session.WatchSyncStatusResponse {
	t.Helper()
	select {
	case resp := <-msgs:
		return resp
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sync status response")
		return nil
	}
}

func testWaitChannels(count int, sourceIdx int) ([]<-chan struct{}, func()) {
	// Build wait channels and a closer for one of them.
	chans := make([]chan struct{}, count)
	waitChs := make([]<-chan struct{}, 0, count+2)
	waitChs = append(waitChs, nil)
	for i := range chans {
		chans[i] = make(chan struct{})
		waitChs = append(waitChs, chans[i])
	}
	waitChs = append(waitChs, nil)
	return waitChs, func() {
		close(chans[sourceIdx])
	}
}

// _ is a type assertion
var _ session.Session = (*testSyncStatusSession)(nil)

// TestSyncStatusShowsHeldStore checks that a held store's typed held state
// reaches the RPC from the telemetry the store's flush records. The test checks
// that a count from a flush that stopped early is marked as partial and that
// the held state stays while a later pull error replaces LastError. The held
// state clears when the store holds nothing.
func TestSyncStatusShowsHeldStore(t *testing.T) {
	// A flush that stopped early on a failed push found one block: held,
	// with the count a lower bound.
	var telemetry synctelemetry.Store
	since := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	telemetry.SetCorruptDirty("store", 1, since, true)
	project := func() *s4wave_session.SyncCloudProgress {
		return syncStatusFromSpacewaveTelemetry(
			telemetry.Snapshot(),
			nil,
			time.Time{})
	}
	wantHeld := func(stage string, resp *s4wave_session.SyncCloudProgress, count uint32, partial bool) {
		t.Helper()
		held := resp.GetBlockStores()[0].GetHeld()
		if held.GetDamagedBlockCount() != count || held.GetPartial() != partial || !held.GetHeldAt().AsTime().Equal(since) {
			t.Fatalf("%s: held = %v; want %d blocks, partial %v, held at %v", stage, held, count, partial, since)
		}
	}
	wantHeld("partial", project(), 1, true)

	// A complete flush replaces the count and clears partial.
	telemetry.SetCorruptDirty("store", 2, since, false)
	wantHeld("held", project(), 2, false)

	// A later pull error replaces LastError but leaves the held state.
	telemetry.StartPull("store")
	telemetry.FinishPull("store", errors.New("pull failed"))
	resp := project()
	if resp.GetTransfer().GetLastError() != "pull failed" {
		t.Fatalf("last error = %q; want the pull error", resp.GetTransfer().GetLastError())
	}
	wantHeld("after a pull error", resp, 2, false)

	// The held state clears once the store holds nothing back.
	telemetry.SetCorruptDirty("store", 0, time.Time{}, false)
	if held := project().GetBlockStores()[0].GetHeld(); held.SizeVT() != 0 {
		t.Fatalf("held after the store cleared = %v; want unset", held)
	}
}
