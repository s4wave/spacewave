package rendezvous

import (
	"bytes"
	"testing"
	"time"

	"golang.org/x/crypto/chacha20poly1305"
)

// TestTokenAtDerivesDistinctTokens checks each epoch derives a distinct token
// while the same epoch derives the same token for the same key.
func TestTokenAtDerivesDistinctTokens(t *testing.T) {
	// Derive two discovery keys from distinct source keys.
	keyA, err := DeriveKey(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := DeriveKey(bytes.Repeat([]byte{2}, 32))
	if err != nil {
		t.Fatal(err)
	}

	// The same key and epoch give the same token.
	first, second := TokenAt(keyA, 10), TokenAt(keyA, 10)
	if first != second {
		t.Fatal("same key and epoch gave different tokens")
	}

	// Different keys, epochs, or both give different tokens.
	if TokenAt(keyA, 10) == TokenAt(keyB, 10) {
		t.Fatal("different keys gave the same token")
	}
	if TokenAt(keyA, 10) == TokenAt(keyA, 11) {
		t.Fatal("different epochs gave the same token")
	}
}

// TestEpochAtBucketsTime checks the epoch bucket math at the epoch boundary.
func TestEpochAtBucketsTime(t *testing.T) {
	// Each 5-minute window is one epoch.
	base := time.Unix(0, 0).UTC()
	if EpochAt(base) != 0 {
		t.Fatalf("epoch at unix 0 = %d, want 0", EpochAt(base))
	}
	if EpochAt(base.Add(EpochDur)) != 1 {
		t.Fatal("epoch did not advance at the window boundary")
	}
	if EpochAt(base.Add(EpochDur-time.Nanosecond)) != 0 {
		t.Fatal("epoch advanced before the window boundary")
	}
}

// TestSetMatchAcceptsNeighborEpochs checks a rebuilt table matches a token
// minted one epoch ahead and one behind, covering clock skew, and refuses a
// stranger's token.
func TestSetMatchAcceptsNeighborEpochs(t *testing.T) {
	// Derive the discovery key of one source.
	srcKey := bytes.Repeat([]byte{9}, 32)
	discoveryKey, err := DeriveKey(srcKey)
	if err != nil {
		t.Fatal(err)
	}

	// Rebuild the table at the current epoch with that source.
	now := time.Unix(int64(EpochDur/time.Second)*100, 0)
	s := NewSet()
	s.Rebuild(now, []Entry{{Scope: ScopeSpace, ID: "space-id", Key: srcKey}})

	// Tokens from the previous, current, and next epoch all match.
	epoch := EpochAt(now)
	for _, e := range []uint64{epoch - 1, epoch, epoch + 1} {
		entry, ok := s.Match(TokenAt(discoveryKey, e))
		if !ok {
			t.Fatalf("token of neighbor epoch %d did not match", e)
		}
		if entry.ID != "space-id" || entry.Scope != ScopeSpace {
			t.Fatalf("matched entry = %+v", entry)
		}
	}

	// A token two epochs ahead does not match.
	if _, ok := s.Match(TokenAt(discoveryKey, epoch+2)); ok {
		t.Fatal("token two epochs ahead matched")
	}

	// A stranger's token does not match.
	strangerKey, err := DeriveKey(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Match(TokenAt(strangerKey, epoch)); ok {
		t.Fatal("stranger token matched")
	}
}

// TestSetRebuildRotatesTokens checks a later rebuild drops retired tokens and
// keeps fresh ones.
func TestSetRebuildRotatesTokens(t *testing.T) {
	// Build the table at one epoch with a single source.
	srcKey := bytes.Repeat([]byte{5}, 32)
	discoveryKey, err := DeriveKey(srcKey)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(int64(EpochDur/time.Second)*10, 0)
	s := NewSet()
	s.Rebuild(now, []Entry{{Scope: ScopeAccount, ID: "account", Key: srcKey}})

	// Advance two epochs and rebuild: the old table's tokens retire.
	next := now.Add(2 * EpochDur)
	s.Rebuild(next, []Entry{{Scope: ScopeAccount, ID: "account", Key: srcKey}})
	old := TokenAt(discoveryKey, EpochAt(now)-1)
	if _, ok := s.Match(old); ok {
		t.Fatal("retired token still matched after rebuild")
	}
	if _, ok := s.Match(TokenAt(discoveryKey, EpochAt(next))); !ok {
		t.Fatal("fresh token did not match after rebuild")
	}
}

// TestSealHintRoundTrip checks a sealed peer ID hint opens under the same
// discovery key and refuses under another.
func TestSealHintRoundTrip(t *testing.T) {
	// Derive two discovery keys.
	keyA, err := DeriveKey(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	keyB, err := DeriveKey(bytes.Repeat([]byte{4}, 32))
	if err != nil {
		t.Fatal(err)
	}

	// Seal one peer ID with a random nonce.
	peerID := []byte("12D3KooWExamplePeerID")
	nonce := bytes.Repeat([]byte{0xAB}, 12)
	hint, err := SealHint(keyA, peerID, nonce)
	if err != nil {
		t.Fatal(err)
	}

	// The hint stays within the mDNS TXT budget.
	if len(hint) > 64 {
		t.Fatalf("hint length = %d, want <= 64", len(hint))
	}

	// Build the matching table and open the hint through its scope entry.
	s := NewSet()
	s.Rebuild(time.Now(), []Entry{{Scope: ScopeAccount, ID: "account", Key: bytes.Repeat([]byte{3}, 32)}})
	entry, ok := s.Match(TokenAt(keyA, EpochAt(time.Now())))
	if !ok {
		t.Fatal("token did not match")
	}
	opened, ok := s.OpenHint(entry, hint)
	if !ok || !bytes.Equal(opened, peerID) {
		t.Fatalf("hint opened = %q ok=%v", opened, ok)
	}

	// The same hint under another discovery key does not open.
	s2 := NewSet()
	s2.Rebuild(time.Now(), []Entry{{Scope: ScopeAccount, ID: "account", Key: bytes.Repeat([]byte{4}, 32)}})
	entry2, ok := s2.Match(TokenAt(keyB, EpochAt(time.Now())))
	if !ok {
		t.Fatal("second token did not match")
	}
	if _, ok := s2.OpenHint(entry2, hint); ok {
		t.Fatal("hint opened under the wrong discovery key")
	}
}

// TestDeriveKeyRejectsShortSource checks a too-short source key is refused.
func TestDeriveKeyRejectsShortSource(t *testing.T) {
	// A 4-byte source cannot carry enough entropy.
	if _, err := DeriveKey([]byte{1, 2, 3, 4}); err == nil {
		t.Fatal("short source key accepted")
	}
}

// TestOpenHintRejectsForeignAAD checks the hint's AEAD binding to the
// rendezvous token context, so a ciphertext from another protocol never
// opens as a peer ID hint.
func TestOpenHintRejectsForeignAAD(t *testing.T) {
	// Derive the discovery key that the table will hold.
	srcKey := bytes.Repeat([]byte{3}, 32)
	discoveryKey, err := DeriveKey(srcKey)
	if err != nil {
		t.Fatal(err)
	}

	// Rebuild the matching table and entry.
	s := NewSet()
	s.Rebuild(time.Now(), []Entry{{Scope: ScopeAccount, ID: "account", Key: srcKey}})
	entry, ok := s.Match(TokenAt(discoveryKey, EpochAt(time.Now())))
	if !ok {
		t.Fatal("token did not match")
	}

	// A hint sealed under a foreign context never opens as a peer ID.
	foreign, err := sealForeign(discoveryKey, []byte("12D3KooWExamplePeerID"), bytes.Repeat([]byte{0xCD}, 12))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.OpenHint(entry, foreign); ok {
		t.Fatal("foreign-context hint opened")
	}
}

// sealForeign seals peerID under a context other than the rendezvous one.
func sealForeign(key, peerID, nonce []byte) ([]byte, error) {
	c, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return c.Seal(nonce, nonce, peerID, nil), nil
}
