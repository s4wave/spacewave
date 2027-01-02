package udp

import (
	"net"
	"testing"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// testAddr returns a loopback address that is free.
func testAddr(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	return pc.LocalAddr().String()
}

// requireFree requires that addr can be bound again.
func requireFree(t *testing.T, addr string) {
	t.Helper()
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		t.Fatalf("the transport still holds its socket: %v", err)
	}
	pc.Close()
}

// unusableKey is a private key whose public key cannot be read.
type unusableKey struct {
	crypto.PrivKey
}

// GetPublic returns a public key that fails to marshal.
func (unusableKey) GetPublic() crypto.PubKey { return unusablePubKey{} }

// unusablePubKey is a public key that cannot be read.
type unusablePubKey struct {
	crypto.PubKey
}

// Raw fails.
func (unusablePubKey) Raw() ([]byte, error) { return nil, errors.New("unusable key") }

// TestNewUDPErrorClosesSocket checks that a transport which cannot be built
// does not keep its port.
func TestNewUDPErrorClosesSocket(t *testing.T) {
	addr := testAddr(t)
	if _, err := NewUDP(t.Context(), logrus.NewEntry(logrus.New()), unusableKey{}, nil, nil, 0, addr, nil); err == nil {
		t.Fatal("a transport was built with an unusable key")
	}
	requireFree(t, addr)
}

// TestCloseClosesSocket checks that closing a transport that never ran frees
// its port, and that closing it again is harmless.
func TestCloseClosesSocket(t *testing.T) {
	// Open a transport without executing it.
	priv, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	addr := testAddr(t)
	tpt, err := NewUDP(t.Context(), logrus.NewEntry(logrus.New()), priv, nil, nil, 0, addr, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Close it twice.
	for range 2 {
		if err := tpt.Close(); err != nil {
			t.Fatal(err)
		}
	}
	requireFree(t, addr)
}
