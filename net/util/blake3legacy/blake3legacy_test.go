package blake3legacy

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/zeebo/blake3"
)

// fill returns n bytes where byte i is i*mul+add.
func fill(n int, mul, add byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)*mul + add
	}
	return b
}

// TestGoScriptV055Vectors checks outputs measured from zeebo/blake3 v0.2.4
// compiled by GoScript v0.5.5 and run in Bun. The derive-key material was
// written in two parts, as EncryptToEd25519 writes its seed material.
func TestGoScriptV055Vectors(t *testing.T) {
	for _, tc := range []struct {
		n      int
		sum    string
		derive string
	}{
		{0, "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262", "94f45251bbb27e4cb8a340c51e46cf90977244a2ffd30dcb139e62e204fe48bb"},
		{64, "5be24e499b8524251b3c29a2bf64c6311f06d1ed45b6dbd0fc7969ca1d40a8a1", "1e487f9409c81ddf7d1f487d9d7d0a23577d86c8e1483b4a23781406d41becbc"},
		{65, "1a4e0ba0b3c8ca633bf198a71f7bbcbd8a08f1c834edba4d0ee020f7049175e4", "62f5b4318bd0537cf6afc643060b5581694a5727b4b8aaadca08bec9623b49ce"},
		{128, "7c386714f4222b98647a9175a26bb3b5d97d14a91e22121bd14fe9689152d9c3", "fdb6e75669e06871ecde3fb78e000f21023aa218d0820255a67d11c934e23f1d"},
		{129, "aeacd04fcddcb6547b10bbe7f66a32d008753465c16bdad95dd765fb71124a9e", "8c4598eee47b316472fe6a2a77d783cea26c6017f30dc1c83ef958397afc84f6"},
		{500, "c6ee8d8b11e792bd92e426b25cb1112ae1abedf4c9a2aed6f2cea09667c08284", "5962d79817831ff35f8d2828b02d836d3604f4a0f861c7a8fda22e0f8c55b2f5"},
		{1024, "ae91ee05fad118dd182749128d7d70c1d1dd223c3f81a14a879579756809299f", "3ba3b7c9cbff19e1610b3cc85d5aa8ca0b6d8c22ff6c2310c4932127caf2cb61"},
	} {
		in := fill(tc.n, 7, 3)
		sum, ok := Sum256(in)
		if !ok || hex.EncodeToString(sum[:]) != tc.sum {
			t.Errorf("Sum256(%d) = %x, %v", tc.n, sum, ok)
		}
		var key [32]byte
		if !DeriveKey("ctx", in, key[:]) || hex.EncodeToString(key[:]) != tc.derive {
			t.Errorf("DeriveKey(ctx, %d) = %x", tc.n, key)
		}
	}

	// Long contexts and short outputs, as the password KDF uses them.
	var salt [16]byte
	DeriveKey("aperture/auth 2026-03-16 password-kdf salt v2", fill(100, 5, 'a'), salt[:])
	if got := hex.EncodeToString(salt[:]); got != "400e242932f60ec33a3aeca1436dab03" {
		t.Errorf("salt = %s", got)
	}
	var pass [32]byte
	DeriveKey("aperture/auth 2026-03-16 password-kdf passphrase v2", fill(100, 3, 'A'), pass[:])
	if got := hex.EncodeToString(pass[:]); got != "d8714c2e0ae4b842039c3a705fad9866d6f045dfdebf86dee57f04c6b95b562a" {
		t.Errorf("passphrase key = %s", got)
	}
	sum, _ := Sum256([]byte(strings.Repeat("ctx", 30)))
	if got := hex.EncodeToString(sum[:]); got != "d9b1773d6d93e58e6ada3f012cf0c58e2385ec799c635fac501c043fa6063d00" {
		t.Errorf("Sum256(90-byte context) = %s", got)
	}
}

// TestShortInputsMatchBLAKE3 checks that inputs the legacy builds hashed
// correctly, and only those, match BLAKE3, and that over-long inputs are
// refused.
func TestShortInputsMatchBLAKE3(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65, 1024} {
		in := fill(n, 11, 5)
		sum, _ := Sum256(in)
		want := blake3.Sum256(in)
		if (sum == want) == Diverges(n) {
			t.Errorf("Sum256(%d) matches BLAKE3: %v, Diverges: %v", n, sum == want, Diverges(n))
		}
	}
	if _, ok := Sum256(make([]byte, MaxInput+1)); ok {
		t.Error("Sum256 accepted an input over MaxInput")
	}
	if DeriveKey("ctx", nil, make([]byte, 33)) {
		t.Error("DeriveKey accepted an output over 32 bytes")
	}
}
