package provider_spacewave

import (
	"bytes"
	"context"
	"crypto/rand"
	"testing"

	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/scrub"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/session"
	session_lock "github.com/s4wave/spacewave/core/session/lock"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/envelope"
	"github.com/s4wave/spacewave/net/keypem"
)

// TestEnvelopeRewrap verifies that a session envelope built with entity
// keypair public keys can be unlocked by any single entity private key,
// and that re-wrapping with a new set of keys produces an envelope that
// includes the new key and excludes the removed key.
func TestEnvelopeRewrap(t *testing.T) {
	// Generate a session private key (the payload to protect).
	sessPriv, _, err := bifrost_crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sessPEM, err := keypem.MarshalPrivKeyPem(sessPriv)
	if err != nil {
		t.Fatal(err)
	}
	defer scrub.Scrub(sessPEM)

	// Generate entity keypairs.
	entPriv1, entPub1 := genEntityKey(t)
	entPriv2, entPub2 := genEntityKey(t)

	// Build initial envelope with both entity keys.
	env1 := buildTestEnvelope(t, sessPEM, []bifrost_crypto.PubKey{entPub1, entPub2})

	// Either entity key alone should unlock.
	assertUnlock(t, env1, entPriv1, sessPEM, "entity key 1")
	assertUnlock(t, env1, entPriv2, sessPEM, "entity key 2")

	// Add a third entity key and re-wrap.
	entPriv3, entPub3 := genEntityKey(t)
	env2 := buildTestEnvelope(t, sessPEM, []bifrost_crypto.PubKey{entPub1, entPub2, entPub3})

	// All three should unlock.
	assertUnlock(t, env2, entPriv1, sessPEM, "entity key 1 after add")
	assertUnlock(t, env2, entPriv2, sessPEM, "entity key 2 after add")
	assertUnlock(t, env2, entPriv3, sessPEM, "entity key 3 after add")

	// Remove entity key 1 and re-wrap with only keys 2 and 3.
	env3 := buildTestEnvelope(t, sessPEM, []bifrost_crypto.PubKey{entPub2, entPub3})

	// Key 1 should no longer unlock.
	assertNoUnlock(t, env3, entPriv1, "removed entity key 1")

	// Keys 2 and 3 should still unlock.
	assertUnlock(t, env3, entPriv2, sessPEM, "entity key 2 after remove")
	assertUnlock(t, env3, entPriv3, sessPEM, "entity key 3 after remove")
}

// genEntityKey generates an Ed25519 entity keypair for testing.
func genEntityKey(t *testing.T) (bifrost_crypto.PrivKey, bifrost_crypto.PubKey) {
	t.Helper()
	priv, pub, err := bifrost_crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv, pub
}

// buildTestEnvelope builds a Shamir envelope with threshold=0 (1-of-N).
func buildTestEnvelope(t *testing.T, payload []byte, pubKeys []bifrost_crypto.PubKey) *envelope.Envelope {
	t.Helper()
	grantConfigs := make([]*envelope.EnvelopeGrantConfig, len(pubKeys))
	for i := range pubKeys {
		grantConfigs[i] = &envelope.EnvelopeGrantConfig{
			ShareCount:     1,
			KeypairIndexes: []uint32{uint32(i)}, //nolint:gosec
		}
	}
	config := &envelope.EnvelopeConfig{
		Threshold:    0,
		GrantConfigs: grantConfigs,
	}
	env, err := envelope.BuildEnvelope(rand.Reader, envelopeContext, payload, pubKeys, config)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// assertUnlock verifies the envelope can be unlocked with the given
// private key and the recovered payload matches expected.
func assertUnlock(t *testing.T, env *envelope.Envelope, priv bifrost_crypto.PrivKey, expected []byte, label string) {
	t.Helper()
	got, result, err := envelope.UnlockEnvelope(envelopeContext, env, []bifrost_crypto.PrivKey{priv})
	if err != nil {
		t.Fatalf("[%s] unlock error: %v", label, err)
	}
	if !result.GetSuccess() {
		t.Fatalf("[%s] expected success, got shares_available=%d shares_needed=%d",
			label, result.GetSharesAvailable(), result.GetSharesNeeded())
	}
	if !bytes.Equal(got, expected) {
		t.Fatalf("[%s] payload mismatch", label)
	}
}

// assertNoUnlock verifies the envelope cannot be unlocked with the given private key.
func assertNoUnlock(t *testing.T, env *envelope.Envelope, priv bifrost_crypto.PrivKey, label string) {
	t.Helper()
	got, result, err := envelope.UnlockEnvelope(envelopeContext, env, []bifrost_crypto.PrivKey{priv})
	if err != nil {
		t.Fatalf("[%s] unexpected error: %v", label, err)
	}
	if got != nil || result.GetSuccess() {
		t.Fatalf("[%s] expected failure but envelope was unlocked", label)
	}
}

// readTestEnvelope reads the recovery envelope of Session "sess-1".
func readTestEnvelope(t *testing.T, store kvtx.Store) *envelope.Envelope {
	// Read the stored bytes.
	t.Helper()
	tx, err := store.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	data, _, err := tx.Get(t.Context(), session_lock.MakeKey("sess-1", session_lock.SuffixEnvelope))
	if err != nil {
		t.Fatal(err)
	}

	// Decode the envelope.
	env := &envelope.Envelope{}
	if err := env.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	return env
}

// TestRewrapSessionEnvelopeEveryTime checks that each change of the account's
// sign-in keys reseals a mounted Session for the new key, and that a canceled
// rewrap does not report success.
func TestRewrapSessionEnvelopeEveryTime(t *testing.T) {
	// Mount an unlocked Session.
	priv, pid := generateTestKeypair(t)
	acc := NewTestProviderAccount(t, "https://example.com")
	acc.sessions = keyed.NewKeyedRefCount[string, *sessionTracker](acc.buildSessionTracker)
	ref, tkr, _ := acc.sessions.AddKeyRef("sess-1")
	defer ref.Release()
	store := hashmap.NewHashmapKvtx(hashmap.NewHashmap[[]byte]())
	tkr.sessionProm.SetResult(&Session{
		lifecycleCtx: t.Context(),
		tkr:          tkr,
		objStore:     store,
		sessionPriv:  newSessionCredential(t.Context(), priv),
		sessionPid:   pid,
	}, nil)
	sessPEM, err := keypem.MarshalPrivKeyPem(priv)
	if err != nil {
		t.Fatal(err)
	}
	defer scrub.Scrub(sessPEM)

	// Replace the sign-in key and rewrap, often enough to meet a random skip.
	for range 20 {
		entity, entityID := generateTestKeypair(t)
		acc.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			acc.state.info = &api.AccountStateResponse{Keypairs: []*session.EntityKeypair{{PeerId: entityID.String()}}}
		})
		if err := acc.RewrapSessionEnvelope(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertUnlock(t, readTestEnvelope(t, store), entity, sessPEM, "new sign-in key")
	}

	// Lock the Session while it is resealed. The envelope must keep a usable
	// key, and later rewraps must leave it alone.
	entity, entityID := generateTestKeypair(t)
	acc.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		acc.state.info = &api.AccountStateResponse{Keypairs: []*session.EntityKeypair{{PeerId: entityID.String()}}}
	})
	if err := acc.RewrapSessionEnvelope(t.Context()); err != nil {
		t.Fatal(err)
	}
	sess, err := tkr.sessionProm.Await(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	locked := make(chan struct{})
	go func() {
		defer close(locked)
		sess.revokeCredential()
	}()
	for range 20 {
		if err := acc.RewrapSessionEnvelope(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	<-locked
	if err := acc.RewrapSessionEnvelope(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertUnlock(t, readTestEnvelope(t, store), entity, sessPEM, "sign-in key after a lock")

	// Refuse to report a canceled rewrap as done.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := acc.RewrapSessionEnvelope(ctx); err == nil {
		t.Fatal("canceled rewrap reported success")
	}
}
