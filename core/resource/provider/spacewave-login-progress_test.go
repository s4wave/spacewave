package resource_provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	auth_method_password "github.com/s4wave/spacewave/auth/method/password"
	"github.com/s4wave/spacewave/core/provider"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/session"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	"gotest.tools/v3/assert"
)

// loginProgressAccountID is the account the login cloud signs keys in to.
const loginProgressAccountID = "login-progress-account"

// loginCloud is a cloud that answers session registration. It rejects the
// first reject distinct entity keys that ask and accepts every later one.
type loginCloud struct {
	// mtx guards the fields below.
	mtx sync.Mutex
	// reject is how many distinct keys the cloud turns away.
	reject int
	// seen lists the distinct peer IDs that asked, in order.
	seen []string
	// requests counts the registrations received.
	requests int
	// arrived is closed by the first registration, when set.
	arrived chan struct{}
	// hold delays every answer until it is closed, when set.
	hold chan struct{}
}

// ServeHTTP answers a session registration for the signing key.
func (c *loginCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Only session registration exists on this cloud.
	if r.URL.Path != "/api/account/session/register" {
		http.NotFound(w, r)
		return
	}

	// Count the registration and announce the first one.
	c.mtx.Lock()
	c.requests++
	if c.requests == 1 && c.arrived != nil {
		close(c.arrived)
	}

	// Rank the signing key among the distinct keys seen so far.
	pid := r.Header.Get("X-Peer-ID")
	rank := -1
	for i, seen := range c.seen {
		if seen == pid {
			rank = i
		}
	}
	if rank < 0 {
		rank = len(c.seen)
		c.seen = append(c.seen, pid)
	}
	reject, hold := rank < c.reject, c.hold
	c.mtx.Unlock()

	// Wait while the test holds the cloud's answers.
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}

	// Turn a rejected key away the way the cloud reports a wrong credential.
	if reject {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"code":"unknown_entity","message":"unknown_entity"}`))
		return
	}

	// Accept the key for the account.
	out, _ := (&api.RegisterSessionResponse{PeerId: pid, AccountId: loginProgressAccountID}).MarshalVT()
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(out)
}

// count returns the registrations received and the distinct keys that asked.
func (c *loginCloud) count() (requests, keys int) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.requests, len(c.seen)
}

// newLoginProgressEnv serves a Spacewave provider whose cloud is cloud, with
// the cloud's account already holding a session, and returns the provider's
// Resource service client. Unless fullCost is set, the test's logins derive
// their keys at a low scrypt cost, since the race detector slows one
// derivation at the production cost past the test's deadline.
func newLoginProgressEnv(ctx context.Context, t *testing.T, cloud *loginCloud, fullCost bool) s4wave_provider_spacewave.SRPCSpacewaveProviderResourceServiceClient {
	// Lower the cost of the keys the logins derive.
	t.Helper()
	if !fullCost {
		auth_method_password.LowerScryptCostForTest(t, 10)
	}

	// Serve the cloud and the provider that talks to it.
	srv := httptest.NewServer(cloud)
	t.Cleanup(srv.Close)
	ctrl, _, rootClient, _ := newTestSpacewaveResourceEnv(ctx, t, srv.URL)

	// Register the account's session, which a login then reuses, so no
	// account has to mount.
	sessRef := &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "login-progress-session",
			ProviderId:        "spacewave",
			ProviderAccountId: loginProgressAccountID,
		},
	}
	_, err := ctrl.RegisterSession(ctx, sessRef, &session.SessionMetadata{DisplayName: "alice"})
	assert.NilError(t, err)
	return s4wave_provider_spacewave.NewSRPCSpacewaveProviderResourceServiceClient(rootClient)
}

// passwordLoginRequest builds the LoginAccount request of a password login.
func passwordLoginRequest(entityID, password string) *s4wave_provider_spacewave.LoginAccountRequest {
	return &s4wave_provider_spacewave.LoginAccountRequest{
		EntityId: entityID,
		Credential: &s4wave_provider_spacewave.LoginAccountRequest_Password{
			Password: &s4wave_provider_spacewave.PasswordCredential{Password: password},
		},
	}
}

// readLoginProgress reads a LoginAccountWithProgress stream to its end. It
// returns the phases in the order they arrived and the response, and fails
// the test when the stream carries anything after the response.
func readLoginProgress(
	t *testing.T,
	strm s4wave_provider_spacewave.SRPCSpacewaveProviderResourceService_LoginAccountWithProgressClient,
) ([]s4wave_provider_spacewave.LoginAccountPhase, *s4wave_provider_spacewave.LoginAccountResponse) {
	// Collect messages until the server ends the stream.
	t.Helper()
	var phases []s4wave_provider_spacewave.LoginAccountPhase
	var resp *s4wave_provider_spacewave.LoginAccountResponse
	for {
		// Read the next message, which must precede any response.
		msg, err := strm.Recv()
		if err == io.EOF {
			return phases, resp
		}
		assert.NilError(t, err)
		assert.Assert(t, resp == nil, "message after the response: %v", msg)

		// Sort the message into a phase or the response.
		switch body := msg.GetBody().(type) {
		case *s4wave_provider_spacewave.LoginAccountProgress_Phase:
			phases = append(phases, body.Phase)
		case *s4wave_provider_spacewave.LoginAccountProgress_Response:
			resp = body.Response
		default:
			t.Fatalf("unexpected message %v", msg)
		}
	}
}

// TestLoginAccountWithProgress checks that a password login streams the
// phases it really enters, in order, before its response: the key derivation
// before any cloud request, the retry only when the cloud rejects the current
// key of credentials that have a legacy one, and the account load only once
// the cloud accepts a key. Canceling a login that is deriving its key at the
// production scrypt cost ends it before it reaches the cloud.
func TestLoginAccountWithProgress(t *testing.T) {
	// Name the phases the cases expect.
	const (
		deriving    = s4wave_provider_spacewave.LoginAccountPhase_LoginAccountPhase_DERIVING_KEY
		registering = s4wave_provider_spacewave.LoginAccountPhase_LoginAccountPhase_REGISTERING_SESSION
		legacyRetry = s4wave_provider_spacewave.LoginAccountPhase_LoginAccountPhase_LEGACY_RETRY
		loading     = s4wave_provider_spacewave.LoginAccountPhase_LoginAccountPhase_LOADING_ACCOUNT
	)
	type phaseList = []s4wave_provider_spacewave.LoginAccountPhase

	// Run one login per case against its own cloud and provider.
	t.Run("current key", func(t *testing.T) {
		// The cloud accepts the first key it sees.
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
		defer cancel()
		cloud := &loginCloud{}
		cli := newLoginProgressEnv(ctx, t, cloud, false)

		// The login derives, registers and loads, then answers with the session.
		strm, err := cli.LoginAccountWithProgress(ctx, passwordLoginRequest("alice", "hunter2"))
		assert.NilError(t, err)
		phases, resp := readLoginProgress(t, strm)
		assert.DeepEqual(t, phases, phaseList{deriving, registering, loading})
		assert.Equal(t, resp.GetSession().GetSessionRef().GetProviderResourceRef().GetProviderAccountId(), loginProgressAccountID)
		requests, keys := cloud.count()
		assert.Equal(t, requests, 1)
		assert.Equal(t, keys, 1)
	})

	t.Run("legacy retry", func(t *testing.T) {
		// The cloud rejects the first key and accepts the second, as it does
		// for an account that stores only its legacy key.
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
		defer cancel()
		cloud := &loginCloud{reject: 1}
		cli := newLoginProgressEnv(ctx, t, cloud, false)

		// A 70 byte password has a legacy key, so the login reports the retry
		// between the rejected registration and the account load.
		strm, err := cli.LoginAccountWithProgress(ctx, passwordLoginRequest("alice", strings.Repeat("p", 70)))
		assert.NilError(t, err)
		phases, resp := readLoginProgress(t, strm)
		assert.DeepEqual(t, phases, phaseList{deriving, registering, legacyRetry, loading})
		assert.Assert(t, resp.GetSession() != nil)
		_, keys := cloud.count()
		assert.Equal(t, keys, 2)
	})

	t.Run("wrong password", func(t *testing.T) {
		// The cloud rejects every key.
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
		defer cancel()
		cloud := &loginCloud{reject: 8}
		cli := newLoginProgressEnv(ctx, t, cloud, false)

		// A short password has no legacy key: the login stops after the
		// rejected registration and never reports a retry or a load.
		strm, err := cli.LoginAccountWithProgress(ctx, passwordLoginRequest("alice", "hunter2"))
		assert.NilError(t, err)
		phases, resp := readLoginProgress(t, strm)
		assert.DeepEqual(t, phases, phaseList{deriving, registering})
		assert.Equal(t, resp.GetErrorCode(), "wrong_password")

		// The unary login reaches the same outcome without a stream.
		unary, err := cli.LoginAccount(ctx, passwordLoginRequest("alice", "hunter2"))
		assert.NilError(t, err)
		assert.Equal(t, unary.GetErrorCode(), "wrong_password")
	})

	t.Run("phases arrive while the login runs", func(t *testing.T) {
		// The cloud holds its answer, so the login stays in its registration.
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
		defer cancel()
		cloud := &loginCloud{arrived: make(chan struct{}), hold: make(chan struct{})}
		cli := newLoginProgressEnv(ctx, t, cloud, false)
		strm, err := cli.LoginAccountWithProgress(ctx, passwordLoginRequest("alice", "hunter2"))
		assert.NilError(t, err)

		// The derivation is reported before the cloud hears of the login.
		msg, err := strm.Recv()
		assert.NilError(t, err)
		assert.Equal(t, msg.GetPhase(), deriving)
		requests, _ := cloud.count()
		assert.Equal(t, requests, 0)

		// The registration is reported while the cloud still holds its answer.
		msg, err = strm.Recv()
		assert.NilError(t, err)
		assert.Equal(t, msg.GetPhase(), registering)
		<-cloud.arrived

		// Released, the login loads the account and answers.
		close(cloud.hold)
		phases, resp := readLoginProgress(t, strm)
		assert.DeepEqual(t, phases, phaseList{loading})
		assert.Assert(t, resp.GetSession() != nil)
	})

	t.Run("canceled while deriving", func(t *testing.T) {
		// Start a login at the production scrypt cost, whose derivation
		// outlasts the cancellation, and wait for it to report the derivation.
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
		defer cancel()
		cloud := &loginCloud{}
		cli := newLoginProgressEnv(ctx, t, cloud, true)

		// Open the login's stream under a context of its own.
		loginCtx, cancelLogin := context.WithCancel(ctx)
		defer cancelLogin()
		strm, err := cli.LoginAccountWithProgress(loginCtx, passwordLoginRequest("alice", "hunter2"))
		assert.NilError(t, err)

		// The login reports its key derivation.
		msg, err := strm.Recv()
		assert.NilError(t, err)
		assert.Equal(t, msg.GetPhase(), deriving)

		// Canceling ends the stream without a response, and the login never
		// reaches the cloud.
		cancelLogin()
		_, err = strm.Recv()
		assert.Assert(t, err != nil)
		assert.Assert(t, ctx.Err() == nil)
		requests, _ := cloud.count()
		assert.Equal(t, requests, 0)
	})
}
