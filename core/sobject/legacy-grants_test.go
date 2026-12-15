package sobject

import (
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
	logrus_test "github.com/sirupsen/logrus/hooks/test"
)

// newLegacyGrantState returns a state of two peers whose epoch 0 grant to the
// second peer is sealed as a GoScript v0.5.5 browser build sealed it, and the
// key both grants hold.
func newLegacyGrantState(t *testing.T) (*SOState, []crypto.PrivKey, *SOGrantInner) {
	// Start from a state whose grants are current.
	t.Helper()
	peers := createMockPeers(t, 2)
	privs := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)

	// Reissue the second peer's grant of the owner's key with the legacy seal.
	epoch := state.CurrentKeyEpoch()
	inner, err := epoch.FindGrant(peers[0].GetPeerID().String()).DecryptInnerData(privs[0], mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	reader := peers[1].GetPeerID().String()
	for i, grant := range epoch.GetGrants() {
		if grant.GetPeerId() == reader {
			epoch.Grants[i] = legacyGrant(t, privs[0], privs[1].GetPublic(), mockSharedObjectID, inner)
		}
	}
	if err := epoch.FindGrant(reader).ValidateSignature(mockSharedObjectID, state.GetConfig()); err != nil {
		t.Fatal(err)
	}
	return state, privs, inner
}

// TestLegacyGrantDetected checks that a grant only the blake3legacy fallback
// opens still opens, is reported legacy on every read path, and that a
// current grant is not.
func TestLegacyGrantDetected(t *testing.T) {
	// Build a state with one legacy grant and one current grant.
	state, privs, want := newLegacyGrantState(t)
	epoch := state.CurrentKeyEpoch()
	ownerID, readerID := mustPeerID(t, privs[0]).String(), mustPeerID(t, privs[1]).String()

	// The legacy grant opens to the owner's key and reports legacy.
	got, legacy, err := epoch.FindGrant(readerID).OpenInnerData(privs[1], nil, mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !legacy || !got.EqualVT(want) {
		t.Fatalf("legacy grant: legacy=%v, same key=%v", legacy, got.EqualVT(want))
	}
	if _, err := epoch.FindGrant(readerID).DecryptInnerData(privs[1], mockSharedObjectID); err != nil {
		t.Fatalf("legacy grant no longer decrypts: %v", err)
	}
	if _, _, err := epoch.FindGrant(readerID).OpenInnerData(privs[1], nil, mockSharedObjectID+"-other"); err == nil {
		t.Fatal("legacy grant opened for another shared object")
	}

	// The current grant reports no legacy.
	if _, legacy, err := epoch.FindGrant(ownerID).OpenInnerData(privs[0], nil, mockSharedObjectID); err != nil || legacy {
		t.Fatalf("current grant: legacy=%v, err=%v", legacy, err)
	}

	// The keyring reports legacy on a cache hit too, and raises one report.
	keyring := NewSOGrantKeyring(mockSharedObjectID)
	for range 2 {
		if _, legacy, err := keyring.OpenWithKem(epoch.FindGrant(readerID), privs[1], nil); err != nil || !legacy {
			t.Fatalf("keyring: legacy=%v, err=%v", legacy, err)
		}
	}
	if !keyring.TakeLegacyReport() || keyring.TakeLegacyReport() {
		t.Fatal("keyring did not raise exactly one legacy report")
	}

	// A keyring that opens only current grants raises no report.
	current := NewSOGrantKeyring(mockSharedObjectID)
	if _, legacy, err := current.OpenWithKem(epoch.FindGrant(ownerID), privs[0], nil); err != nil || legacy {
		t.Fatalf("keyring current grant: legacy=%v, err=%v", legacy, err)
	}
	if current.TakeLegacyReport() {
		t.Fatal("keyring reported a current grant")
	}

	// CheckLocalGrants reports each peer's own grant.
	readerChecks := CheckLocalGrants(nil, mockSharedObjectID, state, privs[1], readerID)
	if len(readerChecks) != 1 || !readerChecks[0].Held || !readerChecks[0].Legacy || readerChecks[0].Err != nil {
		t.Fatalf("reader checks: %+v", readerChecks)
	}
	ownerChecks := CheckLocalGrants(NewSOGrantKeyring(mockSharedObjectID), mockSharedObjectID, state, privs[0], ownerID)
	if len(ownerChecks) != 1 || !ownerChecks[0].Held || ownerChecks[0].Legacy || ownerChecks[0].Err != nil {
		t.Fatalf("owner checks: %+v", ownerChecks)
	}
}

// TestLegacyGrantWarnsOnce checks that a participant reading through a legacy
// grant logs one warning naming the shared object, however often it reads.
func TestLegacyGrantWarnsOnce(t *testing.T) {
	// Read the state twice as the legacy reader with a captured log.
	state, privs, _ := newLegacyGrantState(t)
	logger, hook := logrus_test.NewNullLogger()
	le := logrus.NewEntry(logger)
	keyring := NewSOGrantKeyring(mockSharedObjectID)
	readerID := mustPeerID(t, privs[1])
	for range 2 {
		handle := NewSOStateParticipantHandle(le, testStepFactorySet(), mockSharedObjectID, state.CloneVT(), privs[1], readerID).
			WithGrantKeyring(keyring)
		if _, err := handle.GetTransformer(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	// Exactly one warning names the shared object.
	var warnings int
	for _, entry := range hook.AllEntries() {
		if entry.Level == logrus.WarnLevel && entry.Data["sobject-id"] == mockSharedObjectID {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("logged %d legacy warnings, want 1", warnings)
	}
}

// mustPeerID returns the peer ID of priv.
func mustPeerID(t testing.TB, priv crypto.PrivKey) peer.ID {
	// Derive the peer ID from the key.
	t.Helper()
	id, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
