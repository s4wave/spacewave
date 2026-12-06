package sobject

import (
	"crypto/rand"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

func TestRotateTransformKeyWithPQBundlesAndKeyring(t *testing.T) {
	// Owner signs with ML-DSA-65 + X-Wing bundle; a second participant is legacy Ed25519.
	ownerSigPriv, _, err := crypto.GenerateMLDSA65Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ownerKemPriv, ownerKemPub, err := crypto.GenerateXWingKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ownerBundle, err := peer.NewPeerKeyBundle(ownerSigPriv, ownerKemPub)
	if err != nil {
		t.Fatal(err)
	}
	ownerID, err := peer.IDFromBundle(ownerBundle)
	if err != nil {
		t.Fatal(err)
	}

	legacyPriv, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	legacyID, err := peer.IDFromPrivateKey(legacyPriv)
	if err != nil {
		t.Fatal(err)
	}

	// Register deduplicated bundles from the config chain into a MemoryKeyResolver.
	resolver := peer.NewMemoryKeyResolver()
	history := []*SOConfigChange{
		{
			ConfigSeqno: 1,
			KeyBundles:  []*peer.PeerKeyBundle{ownerBundle},
		},
	}
	if err := RegisterConfigChainBundles(resolver, history); err != nil {
		t.Fatalf("RegisterConfigChainBundles failed: %v", err)
	}

	participants := []*SOParticipantConfig{
		{PeerId: ownerID.String(), Role: SOParticipantRole_SOParticipantRole_OWNER},
		{PeerId: legacyID.String(), Role: SOParticipantRole_SOParticipantRole_READER},
	}

	// Rotate the transform key across mixed PQ + legacy participants.
	wantTransform, epoch, err := RotateTransformKeyWithResolver(ownerSigPriv, resolver, "so-pq-test", participants, 0, 1)
	if err != nil {
		t.Fatalf("RotateTransformKeyWithResolver failed: %v", err)
	}
	if len(epoch.GetGrants()) != 2 {
		t.Fatalf("grant count = %d, want 2", len(epoch.GetGrants()))
	}

	pqGrant := epoch.GetGrants()[0]
	legacyGrant := epoch.GetGrants()[1]

	// PQ grant must be X-Wing KEM-sealed and reject classical-only decryption.
	if !peer.IsSealedKem(pqGrant.GetInnerData()) {
		t.Fatal("expected PQ participant grant to be KEM-sealed")
	}
	if _, err := pqGrant.DecryptInnerData(ownerSigPriv, "so-pq-test"); err == nil {
		t.Fatal("expected KEM-sealed grant to fail without KEM private key")
	}

	// Decrypting via SOGrantKeyring.InnerWithKem succeeds and caches the result.
	keyring := NewSOGrantKeyring("so-pq-test")
	gotPQ, err := keyring.InnerWithKem(pqGrant, ownerSigPriv, ownerKemPriv)
	if err != nil {
		t.Fatalf("InnerWithKem failed: %v", err)
	}
	if !gotPQ.GetTransformConf().EqualVT(wantTransform) {
		t.Fatal("decrypted PQ grant transform config mismatch")
	}
	// Second read hits cache even with nil KEM private key (proving zero decapsulations).
	gotCached, err := keyring.InnerWithKem(pqGrant, nil, nil)
	if err != nil || !gotCached.GetTransformConf().EqualVT(wantTransform) {
		t.Fatalf("cached keyring read failed: err=%v", err)
	}

	// Legacy Ed25519 participant grant still decrypts with legacy DecryptInnerData.
	if peer.IsSealedKem(legacyGrant.GetInnerData()) {
		t.Fatal("expected legacy participant grant to use legacy Curve25519 wrapping")
	}
	gotLegacy, err := legacyGrant.DecryptInnerData(legacyPriv, "so-pq-test")
	if err != nil || !gotLegacy.GetTransformConf().EqualVT(wantTransform) {
		t.Fatalf("legacy grant decrypt failed: err=%v", err)
	}

	// NeedsPQKeyRotation triggers when a PQ-capable participant has no KEM grant
	// in the latest epoch, and clears once the rotated PQ epoch is present.
	history[0].Config = &SharedObjectConfig{Participants: participants}
	if !NeedsPQKeyRotation(history, nil) {
		t.Fatal("expected NeedsPQKeyRotation=true before PQ epoch exists")
	}
	if NeedsPQKeyRotation(history, []*SOKeyEpoch{epoch}) {
		t.Fatal("expected NeedsPQKeyRotation=false once PQ epoch grants the PQ participant")
	}
}
