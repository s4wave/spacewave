package envelope

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// TestBuildRejectsUnrecoverableShares checks that no envelope is built whose
// recipients together could not unlock it.
func TestBuildRejectsUnrecoverableShares(t *testing.T) {
	// Describe grants that hand out too few shares.
	tests := map[string]*EnvelopeConfig{
		"total above the granted shares": {
			Threshold:    2,
			TotalShares:  5,
			GrantConfigs: []*EnvelopeGrantConfig{{ShareCount: 2, KeypairIndexes: []uint32{0}}},
		},
		"share count wraps to zero": {
			GrantConfigs: []*EnvelopeGrantConfig{
				{ShareCount: 1 << 31, KeypairIndexes: []uint32{0}},
				{ShareCount: 1 << 31, KeypairIndexes: []uint32{0}},
			},
		},
	}

	// Both ways to build an envelope refuse them.
	_, pub := genKey(t)
	_, bundle := genBundle(t)
	for name, config := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := BuildEnvelope(rand.Reader, "ctx", []byte("data"), []crypto.PubKey{pub}, config); !errors.Is(err, ErrInvalidThreshold) {
				t.Errorf("BuildEnvelope: %v, want ErrInvalidThreshold", err)
			}
			if _, err := BuildEnvelopeWithBundles(rand.Reader, "ctx", []byte("data"), []*peer.PeerKeyBundle{bundle}, config); !errors.Is(err, ErrInvalidThreshold) {
				t.Errorf("BuildEnvelopeWithBundles: %v, want ErrInvalidThreshold", err)
			}
		})
	}
}

// TestUnlockRejectsImpossibleThreshold checks that a threshold whose share
// count overflows is an invalid envelope.
func TestUnlockRejectsImpossibleThreshold(t *testing.T) {
	// Build a valid envelope and corrupt its threshold.
	priv, pub := genKey(t)
	env, err := BuildEnvelope(rand.Reader, "ctx", []byte("data"), []crypto.PubKey{pub}, &EnvelopeConfig{
		GrantConfigs: []*EnvelopeGrantConfig{{KeypairIndexes: []uint32{0}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Threshold = math.MaxUint32

	// Unlock it.
	if _, _, err := UnlockEnvelope("ctx", env, []crypto.PrivKey{priv}); !errors.Is(err, ErrInvalidThreshold) {
		t.Fatalf("UnlockEnvelope: %v, want ErrInvalidThreshold", err)
	}
}

// TestUnlockWithKemOpensGoScriptV055Envelopes checks that a caller which also
// holds KEM keys can still unlock the envelopes of GoScript v0.5.5 builds.
func TestUnlockWithKemOpensGoScriptV055Envelopes(t *testing.T) {
	// Read the key and the envelope with the 25-byte context.
	data, err := os.ReadFile("testdata/goscript-v055-envelopes.txt")
	if err != nil {
		t.Fatal(err)
	}
	fields := make(map[string][]byte)
	for line := range strings.Lines(string(data)) {
		name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		if rest, ok := strings.CutPrefix(value, "25 "); ok {
			value = rest
		}
		raw, err := hex.DecodeString(value)
		if err == nil && fields[name] == nil {
			fields[name] = raw
		}
	}
	priv, err := crypto.UnmarshalEd25519PrivateKey(fields["priv"])
	if err != nil {
		t.Fatal(err)
	}
	env := &Envelope{}
	if err := env.UnmarshalVT(fields["env"]); err != nil {
		t.Fatal(err)
	}

	// Unlock it with the signing key beside an unrelated KEM key.
	kemPriv, _ := genBundle(t)
	_, result, err := UnlockEnvelopeWithKem("local session envelope v1", env, []crypto.PrivKey{priv}, []crypto.KemPrivKey{kemPriv})
	if err != nil {
		t.Fatal(err)
	}
	if !result.GetSuccess() || !result.GetLegacy() {
		t.Fatalf("success %v, legacy %v, want both", result.GetSuccess(), result.GetLegacy())
	}
}

// TestUnlockUsesSharesAboveThreshold checks that holding more shares than
// needed unlocks the envelope.
func TestUnlockUsesSharesAboveThreshold(t *testing.T) {
	// Seal five shares, of which two are needed.
	payload := []byte("data")
	kemPriv, bundle := genBundle(t)
	env, err := BuildEnvelopeWithBundles(rand.Reader, "ctx", payload, []*peer.PeerKeyBundle{bundle}, &EnvelopeConfig{
		Threshold:    1,
		GrantConfigs: []*EnvelopeGrantConfig{{ShareCount: 5, KeypairIndexes: []uint32{0}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Unlock with all five.
	got, result, err := UnlockEnvelopeWithKem("ctx", env, nil, []crypto.KemPrivKey{kemPriv})
	if err != nil || result.GetSharesAvailable() != 5 || !bytes.Equal(got, payload) {
		t.Fatalf("unlock with five shares: %d available, err %v", result.GetSharesAvailable(), err)
	}
}

// genBundle generates a post-quantum recipient's KEM key and bundle.
func genBundle(tb testing.TB) (crypto.KemPrivKey, *peer.PeerKeyBundle) {
	tb.Helper()
	_, kemPriv, bundle, _, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	return kemPriv, bundle
}

// BenchmarkUnlockMatchKeys measures an unlock whose n keys match none of an
// envelope's n recipients, which isolates the key matching.
func BenchmarkUnlockMatchKeys(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			// Generate the recipients and as many unrelated keys.
			pubs := make([]crypto.PubKey, n)
			privs := make([]crypto.PrivKey, n)
			for i := range n {
				var err error
				if _, pubs[i], err = crypto.GenerateEd25519Key(rand.Reader); err != nil {
					b.Fatal(err)
				}
				if privs[i], _, err = crypto.GenerateEd25519Key(rand.Reader); err != nil {
					b.Fatal(err)
				}
			}
			env, err := BuildEnvelope(rand.Reader, "ctx", []byte("data"), pubs, &EnvelopeConfig{
				GrantConfigs: []*EnvelopeGrantConfig{{KeypairIndexes: []uint32{0}}},
			})
			if err != nil {
				b.Fatal(err)
			}

			// Try every key.
			for b.Loop() {
				if _, _, err := UnlockEnvelope("ctx", env, privs); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
