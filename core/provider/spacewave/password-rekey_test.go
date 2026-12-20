package provider_spacewave

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	auth_method_password "github.com/s4wave/spacewave/auth/method/password"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// rekeyCloud is a cloud account's keypair set behind the multi-sig keypair
// routes. It accepts an action only when every signature verifies and comes
// from a stored key, as the cloud does at threshold zero.
type rekeyCloud struct {
	mtx        sync.Mutex
	keys       map[string]bool
	failRemove bool
	failAdd    bool
	requests   int
}

// ServeHTTP applies one keypair add or remove.
func (c *rekeyCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.requests++

	// Verify each signature against a stored key.
	body, _ := io.ReadAll(r.Body)
	req := &api.MultiSigRequest{}
	env := &api.MultiSigActionEnvelope{}
	if req.UnmarshalVT(body) != nil || env.UnmarshalVT(req.GetEnvelope()) != nil {
		writeCloudError(w, http.StatusBadRequest, "invalid_protobuf")
		return
	}
	for _, sig := range req.GetSignatures() {
		pid, err := peer.IDB58Decode(sig.GetPeerId())
		if err != nil || !c.keys[sig.GetPeerId()] {
			writeCloudError(w, http.StatusForbidden, "unknown_keypair")
			return
		}
		pub, err := pid.ExtractPublicKey()
		if err != nil {
			writeCloudError(w, http.StatusForbidden, "invalid_signature")
			return
		}
		if ok, err := pub.Verify(BuildMultiSigPayload(sig.GetSignedAt(), req.GetEnvelope()), sig.GetSignature()); err != nil || !ok {
			writeCloudError(w, http.StatusForbidden, "invalid_signature")
			return
		}
	}

	// Apply the action.
	resp := &api.MultiSigActionResponse{}
	switch {
	case c.failAdd && strings.HasSuffix(r.URL.Path, "/keypair/add"),
		c.failRemove && strings.HasSuffix(r.URL.Path, "/keypair/remove"):
		writeCloudError(w, http.StatusBadRequest, "threshold_violation")
		return
	case strings.HasSuffix(r.URL.Path, "/keypair/add"):
		action := &api.AddKeypairAction{}
		_ = action.UnmarshalVT(env.GetPayload())
		if c.keys[action.GetKeypair().GetPeerId()] {
			writeCloudError(w, http.StatusConflict, "keypair_exists")
			return
		}
		c.keys[action.GetKeypair().GetPeerId()] = true
		resp.Result = &api.MultiSigActionResponse_KeypairAdd{KeypairAdd: &api.KeypairAddResult{}}
	case strings.HasSuffix(r.URL.Path, "/keypair/remove"):
		action := &api.RemoveKeypairAction{}
		_ = action.UnmarshalVT(env.GetPayload())
		if len(c.keys) == 1 {
			writeCloudError(w, http.StatusBadRequest, "last_keypair")
			return
		}
		delete(c.keys, action.GetPeerId())
		resp.Result = &api.MultiSigActionResponse_KeypairRemove{KeypairRemove: &api.KeypairRemoveResult{Removed: true}}
	}
	out, _ := resp.MarshalVT()
	_, _ = w.Write(out)
}

// writeCloudError answers with the cloud's JSON error body.
func writeCloudError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":"` + code + `","message":"` + code + `"}`))
}

// login accepts a key the account stores, as session registration does.
func (c *rekeyCloud) login(key crypto.PrivKey, pid peer.ID) (peer.ID, error) {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if !c.keys[pid.String()] {
		return "", ErrUnknownEntity
	}
	return pid, nil
}

// has reports whether the account stores pid.
func (c *rekeyCloud) has(pid peer.ID) bool {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.keys[pid.String()]
}

// TestRekeyLegacyPassword checks that a login through a legacy password key
// moves the account to the current key, that the legacy key then no longer
// signs in, and that a refused or switched-off re-key never leaves the account
// without a key the credentials derive.
func TestRekeyLegacyPassword(t *testing.T) {
	// Each case builds a cloud whose account stores the given keys.
	newCloud := func(t *testing.T, keys ...peer.ID) (*rekeyCloud, *Provider) {
		// Serve the account's keys to a provider that talks to this cloud.
		c := &rekeyCloud{keys: map[string]bool{}}
		for _, k := range keys {
			c.keys[k.String()] = true
		}
		srv := httptest.NewServer(c)
		t.Cleanup(srv.Close)
		return c, &Provider{le: logrus.NewEntry(logrus.New()), httpCli: srv.Client(), endpoint: srv.URL, signingEnvPfx: DefaultSigningEnvPrefix}
	}

	t.Run("login", func(t *testing.T) {
		// Skip the seconds and 1GiB each of the three derivations costs at the
		// default scrypt cost.
		auth_method_password.LowerScryptCostForTest(t, 10)

		// An account a GoScript v0.5.5 build created stores only the legacy key.
		username, password := "rekey-user", []byte(strings.Repeat("p", 70))
		legacyPriv, ok, err := auth_method_password.LegacyKeyWithUsernamePassword(username, password)
		if err != nil || !ok {
			t.Fatalf("legacy key: %v %v", ok, err)
		}
		_, currentPriv, err := auth_method_password.BuildParametersWithUsernamePassword(username, password)
		if err != nil {
			t.Fatal(err)
		}
		legacyPID, _ := peer.IDFromPrivateKey(legacyPriv)
		currentPID, _ := peer.IDFromPrivateKey(currentPriv)
		c, p := newCloud(t, legacyPID)

		// The first login signs in through the legacy key, which the session
		// mount unlocks, and re-keys.
		var retries int
		onRetry := func() { retries++ }
		got, legacy, err := LoginWithPasswordKey(t.Context(), username, password, currentPriv, onRetry, c.login)
		if err != nil || got != legacyPID || legacy == nil || retries != 1 {
			t.Fatalf("legacy login: %v %v %v retries %d", got, legacy != nil, err, retries)
		}
		ref := p.RetainEntityKeyBootstrap("acct", legacy, legacyPID)
		defer ref.Release()
		accepted := p.RekeyLegacyPassword(t.Context(), "acct", legacy, currentPriv)
		if !c.has(currentPID) || c.has(legacyPID) {
			t.Fatalf("account keys after re-key: %v", c.keys)
		}

		// The session signs with the current key and no longer the removed one.
		store := p.GetEntityKeyStore("acct")
		if !store.IsUnlocked(currentPID) || store.IsUnlocked(legacyPID) {
			t.Fatalf("unlocked keys after re-key: current %v legacy %v", store.IsUnlocked(currentPID), store.IsUnlocked(legacyPID))
		}

		// Reauthentication unlocks the returned key again, which must leave it
		// able to sign for the current peer ID.
		reref := p.RetainEntityKeyBootstrap("acct", accepted, currentPID)
		defer reref.Release()
		assertSignsAs(t, accepted, currentPID)

		// The next login uses the current key and leaves the account alone.
		requests := c.requests
		got, legacy, err = LoginWithPasswordKey(t.Context(), username, password, currentPriv, onRetry, c.login)
		if err != nil || got != currentPID || legacy != nil || retries != 1 {
			t.Fatalf("current login: %v %v %v retries %d", got, legacy != nil, err, retries)
		}
		p.RekeyLegacyPassword(t.Context(), "acct", legacy, currentPriv)
		if c.requests != requests {
			t.Fatal("current login sent a keypair request")
		}
	})

	t.Run("refused", func(t *testing.T) {
		legacyPriv, legacyPID := generateTestKeypair(t)
		currentPriv, currentPID := generateTestKeypair(t)

		// A refused add keeps the account on the legacy key.
		c, p := newCloud(t, legacyPID)
		c.failAdd = true
		assertSignsAs(t, p.RekeyLegacyPassword(t.Context(), "acct", legacyPriv, currentPriv), legacyPID)
		if !c.has(legacyPID) {
			t.Fatal("failed add lost the legacy key")
		}

		// A refused removal keeps both keys, continues with the current one,
		// and stops signing with the legacy one.
		c.failAdd, c.failRemove = false, true
		ref := p.RetainEntityKeyBootstrap("acct", legacyPriv, legacyPID)
		defer ref.Release()
		accepted := p.RekeyLegacyPassword(t.Context(), "acct", legacyPriv, currentPriv)
		if !c.has(legacyPID) || !c.has(currentPID) {
			t.Fatalf("failed removal: keys %v", c.keys)
		}
		assertSignsAs(t, accepted, currentPID)
		store := p.GetEntityKeyStore("acct")
		if !store.IsUnlocked(currentPID) || store.IsUnlocked(legacyPID) {
			t.Fatalf("failed removal: unlocked current %v legacy %v", store.IsUnlocked(currentPID), store.IsUnlocked(legacyPID))
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		legacyPriv, legacyPID := generateTestKeypair(t)
		currentPriv, currentPID := generateTestKeypair(t)

		// Another login added the current key but has not removed the legacy
		// one: the add answers keypair_exists and the removal goes ahead.
		c, p := newCloud(t, legacyPID, currentPID)
		ref := p.RetainEntityKeyBootstrap("acct", legacyPriv, legacyPID)
		defer ref.Release()
		assertSignsAs(t, p.RekeyLegacyPassword(t.Context(), "acct", legacyPriv, currentPriv), currentPID)
		if !c.has(currentPID) || c.has(legacyPID) {
			t.Fatalf("after keypair_exists: keys %v", c.keys)
		}

		// Another login finished the re-key: the legacy key no longer signs,
		// so the add answers unknown_keypair and nothing more is sent. The
		// locks above scrubbed the first keys, so this case takes new ones.
		legacyPriv, legacyPID = generateTestKeypair(t)
		currentPriv, currentPID = generateTestKeypair(t)
		c, p = newCloud(t, currentPID)
		ref2 := p.RetainEntityKeyBootstrap("acct", legacyPriv, legacyPID)
		defer ref2.Release()
		assertSignsAs(t, p.RekeyLegacyPassword(t.Context(), "acct", legacyPriv, currentPriv), currentPID)
		store := p.GetEntityKeyStore("acct")
		if c.requests != 1 || !store.IsUnlocked(currentPID) || store.IsUnlocked(legacyPID) {
			t.Fatalf("after unknown_keypair: requests %d unlocked current %v legacy %v", c.requests, store.IsUnlocked(currentPID), store.IsUnlocked(legacyPID))
		}
	})

	t.Run("switch-off", func(t *testing.T) {
		legacyPriv, legacyPID := generateTestKeypair(t)
		currentPriv, _ := generateTestKeypair(t)
		c, p := newCloud(t, legacyPID)
		legacyPasswordRekeyOff = true
		t.Cleanup(func() { legacyPasswordRekeyOff = false })
		accepted := p.RekeyLegacyPassword(t.Context(), "acct", legacyPriv, currentPriv)
		if c.requests != 0 {
			t.Fatal("switched-off re-key changed the account")
		}
		assertSignsAs(t, accepted, legacyPID)
	})
}

// assertSignsAs checks that priv makes a signature that pid's public key
// verifies, which fails for a scrubbed or mismatched key.
func assertSignsAs(t *testing.T, priv crypto.PrivKey, pid peer.ID) {
	t.Helper()
	msg := []byte("rekey")
	sig, err := priv.Sign(msg)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := pid.ExtractPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := pub.Verify(msg, sig); err != nil || !ok {
		t.Fatalf("key does not sign as %s: %v", pid, err)
	}
}
