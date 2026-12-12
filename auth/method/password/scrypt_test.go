package auth_method_password

import (
	"context"
	"encoding/hex"
	"testing"

	"golang.org/x/crypto/scrypt"
	"gotest.tools/v3/assert"
)

// pinnedAlicePublicKey is the hex Ed25519 public key golang.org/x/crypto/scrypt
// derives for alice and hunter2 at the test cost.
const pinnedAlicePublicKey = "0dcd1e6bce5acdebfeefdf0a8b39e599f793cb9e23eec996ef898de9ea8c7bfb"

// scryptVector is a known scrypt answer.
type scryptVector struct {
	// password and salt are the scrypt inputs.
	password, salt string
	// n, r, p and keyLen are the scrypt settings.
	n, r, p, keyLen int
	// key is the hex of the derived key.
	key string
}

// scryptVectors are the RFC 7914 section 12 answers that derive quickly.
var scryptVectors = []scryptVector{
	{
		password: "", salt: "", n: 16, r: 1, p: 1, keyLen: 64,
		key: "77d6576238657b203b19ca42c18a0497f16b4844e3074ae8dfdffa3fede21442" +
			"fcd0069ded0948f8326a753a0fc81f17e8d3e0fb2e0d3628cf35e20c38d18906",
	},
	{
		password: "password", salt: "NaCl", n: 1024, r: 8, p: 16, keyLen: 64,
		key: "fdbabe1c9d3472007856e7190d01e9fe7c6ad7cbc8237830e77376634b373162" +
			"2eaf30d92e22a3886ff109279d9830dac727afb94a83ee6d8360cbdfa2cc0640",
	},
	{
		password: "pleaseletmein", salt: "SodiumChloride", n: 16384, r: 8, p: 1, keyLen: 64,
		key: "7023bdcb3afd7348461c06cd81fd38ebfda8fbba904f8e3ea9b543f6545da1f2" +
			"d5432955613f0fcf62d49705242a9af9e61e85dc0d651e40dfcf017b45575887",
	},
}

// TestScryptKeyKnownAnswers checks scryptKey against the RFC 7914 vectors,
// under a context that can be canceled and under one that cannot. It runs
// unchanged against the browser derivation when GoScript compiles the
// package.
func TestScryptKeyKnownAnswers(t *testing.T) {
	// Each vector derives its RFC answer under a context that can be canceled.
	cancelable, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, vec := range scryptVectors {
		got, err := scryptKey(cancelable, []byte(vec.password), []byte(vec.salt), vec.n, vec.r, vec.p, vec.keyLen)
		assert.NilError(t, err)
		assert.Equal(t, hex.EncodeToString(got), vec.key)
	}

	// The path of a context that cannot be canceled derives the same answer.
	vec := scryptVectors[0]
	got, err := scryptKey(context.Background(), []byte(vec.password), []byte(vec.salt), vec.n, vec.r, vec.p, vec.keyLen)
	assert.NilError(t, err)
	assert.Equal(t, hex.EncodeToString(got), vec.key)
}

// TestScryptKeyMatchesXCrypto checks scryptKey byte for byte against
// golang.org/x/crypto/scrypt over the shapes of a password login: a 32 byte
// password key, a 32 byte salt and a 32 byte seed at several costs.
func TestScryptKeyMatchesXCrypto(t *testing.T) {
	// Build inputs with every byte value distinct enough to catch a swap.
	password, salt := make([]byte, 32), make([]byte, saltLen)
	for i := range password {
		password[i] = byte(7*i + 1)
	}
	for i := range salt {
		salt[i] = byte(13*i + 5)
	}

	// Compare both derivations at each cost.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, cost := range []struct{ n, r, p int }{
		{n: 2, r: 1, p: 1},
		{n: 1 << 10, r: 8, p: 1},
		{n: 1 << 12, r: 3, p: 2},
		{n: 1 << 12, r: int(DefaultScryptR), p: int(DefaultScryptP)},
	} {
		want, err := scrypt.Key(password, salt, cost.n, cost.r, cost.p, 32)
		assert.NilError(t, err)
		got, err := scryptKey(ctx, password, salt, cost.n, cost.r, cost.p, 32)
		assert.NilError(t, err)
		assert.DeepEqual(t, got, want)
	}
}

// TestScryptKeyRejectsParameters checks that scryptKey refuses the settings
// golang.org/x/crypto/scrypt refuses.
func TestScryptKeyRejectsParameters(t *testing.T) {
	// N must be a power of two above one.
	for _, n := range []int{0, 1, 3, 1000} {
		_, err := scryptKey(context.Background(), []byte("p"), []byte("s"), n, 8, 1, 32)
		assert.ErrorContains(t, err, "scrypt: N must be > 1 and a power of 2")
	}

	// r and p must be positive.
	_, err := scryptKey(context.Background(), []byte("p"), []byte("s"), 16, 0, 1, 32)
	assert.ErrorContains(t, err, "scrypt: parameters must be > 0")
}

// TestScryptKeyCanceledBeforeStart checks that a canceled context derives
// nothing.
func TestScryptKeyCanceledBeforeStart(t *testing.T) {
	// Cancel before asking for a key at the default one gibibyte cost.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// The call returns the context's error without deriving.
	key, err := scryptKey(ctx, []byte("p"), []byte("s"), 1<<DefaultScryptN, int(DefaultScryptR), int(DefaultScryptP), 32)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Assert(t, key == nil)
}

// TestDeriveKeyCanceled checks that a canceled login derivation reports the
// context's own error, which callers match with errors.Is.
func TestDeriveKeyCanceled(t *testing.T) {
	// Cancel before deriving the login key and its legacy counterpart.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Both derivations stop with the bare context error.
	_, _, err := BuildParametersWithUsernamePasswordContext(ctx, "alice", []byte("hunter2"))
	assert.Assert(t, err == context.Canceled)
	_, _, err = LegacyKeyWithUsernamePasswordContext(ctx, "alice", make([]byte, 100))
	assert.Assert(t, err == context.Canceled)
}

// TestDeriveKeyPinned pins the key a username and password derive, so the
// native and the browser derivation are held to the same bytes.
func TestDeriveKeyPinned(t *testing.T) {
	// Derive the key at the test cost under a cancelable context.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, priv, err := buildParametersWithUsernamePassword(ctx, "alice", []byte("hunter2"), testScryptN, DefaultScryptR, DefaultScryptP)
	assert.NilError(t, err)

	// The public key is the one recorded from golang.org/x/crypto/scrypt.
	raw, err := priv.GetPublic().Raw()
	assert.NilError(t, err)
	assert.Equal(t, hex.EncodeToString(raw), pinnedAlicePublicKey)
}

// TestLowerScryptCostForTest checks that a lowered cost reaches the username
// and password derivations, that they then derive the key of that cost, and
// that the lowering ends with the test that asked for it.
func TestLowerScryptCostForTest(t *testing.T) {
	// The derivations use the production cost until a test lowers it.
	assert.Equal(t, scryptCostN(), uint32(DefaultScryptN))
	t.Run("lowered", func(t *testing.T) {
		// Lower the cost and derive a key through the exported path.
		const lowered uint32 = 10
		LowerScryptCostForTest(t, lowered)
		params, priv, err := BuildParametersWithUsernamePasswordContext(t.Context(), "alice", []byte("hunter2"))
		assert.NilError(t, err)
		assert.Equal(t, params.GetScryptN(), lowered)

		// The key is the one that cost derives when named explicitly.
		_, want, err := buildParametersWithUsernamePassword(t.Context(), "alice", []byte("hunter2"), lowered, DefaultScryptR, DefaultScryptP)
		assert.NilError(t, err)
		assert.Assert(t, priv.Equals(want))
	})

	// The production cost is back once that test ended.
	assert.Equal(t, scryptCostN(), uint32(DefaultScryptN))
}
