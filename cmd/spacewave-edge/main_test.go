package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
)

// TestLoadIdentityKeepsPostQuantumBundle reloads a post-quantum identity file
// and checks that the Device keeps the peer ID of its key bundle, so a restart
// finds the Session it made before.
func TestLoadIdentityKeepsPostQuantumBundle(t *testing.T) {
	// Write an identity whose peer ID hashes a key bundle.
	sigPriv, kemPriv, bundle, want, err := peer.GeneratePQIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	data, err := keypem.MarshalIdentityPem(sigPriv, kemPriv, bundle)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "identity.pem")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	// Load it as a restart does.
	_, pid, _, err := loadOrCreateIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	if pid != want {
		t.Fatalf("device peer id = %s, want %s", pid, want)
	}
}
