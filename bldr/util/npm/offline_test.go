package npm

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestBunInstallOfflineEnv verifies that setting BLDR_OFFLINE=1 resolves bun
// exclusively from PATH and passes --offline to bun install.
func TestBunInstallOfflineEnv(t *testing.T) {
	// Put a stub bun executable on PATH without any network download state.
	binDir := t.TempDir()
	stubBun := filepath.Join(binDir, "bun")
	if err := os.WriteFile(stubBun, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv(OfflineEnv, "1")

	// Confirm BunInstall resolves the PATH binary and appends --offline.
	cmd, err := BunInstall(t.Context(), logrus.NewEntry(logrus.New()), t.TempDir(), "--cwd", t.TempDir())
	if err != nil {
		t.Fatalf("BunInstall: %v", err)
	}
	if cmd.Path != stubBun {
		t.Fatalf("bun path = %q, want %q", cmd.Path, stubBun)
	}
	if !slices.Contains(cmd.Args, "--offline") {
		t.Fatalf("bun install args = %v, want --offline", cmd.Args)
	}
}
