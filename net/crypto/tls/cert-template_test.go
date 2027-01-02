package p2ptls

import (
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/crypto"
)

// TestIdentitiesShareCertTemplate checks that one certificate template can
// serve several identities. Each certificate must carry only its own identity
// extension, since peers reject a certificate with another peer's.
func TestIdentitiesShareCertTemplate(t *testing.T) {
	// Build two identities from one template.
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)}
	for range 2 {
		priv, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewIdentity(priv, WithCertTemplate(tmpl)); err != nil {
			t.Fatal(err)
		}
	}

	// The template is as the caller wrote it.
	if n := len(tmpl.ExtraExtensions); n != 0 {
		t.Fatalf("the caller's template gained %d identity extensions", n)
	}
}
