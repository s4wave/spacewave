package provider_spacewave

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"github.com/sirupsen/logrus"
)

// maxCreateAttempts is the number of creates a cloud that always answers stale
// sees: the first, and maxStaleRecoveryRetries retries.
const maxCreateAttempts = 1 + maxStaleRecoveryRetries

// sealedTo reports whether any recovery envelope of a posted config state
// opens with priv.
func sealedTo(t *testing.T, configState []byte, priv crypto.PrivKey) bool {
	t.Helper()

	// Decode the envelopes the config state carries.
	config := &api.PostConfigStateRequest{}
	if err := config.UnmarshalVT(configState); err != nil {
		t.Fatal(err)
	}
	if len(config.GetRecoveryEnvelopes()) == 0 {
		t.Fatal("config state has no recovery envelopes")
	}

	// Try to open each with the key.
	for _, env := range config.GetRecoveryEnvelopes() {
		if _, err := sobject.UnlockSOEntityRecoveryEnvelope([]crypto.PrivKey{priv}, env); err == nil {
			return true
		}
	}
	return false
}

// staleCloud is a cloud that lists one keypair for the account and answers each
// create-with-state as its script says.
type staleCloud struct {
	// t reports requests the cloud does not serve.
	t *testing.T
	// mu guards the fields below.
	mu sync.Mutex
	// keypair is the recovery keypair peer the account state lists.
	keypair string
	// stateFetches counts reads of the account state.
	stateFetches int
	// creates are the create requests, in order.
	creates []*api.CreateWithStateRequest
	// script answers the nth create (from one) with a status and error code,
	// or with status 0 to take it. It may change the cloud's keypair.
	script func(n int, c *staleCloud) (int, string)
}

// ServeHTTP serves the account state and the create-with-state route.
func (c *staleCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch r.URL.Path {
	case "/api/account/state":
		c.stateFetches++
		data, err := (&api.AccountStateResponse{
			AccountId:          "test-account",
			EntityId:           "alice",
			SubscriptionStatus: s4wave_provider_spacewave.BillingStatus_BillingStatus_ACTIVE,
			Keypairs:           []*session.EntityKeypair{{PeerId: c.keypair}},
		}).MarshalVT()
		if err != nil {
			c.t.Error(err)
		}
		_, _ = w.Write(data)
	case "/api/sobject/test-so/create-with-state":
		body, err := io.ReadAll(r.Body)
		req := &api.CreateWithStateRequest{}
		if err == nil {
			err = req.UnmarshalVT(body)
		}
		if err != nil {
			c.t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.creates = append(c.creates, req)
		if status, code := c.script(len(c.creates), c); status != 0 {
			writeCloudError(w, status, code)
		}
	default:
		c.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// counts returns the number of account state reads and creates.
func (c *staleCloud) counts() (fetches, creates int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stateFetches, len(c.creates)
}

// newStaleCloudAccount serves a staleCloud listing the keypair of oldPeer and
// returns it with an account that reaches it.
func newStaleCloudAccount(t *testing.T, oldPeer string, script func(int, *staleCloud) (int, string)) (*staleCloud, *ProviderAccount) {
	t.Helper()

	// Serve the cloud for the test.
	cloud := &staleCloud{t: t, keypair: oldPeer, script: script}
	srv := httptest.NewServer(cloud)
	t.Cleanup(srv.Close)

	// Reach it with a session-only account.
	return cloud, NewTestProviderAccount(t, srv.URL)
}

// createTestSpace creates test-so with CreateSharedObjectWithState.
func createTestSpace(acc *ProviderAccount) error {
	return acc.CreateSharedObjectWithState(
		context.Background(),
		logrus.NewEntry(logrus.New()),
		"test-so",
		&sobject.SharedObjectMeta{BodyType: "space"},
		nil,
		[]byte("origin"),
	)
}

// TestCreateSharedObjectWithStateRetriesStaleRecoveryEnvelopes checks that a
// 409 stale_recovery_envelopes reads the account state from the cloud again,
// seals the recovery envelopes to the keypair it lists now, and succeeds on the
// retry.
func TestCreateSharedObjectWithStateRetriesStaleRecoveryEnvelopes(t *testing.T) {
	// Change the account's keypair after the client read the old one, which the
	// cloud notices as stale.
	oldPriv, oldPeer := generateTestKeypair(t)
	newPriv, newPeer := generateTestKeypair(t)
	cloud, acc := newStaleCloudAccount(t, oldPeer.String(), func(n int, c *staleCloud) (int, string) {
		if n == 1 {
			c.keypair = newPeer.String()
			return http.StatusConflict, clouderror.StaleRecoveryEnvelopesCode
		}
		return 0, ""
	})

	// Create the Space.
	if err := createTestSpace(acc); err != nil {
		t.Fatalf("CreateSharedObjectWithState: %v", err)
	}

	// The cloud saw two creates and two reads of the account state.
	fetches, creates := cloud.counts()
	if fetches != 2 || creates != 2 {
		t.Fatalf("state fetches %d, creates %d; want 2 and 2", fetches, creates)
	}

	// The first create sealed to the old keypair only, and the retry to the new.
	first, retry := cloud.creates[0].GetConfigState(), cloud.creates[1].GetConfigState()
	if !sealedTo(t, first, oldPriv) || sealedTo(t, first, newPriv) {
		t.Fatal("first create is not sealed to the old keypair alone")
	}
	if !sealedTo(t, retry, newPriv) || sealedTo(t, retry, oldPriv) {
		t.Fatal("retry is not sealed to the new keypair alone")
	}

	// The retry kept the origin, and the account's cached state holds the new
	// keypair.
	if string(cloud.creates[1].GetTransferOrigin()) != "origin" {
		t.Fatalf("retry origin %q, want origin", cloud.creates[1].GetTransferOrigin())
	}
	info, err := acc.GetAccountState(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if kps := info.GetKeypairs(); len(kps) != 1 || kps[0].GetPeerId() != newPeer.String() {
		t.Fatalf("cached keypairs %v, want the new keypair", kps)
	}
	if after, _ := cloud.counts(); after != 2 {
		t.Fatalf("reading the cached state fetched again: %d fetches", after)
	}
}

// TestCreateSharedObjectWithStateStopsAfterStaleRetries checks that a cloud
// that keeps answering stale gets a bounded number of creates, then the error.
func TestCreateSharedObjectWithStateStopsAfterStaleRetries(t *testing.T) {
	// Answer every create as stale.
	_, peer := generateTestKeypair(t)
	cloud, acc := newStaleCloudAccount(t, peer.String(), func(int, *staleCloud) (int, string) {
		return http.StatusConflict, clouderror.StaleRecoveryEnvelopesCode
	})

	// Create the Space.
	err := createTestSpace(acc)
	if !clouderror.IsStaleRecoveryEnvelopes(err) {
		t.Fatalf("error %v, want stale_recovery_envelopes", err)
	}

	// The client read the keypairs once, then once for each retry.
	fetches, creates := cloud.counts()
	if creates != maxCreateAttempts || fetches != maxCreateAttempts {
		t.Fatalf("creates %d, state fetches %d; want %d each", creates, fetches, maxCreateAttempts)
	}
}

// TestCreateSharedObjectWithStateDoesNotRetryOtherRejections checks that a 409
// for another reason and the 400 invalid_recovery_envelopes return at once.
func TestCreateSharedObjectWithStateDoesNotRetryOtherRejections(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"space conflict", http.StatusConflict, "space_exists"},
		{"conflict without a code", http.StatusConflict, ""},
		{"invalid recovery envelopes", http.StatusBadRequest, "invalid_recovery_envelopes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Answer the create with the rejection.
			_, peer := generateTestKeypair(t)
			cloud, acc := newStaleCloudAccount(t, peer.String(), func(int, *staleCloud) (int, string) {
				return tc.status, tc.code
			})

			// Create the Space.
			err := createTestSpace(acc)
			if !IsCloudErrorStatus(err, tc.status) || clouderror.IsStaleRecoveryEnvelopes(err) {
				t.Fatalf("error %v, want the %d rejection", err, tc.status)
			}

			// One create and one read of the account state.
			if fetches, creates := cloud.counts(); fetches != 1 || creates != 1 {
				t.Fatalf("state fetches %d, creates %d; want 1 and 1", fetches, creates)
			}
		})
	}
}

// friendCloud is a cloud for one friend DM, which answers each create as its
// script says and lists the local account's recovery keypair.
type friendCloud struct {
	// t reports requests the cloud does not serve.
	t *testing.T
	// localPeer is the local session's peer.
	localPeer string
	// targetPeer is the target's session and recovery peer.
	targetPeer string
	// mu guards the fields below.
	mu sync.Mutex
	// recovery is the local account's recovery keypair peer.
	recovery string
	// ready reports whether the friend DM exists.
	ready bool
	// gets counts bootstrap reads.
	gets int
	// creates are the create requests, in order.
	creates []*api.CreateWithStateRequest
	// script answers the nth create (from one) with a status and error code,
	// or with status 0 to take it. It may change the cloud's keypair.
	script func(n int, c *friendCloud) (int, string)
}

// bootstrap builds the bootstrap record the cloud serves.
func (c *friendCloud) bootstrap() *api.GetFriendDmResponse {
	local := &api.FriendDmAccount{
		AccountId:        "test-account",
		EntityUuid:       "entity-a",
		Sessions:         []*api.FriendDmSessionPeer{{PeerId: c.localPeer}},
		RecoveryKeypairs: []*api.FriendDmRecoveryPeer{{PeerId: c.recovery}},
	}
	target := &api.FriendDmAccount{
		AccountId:        "acct-b",
		EntityUuid:       "entity-b",
		Sessions:         []*api.FriendDmSessionPeer{{PeerId: c.targetPeer}},
		RecoveryKeypairs: []*api.FriendDmRecoveryPeer{{PeerId: c.targetPeer}},
	}
	return &api.GetFriendDmResponse{
		Found:          true,
		SharedObjectId: deriveFriendDmSharedObjectID(local, target),
		Ready:          c.ready,
		OwnerAccountId: "test-account",
		OwnerType:      "account",
		Accounts:       []*api.FriendDmAccount{local, target},
	}
}

// ServeHTTP serves the friend DM bootstrap and create route.
func (c *friendCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.URL.Path != "/api/account/friends/acct-b/dm" {
		c.t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(r.Body)
		req := &api.CreateWithStateRequest{}
		if err == nil {
			err = req.UnmarshalVT(body)
		}
		if err != nil {
			c.t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c.creates = append(c.creates, req)
		status, code := c.script(len(c.creates), c)
		if status != 0 {
			writeCloudError(w, status, code)
			return
		}
		c.ready = true
	} else {
		c.gets++
	}
	data, err := c.bootstrap().MarshalVT()
	if err != nil {
		c.t.Error(err)
	}
	_, _ = w.Write(data)
}

// newFriendCloudAccount serves a friendCloud listing the recovery keypair of
// recoveryPeer and returns it with an account that reaches it, and the
// bootstrap the account first reads.
func newFriendCloudAccount(t *testing.T, recoveryPeer string, script func(int, *friendCloud) (int, string)) (*friendCloud, *ProviderAccount, *SessionClient) {
	t.Helper()
	_, targetPeer := generateTestKeypair(t)
	cloud := &friendCloud{t: t, targetPeer: targetPeer.String(), recovery: recoveryPeer, script: script}
	srv := httptest.NewServer(cloud)
	t.Cleanup(srv.Close)
	acc := NewTestProviderAccount(t, srv.URL)
	cloud.localPeer = acc.GetCurrentSessionPeerID().String()
	cli, err := acc.GetSessionClient()
	if err != nil {
		t.Fatal(err)
	}
	return cloud, acc, cli
}

// createFriendDMOnce reads the bootstrap and creates the friend DM.
func createFriendDMOnce(acc *ProviderAccount, cli *SessionClient) (*api.GetFriendDmResponse, error) {
	bootstrap, err := cli.GetFriendDM(context.Background(), "acct-b")
	if err != nil {
		return nil, err
	}
	return acc.createFriendDM(context.Background(), cli, bootstrap, "acct-b", cli.GetSessionSigner().PrivKey())
}

// TestCreateFriendDMRetriesStaleRecoveryEnvelopes checks that a 409
// stale_recovery_envelopes loads the friend DM bootstrap again, seals to the
// recovery keypair it lists now, and succeeds on the retry.
func TestCreateFriendDMRetriesStaleRecoveryEnvelopes(t *testing.T) {
	// Change the local account's recovery keypair after the client read the
	// bootstrap.
	oldPriv, oldPeer := generateTestKeypair(t)
	newPriv, newPeer := generateTestKeypair(t)
	cloud, acc, cli := newFriendCloudAccount(t, oldPeer.String(), func(n int, c *friendCloud) (int, string) {
		if n == 1 {
			c.recovery = newPeer.String()
			return http.StatusConflict, clouderror.StaleRecoveryEnvelopesCode
		}
		return 0, ""
	})

	// Create the friend DM.
	created, err := createFriendDMOnce(acc, cli)
	if err != nil || !created.GetReady() {
		t.Fatalf("createFriendDM: %v, %v", created, err)
	}

	// The cloud saw two creates after two reads of the bootstrap.
	if cloud.gets != 2 || len(cloud.creates) != 2 {
		t.Fatalf("bootstrap reads %d, creates %d; want 2 and 2", cloud.gets, len(cloud.creates))
	}

	// The retry sealed to the new recovery keypair alone.
	first, retry := cloud.creates[0].GetConfigState(), cloud.creates[1].GetConfigState()
	if !sealedTo(t, first, oldPriv) || sealedTo(t, first, newPriv) {
		t.Fatal("first create is not sealed to the old recovery keypair alone")
	}
	if !sealedTo(t, retry, newPriv) || sealedTo(t, retry, oldPriv) {
		t.Fatal("retry is not sealed to the new recovery keypair alone")
	}
}

// TestCreateFriendDMStopsAfterStaleRetries checks that a cloud that keeps
// answering stale gets a bounded number of creates, then the error.
func TestCreateFriendDMStopsAfterStaleRetries(t *testing.T) {
	// Answer every create as stale.
	_, peer := generateTestKeypair(t)
	cloud, acc, cli := newFriendCloudAccount(t, peer.String(), func(int, *friendCloud) (int, string) {
		return http.StatusConflict, clouderror.StaleRecoveryEnvelopesCode
	})

	// Create the friend DM.
	_, err := createFriendDMOnce(acc, cli)
	if !clouderror.IsStaleRecoveryEnvelopes(err) {
		t.Fatalf("error %v, want stale_recovery_envelopes", err)
	}

	// One read of the bootstrap, then one for each retry.
	if len(cloud.creates) != maxCreateAttempts || cloud.gets != maxCreateAttempts {
		t.Fatalf("creates %d, bootstrap reads %d; want %d each", len(cloud.creates), cloud.gets, maxCreateAttempts)
	}
}

// TestCreateFriendDMConflictReloadsWithoutRetry checks that a 409 for another
// reason, which means another writer created the friend DM, reloads the
// bootstrap and does not seal again.
func TestCreateFriendDMConflictReloadsWithoutRetry(t *testing.T) {
	// Let another writer create the friend DM first.
	_, peer := generateTestKeypair(t)
	cloud, acc, cli := newFriendCloudAccount(t, peer.String(), func(_ int, c *friendCloud) (int, string) {
		c.ready = true
		return http.StatusConflict, "friend_dm_exists"
	})

	// Create the friend DM.
	created, err := createFriendDMOnce(acc, cli)
	if err != nil || !created.GetReady() {
		t.Fatalf("createFriendDM: %v, %v", created, err)
	}

	// One create, then the reload after the conflict.
	if len(cloud.creates) != 1 || cloud.gets != 2 {
		t.Fatalf("creates %d, bootstrap reads %d; want 1 and 2", len(cloud.creates), cloud.gets)
	}
}

// TestCreateFriendDMDoesNotRetryInvalidRecoveryEnvelopes checks that the 400
// invalid_recovery_envelopes returns at once.
func TestCreateFriendDMDoesNotRetryInvalidRecoveryEnvelopes(t *testing.T) {
	// Reject the create as malformed.
	_, peer := generateTestKeypair(t)
	cloud, acc, cli := newFriendCloudAccount(t, peer.String(), func(int, *friendCloud) (int, string) {
		return http.StatusBadRequest, "invalid_recovery_envelopes"
	})

	// Create the friend DM.
	_, err := createFriendDMOnce(acc, cli)
	if !IsCloudErrorStatus(err, http.StatusBadRequest) {
		t.Fatalf("error %v, want the 400 rejection", err)
	}

	// One create and no second read.
	if len(cloud.creates) != 1 || cloud.gets != 1 {
		t.Fatalf("creates %d, bootstrap reads %d; want 1 and 1", len(cloud.creates), cloud.gets)
	}
}
