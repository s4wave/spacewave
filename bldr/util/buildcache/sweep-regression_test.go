//go:build !js

package bldr_util_buildcache

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
)

func TestCacheDoRejectsEmptyKeyAndEscapingOutput(t *testing.T) {
	t.Parallel()

	// Empty cache key must return an error instead of panicking on keyDir slice.
	cache := Open(t.TempDir())
	le := logrus.NewEntry(logrus.New())
	if _, err := cache.Do(le, nil, t.TempDir(), func() (*Step, error) {
		return &Step{}, nil
	}); err == nil {
		t.Fatal("expected error for empty build cache key")
	}

	// Escaping output path must be rejected in storeEntry rather than writing outside tempDir.
	outRoot := t.TempDir()
	escapeFile := filepath.Join(filepath.Dir(outRoot), "escape.txt")
	if err := os.WriteFile(escapeFile, []byte("secret"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	defer os.Remove(escapeFile)

	keyDir := filepath.Join(t.TempDir(), "entry")
	if err := os.MkdirAll(keyDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	err := storeEntry(keyDir, outRoot, &Step{Outputs: []string{"../escape.txt"}}, newFileHasher())
	if err == nil {
		t.Fatal("expected storeEntry to reject escaping output path")
	}
}
