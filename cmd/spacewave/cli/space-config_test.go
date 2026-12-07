//go:build !js

package spacewave_cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultSpacePrecedence(t *testing.T) {
	// Create a nested workspace tree with .s4wave at root and .glados in child.
	root := t.TempDir()
	child := filepath.Join(root, "sub", "dir")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".s4wave"), []byte("space: from-s4wave\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// With only .s4wave present, walking up from child picks .s4wave.
	if got := defaultSpaceFromDir(child); got != "from-s4wave" {
		t.Fatalf("only .s4wave: got %q, want %q", got, "from-s4wave")
	}

	// Adding .glados overrides .s4wave.
	if err := os.WriteFile(filepath.Join(root, ".glados"), []byte("space: from-glados\nstate-path: ~/.spacewave\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := defaultSpaceFromDir(child); got != "from-glados" {
		t.Fatalf(".s4wave + .glados: got %q, want %q", got, "from-glados")
	}

	// SPACEWAVE_SPACE overrides both files, and an explicit CLI flag overrides env.
	t.Chdir(child)
	t.Setenv("SPACEWAVE_SPACE", "")
	if got := resolveDefaultSpace(""); got != "from-glados" {
		t.Fatalf("no env/flag: got %q, want %q", got, "from-glados")
	}
	t.Setenv("SPACEWAVE_SPACE", "from-env")
	if got := resolveDefaultSpace(""); got != "from-env" {
		t.Fatalf("with env: got %q, want %q", got, "from-env")
	}
	// Root --space overrides SPACEWAVE_SPACE even when the subcommand flag
	// inherited SPACEWAVE_SPACE via EnvVars.
	if got := resolveDefaultSpaceWithRoot("from-env", "from-root-flag"); got != "from-root-flag" {
		t.Fatalf("root flag over env: got %q, want %q", got, "from-root-flag")
	}
	// Explicit subcommand --space overrides root --space.
	if got := resolveDefaultSpaceWithRoot("from-sub-flag", "from-root-flag"); got != "from-sub-flag" {
		t.Fatalf("subcommand flag over root flag: got %q, want %q", got, "from-sub-flag")
	}
	if got := resolveDefaultSpace("from-flag"); got != "from-flag" {
		t.Fatalf("with flag: got %q, want %q", got, "from-flag")
	}
}
