package peer

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/net/crypto"
)

// TestDecryptWithEd25519ShortCiphertext tests that truncated ciphertexts are rejected.
func TestDecryptWithEd25519ShortCiphertext(t *testing.T) {
	_, privKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err.Error())
	}
	for _, n := range []int{0, 4, 34, 35, 36, 51} {
		_, err := DecryptWithEd25519(privKey, "short-test", make([]byte, n))
		if !errors.Is(err, ErrShortMessage) {
			t.Fatalf("len %d: expected ErrShortMessage, got %v", n, err)
		}
	}
}

// TestDecryptStoredGoScriptV055 opens ciphertexts that the 6c16305ba771
// release encrypted in a GoScript v0.5.5 browser build with a grant context.
// The stored path must open them and live decryption must refuse them.
func TestDecryptStoredGoScriptV055(t *testing.T) {
	data, err := os.ReadFile("testdata/goscript-v055-encrypt.txt")
	if err != nil {
		t.Fatal(err)
	}
	var priv crypto.PrivKey
	var context string
	var grants int
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		switch name, rest, _ := strings.Cut(line, " "); name {
		case "priv":
			raw, err := hex.DecodeString(rest)
			if err != nil {
				t.Fatal(err)
			}
			if priv, err = crypto.UnmarshalEd25519PrivateKey(raw); err != nil {
				t.Fatal(err)
			}
		case "grantctx":
			context = rest
		case "grant":
			lenStr, ctHex, _ := strings.Cut(rest, " ")
			n, err := strconv.Atoi(lenStr)
			if err != nil {
				t.Fatal(err)
			}
			ct, err := hex.DecodeString(ctHex)
			if err != nil {
				t.Fatal(err)
			}
			want := make([]byte, n)
			for i := range want {
				want[i] = byte(i)*7 + 3
			}
			if _, err := DecryptWithPrivKey(priv, context, ct); err == nil {
				t.Errorf("live decrypt opened a %d-byte legacy ciphertext", n)
			}
			got, err := DecryptStoredWithPrivKey(priv, context, ct)
			if err != nil {
				t.Errorf("stored decrypt of %d bytes: %v", n, err)
			} else if !bytes.Equal(got, want) {
				t.Errorf("stored decrypt of %d bytes returned the wrong plaintext", n)
			}
			if _, legacy, err := OpenStoredWithPrivKey(priv, context, ct); err != nil || !legacy {
				t.Errorf("open stored %d bytes: legacy=%v, err=%v", n, legacy, err)
			}
			if _, err := DecryptStoredWithPrivKey(priv, context+" other", ct); err == nil {
				t.Errorf("stored decrypt of %d bytes opened under another context", n)
			}
			grants++
		}
	}
	if grants != 3 {
		t.Fatalf("read %d vectors, want 3", grants)
	}

	// Ciphertexts from a correct build still open through the stored path.
	ct, err := EncryptToPubKey(priv.GetPublic(), context, []byte("current"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecryptStoredWithPrivKey(priv, context, ct); err != nil || string(got) != "current" {
		t.Fatalf("stored decrypt of a current ciphertext: %q, %v", got, err)
	}
	if got, legacy, err := OpenStoredWithPrivKey(priv, context, ct); err != nil || legacy || string(got) != "current" {
		t.Fatalf("open stored current ciphertext: %q, legacy=%v, %v", got, legacy, err)
	}
}
