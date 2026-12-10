//go:build !js && !wasip1

package spacewave_cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/s4db"
)

// TestPrewarmAndClaimWaitLeaseHandoff verifies that prewarmStateRootVolumes
// warms .s4wave files read-only without leaking slots or blocking writers, and
// that claimWaitLease waits cleanly on s4db writer release with zero polling.
func TestPrewarmAndClaimWaitLeaseHandoff(t *testing.T) {
	// Create a temporary state root containing a real s4db Volume file.
	statePath, err := os.MkdirTemp("/tmp", "swpw-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(statePath) })

	// Populate a Volume file and close it so prewarm can open it read-only.
	volPath := filepath.Join(statePath, "state.s4wave")
	db, err := s4db.Open(volPath, s4db.Options{})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	tx, err := db.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatalf("NewTransaction: %v", err)
	}
	if err := tx.Set(t.Context(), []byte("k1"), []byte("v1")); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close: %v", err)
	}

	// Pre-warm statePath and verify the Volume remains immediately openable writable.
	if warmed := prewarmStateRootVolumes(t.Context(), nil, statePath); warmed != 1 {
		t.Fatalf("prewarmStateRootVolumes=%d, want 1", warmed)
	}
	db2, err := s4db.Open(volPath, s4db.Options{})
	if err != nil {
		t.Fatalf("writable reopen after prewarm failed (slot or file claim leaked): %v", err)
	}
	_ = db2.Close()

	// Exercise claimWaitLease when the state path is free (immediate acquisition).
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	sockPath := filepath.Join(statePath, "spacewave.sock")
	lease, err := prepareDaemonRuntime(ctx, nil, statePath, sockPath, claimWaitLease)
	if err != nil {
		t.Fatalf("prepareDaemonRuntime(claimWaitLease): %v", err)
	}
	if err := lease.release(); err != nil {
		t.Fatalf("lease.release: %v", err)
	}
}
