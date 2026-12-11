//go:build linux

package boot

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestBindGuestBridge verifies that GuestBridge is supervised only when
// SPACEWAVE_GUESTBRIDGE=1 is set and /usr/bin/spacewave-guestbridge exists in
// the signed root image.
func TestBindGuestBridge(t *testing.T) {
	// Prepare a fake served root directory containing the GuestBridge binary.
	root := t.TempDir()
	binDir := filepath.Join(root, "usr", "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir usr/bin: %v", err)
	}

	// Confirm an absent binary returns nil args even when enabled.
	t.Setenv("SPACEWAVE_GUESTBRIDGE", "1")
	args, err := bindGuestBridge(root)
	if err != nil {
		t.Fatalf("bindGuestBridge(absent): %v", err)
	}
	if args != nil {
		t.Fatalf("bindGuestBridge(absent) = %v, want nil", args)
	}

	// Create the GuestBridge binary and verify unset env still disables it.
	binPath := filepath.Join(binDir, "spacewave-guestbridge")
	if err := os.WriteFile(binPath, []byte("stub"), 0o755); err != nil { //nolint:gosec // test fixture
		t.Fatalf("write guestbridge stub: %v", err)
	}
	t.Setenv("SPACEWAVE_GUESTBRIDGE", "")
	args, err = bindGuestBridge(root)
	if err != nil {
		t.Fatalf("bindGuestBridge(disabled): %v", err)
	}
	if args != nil {
		t.Fatalf("bindGuestBridge(disabled) = %v, want nil", args)
	}

	// Confirm SPACEWAVE_GUESTBRIDGE=1 with the binary present returns enter-guestbridge.
	t.Setenv("SPACEWAVE_GUESTBRIDGE", "1")
	args, err = bindGuestBridge(root)
	if err != nil {
		t.Fatalf("bindGuestBridge(enabled): %v", err)
	}
	want := []string{"enter-guestbridge", root}
	if !slices.Equal(args, want) {
		t.Fatalf("bindGuestBridge(enabled) = %v, want %v", args, want)
	}
}
