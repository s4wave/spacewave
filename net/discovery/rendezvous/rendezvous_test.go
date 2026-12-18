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
	// Derive the token subkeys of two distinct source keys.
	keyA := mustKeys(t, bytes.Repeat([]byte{1}, 32)).Token
	keyB := mustKeys(t, bytes.Repeat([]byte{2}, 32)).Token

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
	// Derive the token subkey of one source.
	srcKey := bytes.Repeat([]byte{9}, 32)
	discoveryKey := mustKeys(t, srcKey).Token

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
	strangerKey := mustKeys(t, bytes.Repeat([]byte{7}, 32)).Token
	if _, ok := s.Match(TokenAt(strangerKey, epoch)); ok {
		t.Fatal("stranger token matched")
	}
}

// TestSetRebuildRotatesTokens checks a later rebuild drops retired tokens and
// keeps fresh ones.
func TestSetRebuildRotatesTokens(t *testing.T) {
	// Build the table at one epoch with a single source.
	srcKey := bytes.Repeat([]byte{5}, 32)
	discoveryKey := mustKeys(t, srcKey).Token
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

// TestSealHintRoundTrip checks a sealed hint opens under the same scope and
// token and refuses under another scope's keys.
func TestSealHintRoundTrip(t *testing.T) {
	// Derive two sources' subkeys.
	keysA := mustKeys(t, bytes.Repeat([]byte{3}, 32))
	keysB := mustKeys(t, bytes.Repeat([]byte{4}, 32))

	// Seal one peer ID beside the current token with a random nonce.
	peerID := []byte("12D3KooWExamplePeerID")
	tokenA := TokenAt(keysA.Token, EpochAt(time.Now()))
	hint, err := SealHint(keysA.Hint, tokenA, peerID, bytes.Repeat([]byte{0xAB}, 12))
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
	entry, ok := s.Match(tokenA)
	if !ok {
		t.Fatal("token did not match")
	}
	opened, ok := s.OpenHint(entry, tokenA, hint)
	if !ok || !bytes.Equal(opened, peerID) {
		t.Fatalf("hint opened = %q ok=%v", opened, ok)
	}

	// The same hint beside the other scope's token does not open.
	s2 := NewSet()
	s2.Rebuild(time.Now(), []Entry{{Scope: ScopeAccount, ID: "account", Key: bytes.Repeat([]byte{4}, 32)}})
	tokenB := TokenAt(keysB.Token, EpochAt(time.Now()))
	entry2, ok := s2.Match(tokenB)
	if !ok {
		t.Fatal("second token did not match")
	}
	if _, ok := s2.OpenHint(entry2, tokenB, hint); ok {
		t.Fatal("hint opened under the wrong scope's keys")
	}
}

// TestHintBindsItsToken checks a captured hint replayed beside another live
// token of the same scope, such as the next epoch's, is refused.
func TestHintBindsItsToken(t *testing.T) {
	// Advertise one beacon from a table holding one scope.
	srcKey := bytes.Repeat([]byte{6}, 32)
	now := time.Unix(int64(EpochDur/time.Second)*50, 0)
	s := NewSet()
	s.Rebuild(now, []Entry{{Scope: ScopeSpace, ID: "space", Key: srcKey}})
	beacons := s.Advertise([]byte("payload"), now)
	if len(beacons) != 1 {
		t.Fatalf("advertised %d beacons, want 1", len(beacons))
	}
	beacon := beacons[0]

	// The beacon opens beside its own token.
	entry, ok := s.Match(beacon.Token)
	if !ok {
		t.Fatal("advertised token did not match")
	}
	if opened, ok := s.OpenHint(entry, beacon.Token, beacon.Hint); !ok || string(opened) != "payload" {
		t.Fatalf("advertised hint opened = %q ok=%v", opened, ok)
	}

	// Beside the next epoch's token, which the table also accepts, it does
	// not.
	next := TokenAt(mustKeys(t, srcKey).Token, EpochAt(now)+1)
	if _, ok := s.Match(next); !ok {
		t.Fatal("next epoch token did not match")
	}
	if _, ok := s.OpenHint(entry, next, beacon.Hint); ok {
		t.Fatal("hint opened beside another epoch's token")
	}
}

// TestDeriveKeysSeparatesSubkeys checks the token and hint subkeys differ,
// so a hint sealed under the token subkey never opens.
func TestDeriveKeysSeparatesSubkeys(t *testing.T) {
	// Derive one source's subkeys.
	keys := mustKeys(t, bytes.Repeat([]byte{8}, 32))
	if bytes.Equal(keys.Token, keys.Hint) {
		t.Fatal("token and hint subkeys are equal")
	}

	// A hint sealed under the token subkey does not open as a hint.
	token := TokenAt(keys.Token, 1)
	hint, err := SealHint(keys.Token, token, []byte("payload"), bytes.Repeat([]byte{1}, 12))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := OpenHint(keys.Hint, token, hint); ok {
		t.Fatal("hint sealed under the token subkey opened")
	}
}

// TestDeriveKeyRejectsShortSource checks a too-short source key is refused.
func TestDeriveKeyRejectsShortSource(t *testing.T) {
	// A 4-byte source cannot carry enough entropy.
	if _, err := DeriveKeys([]byte{1, 2, 3, 4}); err == nil {
		t.Fatal("short source key accepted")
	}
}

// TestOpenHintRejectsForeignAAD checks the hint's AEAD binding to the
// rendezvous token context, so a ciphertext from another protocol never
// opens as a hint.
func TestOpenHintRejectsForeignAAD(t *testing.T) {
	// Derive the subkeys that the table will hold.
	srcKey := bytes.Repeat([]byte{3}, 32)
	keys := mustKeys(t, srcKey)

	// Rebuild the matching table and entry.
	s := NewSet()
	s.Rebuild(time.Now(), []Entry{{Scope: ScopeAccount, ID: "account", Key: srcKey}})
	token := TokenAt(keys.Token, EpochAt(time.Now()))
	entry, ok := s.Match(token)
	if !ok {
		t.Fatal("token did not match")
	}

	// A hint sealed under a foreign context never opens.
	foreign, err := sealForeign(keys.Hint, []byte("12D3KooWExamplePeerID"), bytes.Repeat([]byte{0xCD}, 12))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.OpenHint(entry, token, foreign); ok {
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

// mustKeys derives a source key's subkeys or fails the test.
func mustKeys(t *testing.T, src []byte) Keys {
	t.Helper()
	keys, err := DeriveKeys(src)
	if err != nil {
		t.Fatal(err)
	}
	return keys
}
