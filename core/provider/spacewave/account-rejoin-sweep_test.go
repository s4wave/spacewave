package provider_spacewave

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/aperturerobotics/util/routine"
	provider "github.com/s4wave/spacewave/core/provider"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/entitykeystore"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
)

// TestRunSelfRejoinSweepNoSubscriptionSkipsFetch covers the no-access fast
// path: an account whose subscription state does not permit SO list access
// must short-circuit the sweep with zero HTTP traffic. Hot path for the
// "reconnect during dormant subscription" case where the sweep would
// otherwise fan out a /sobject/list fetch already known to be rejected.
func TestRunSelfRejoinSweepNoSubscriptionSkipsFetch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("unexpected HTTP call from rejoin sweep: %s", r.URL.Path)
	}))
	defer srv.Close()

	acc := NewTestProviderAccount(t, srv.URL)

	if err := acc.runSelfRejoinSweep(context.Background(), &selfRejoinSweepState{
		generation: 1,
	}); err != nil {
		t.Fatalf("runSelfRejoinSweep: %v", err)
	}
}

// TestRunSelfRejoinSweepEmptyListSingleFetch covers the warm-but-empty path:
// active subscription, server returns an empty SO list. The sweep must issue
// exactly one /sobject/list fetch and exit cleanly without per-SO mount
// traffic. This request bound protects against per-mount rejoin storms
// when reconnect fires against an account with no shared objects.
func TestRunSelfRejoinSweepEmptyListSingleFetch(t *testing.T) {
	var (
		mu   sync.Mutex
		hits = make(map[string]int)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/api/sobject/list":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(mustMarshalVT(t, &sobject.SharedObjectList{}))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	acc := NewTestProviderAccount(t, srv.URL)
	acc.syncSharedObjectListAccess(
		s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
	)

	if err := acc.runSelfRejoinSweep(context.Background(), &selfRejoinSweepState{
		generation: 1,
	}); err != nil {
		t.Fatalf("runSelfRejoinSweep: %v", err)
	}

	mu.Lock()
	got := hits["/api/sobject/list"]
	mu.Unlock()
	if got != 1 {
		t.Fatalf("expected 1 /sobject/list fetch, got %d (full hit map: %v)", got, hits)
	}
}

func TestRunSelfRejoinSweepProcessesMailboxesWithoutMounting(t *testing.T) {
	var (
		mu   sync.Mutex
		hits = make(map[string]int)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		mu.Unlock()
		switch r.URL.Path {
		case "/api/sobject/list":
			_, _ = w.Write(mustMarshalVT(t, &sobject.SharedObjectList{
				SharedObjects: []*sobject.SharedObjectListEntry{
					{Ref: sobject.NewSharedObjectRef("spacewave", "test-account", "so-1", SobjectBlockStoreID("so-1"))},
					{Ref: sobject.NewSharedObjectRef("spacewave", "test-account", "so-2", SobjectBlockStoreID("so-2"))},
				},
			}))
		case "/api/sobject/so-1/invite-mailbox",
			"/api/sobject/so-2/invite-mailbox":
			_, _ = w.Write(mustMarshalVT(t, &api.GetMailboxResponse{}))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	acc := NewTestProviderAccount(t, srv.URL)
	acc.syncSharedObjectListAccess(
		s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
	)

	if err := acc.runSelfRejoinSweep(context.Background(), &selfRejoinSweepState{
		generation: 1,
	}); err != nil {
		t.Fatalf("runSelfRejoinSweep: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if hits["/api/sobject/list"] != 1 {
		t.Fatalf("expected 1 /sobject/list fetch, got %d", hits["/api/sobject/list"])
	}
	if hits["/api/sobject/so-1/invite-mailbox"] != 1 {
		t.Fatalf("expected so-1 mailbox fetch, got %d", hits["/api/sobject/so-1/invite-mailbox"])
	}
	if hits["/api/sobject/so-2/invite-mailbox"] != 1 {
		t.Fatalf("expected so-2 mailbox fetch, got %d", hits["/api/sobject/so-2/invite-mailbox"])
	}
}

func TestRunSelfRejoinSweepCoalescesUnknownSONotifyDuringListFetch(t *testing.T) {
	var (
		mu        sync.Mutex
		listCalls int
		hits      = make(map[string]int)
	)
	firstListStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits[r.URL.Path]++
		call := hits[r.URL.Path]
		if r.URL.Path == "/api/sobject/list" {
			listCalls++
		}
		mu.Unlock()

		switch r.URL.Path {
		case "/api/sobject/list":
			if call == 1 {
				close(firstListStarted)
				<-r.Context().Done()
				return
			}
			_, _ = w.Write(mustMarshalVT(t, &sobject.SharedObjectList{
				SharedObjects: []*sobject.SharedObjectListEntry{
					{Ref: sobject.NewSharedObjectRef("spacewave", "test-account", "so-1", SobjectBlockStoreID("so-1"))},
					{Ref: sobject.NewSharedObjectRef("spacewave", "test-account", "so-2", SobjectBlockStoreID("so-2"))},
				},
			}))
		case "/api/sobject/so-1/invite-mailbox",
			"/api/sobject/so-2/invite-mailbox":
			_, _ = w.Write(mustMarshalVT(t, &api.GetMailboxResponse{}))
		default:
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	acc := NewTestProviderAccount(t, srv.URL)
	acc.syncSharedObjectListAccess(
		s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
	)

	errCh := make(chan error, 1)
	go func() {
		errCh <- acc.runSelfRejoinSweep(context.Background(), &selfRejoinSweepState{
			generation: 1,
		})
	}()
	<-firstListStarted

	acc.handleAccountSONotify(context.Background(), "so-unknown-1", &api.SONotifyEventPayload{
		ChangeType: "op",
	})
	acc.handleAccountSONotify(context.Background(), "so-unknown-2", &api.SONotifyEventPayload{
		ChangeType: "op",
	})

	if err := <-errCh; err != nil {
		t.Fatalf("runSelfRejoinSweep: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if listCalls != 2 {
		t.Fatalf("expected first canceled fetch plus one coalesced refetch, got %d", listCalls)
	}
	if hits["/api/sobject/so-1/invite-mailbox"] != 1 {
		t.Fatalf("expected so-1 mailbox fetch, got %d", hits["/api/sobject/so-1/invite-mailbox"])
	}
	if hits["/api/sobject/so-2/invite-mailbox"] != 1 {
		t.Fatalf("expected so-2 mailbox fetch, got %d", hits["/api/sobject/so-2/invite-mailbox"])
	}
}

// TestBuildSelfRejoinSweepStateLockedRequiresBootstrapAndTrigger checks the sweep requires fetched state and a trigger.
func TestBuildSelfRejoinSweepStateLockedRequiresBootstrapAndTrigger(t *testing.T) {
	acc := &ProviderAccount{
		sessionClient: &SessionClient{
			SignedHTTPClient: &SignedHTTPClient{
				signer: newSessionSigner("", "peer-1", 0, testSigner(t), nil),
			},
		},
	}
	acc.state.status = provider.ProviderAccountStatus_ProviderAccountStatus_READY
	acc.state.info = &api.AccountStateResponse{
		SubscriptionStatus: s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
	}
	acc.state.lastFetchedEpoch = 7
	acc.state.selfRejoinSweepGeneration = 1

	if got := acc.buildSelfRejoinSweepStateLocked(); got != nil {
		t.Fatalf("expected nil sweep state before bootstrap, got %+v", got)
	}

	acc.state.accountBootstrapFetched = true
	acc.state.selfRejoinSweepGeneration = 0
	if got := acc.buildSelfRejoinSweepStateLocked(); got != nil {
		t.Fatalf("expected nil sweep state before any trigger, got %+v", got)
	}

	acc.state.selfRejoinSweepGeneration = 2
	acc.state.info.Keypairs = []*session.EntityKeypair{{PeerId: "peer-1"}}
	got := acc.buildSelfRejoinSweepStateLocked()
	if got == nil {
		t.Fatal("expected sweep state after bootstrap and trigger")
	}
	if got.fetchedEpoch != 7 {
		t.Fatalf("expected fetched epoch 7, got %d", got.fetchedEpoch)
	}
	if got.generation != 2 {
		t.Fatalf("expected generation 2, got %d", got.generation)
	}
	if len(got.keypairs) != 1 || got.keypairs[0].GetPeerId() != "peer-1" {
		t.Fatalf("unexpected keypairs snapshot: %+v", got.keypairs)
	}
}

// TestSetSelfRejoinSweepStateKeepsRunningForEqualState checks that refreshing
// a running sweep with an equal state leaves the running flag set.
func TestSetSelfRejoinSweepStateKeepsRunningForEqualState(t *testing.T) {
	ctx := t.Context()
	acc := &ProviderAccount{
		selfRejoinSweep: routine.NewStateRoutineContainer(equalSelfRejoinSweepState),
	}
	started := make(chan struct{})
	acc.selfRejoinSweep.SetStateRoutine(func(ctx context.Context, _ *selfRejoinSweepState) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	acc.selfRejoinSweep.SetContext(ctx, false)

	// Start the sweep, then refresh it with an equal state while it runs.
	acc.setSelfRejoinSweepState(&selfRejoinSweepState{generation: 1})
	<-started
	acc.setSelfRejoinSweepState(&selfRejoinSweepState{generation: 1})

	var running bool
	acc.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		running = acc.GetSelfRejoinSweepRunning()
	})
	if !running {
		t.Fatal("expected the sweep to stay running after an equal refresh")
	}
}

func TestBumpSelfRejoinSweepGenerationNoRoutineNoOp(t *testing.T) {
	acc := &ProviderAccount{}
	acc.bumpSelfRejoinSweepGeneration()
	if acc.state.selfRejoinSweepGeneration != 1 {
		t.Fatalf("expected generation 1, got %d", acc.state.selfRejoinSweepGeneration)
	}
}

func TestPrimeSelfRejoinSweepFromUnlockedEntityKeys(t *testing.T) {
	priv, pid := generateTestKeypair(t)
	store := entitykeystore.NewEntityKeyStore()
	store.Unlock(pid, priv)
	acc := &ProviderAccount{
		entityKeyStore: store,
	}

	acc.primeSelfRejoinSweepFromUnlockedEntityKeys()

	if acc.state.selfRejoinSweepGeneration != 1 {
		t.Fatalf("expected generation 1, got %d", acc.state.selfRejoinSweepGeneration)
	}
}

func testSigner(t *testing.T) crypto.PrivKey {
	t.Helper()
	priv, _ := generateTestKeypair(t)
	return priv
}
