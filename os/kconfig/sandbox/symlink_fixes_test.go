package os_kconfig_sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/errors"
)

// TestValidateSourceDirRejectsChainedSymlinkEscape proves that validateSourceDir
// rejects chained relative symlink escapes, dangling chained escapes, and
// symlink loops while accepting valid intra-root chained symlinks (F4).
func TestValidateSourceDirRejectsChainedSymlinkEscape(t *testing.T) {
	// Reject chained relative escape (a/up -> .., a/b/escape -> ../up/..).
	t.Run("chained relative escape", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(root, "a", "up")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../up/..", filepath.Join(root, "a", "b", "escape")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateSourceDir(root); !errors.Is(err, ErrSourceSymlinkEscape) {
			t.Fatalf("expected ErrSourceSymlinkEscape for chained escape, got %v", err)
		}
	})

	// Reject dangling chained escape (a/b/dangling -> ../up/../etc/nonexistent).
	t.Run("dangling chained escape", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(root, "a", "up")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../up/../etc/nonexistent", filepath.Join(root, "a", "b", "dangling")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateSourceDir(root); !errors.Is(err, ErrSourceSymlinkEscape) {
			t.Fatalf("expected ErrSourceSymlinkEscape for dangling chained escape, got %v", err)
		}
	})

	// Reject symlink loops exceeding the hop bound.
	t.Run("symlink loop", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("b", filepath.Join(root, "a")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("a", filepath.Join(root, "b")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateSourceDir(root); !errors.Is(err, ErrSourceSymlinkEscape) {
			t.Fatalf("expected ErrSourceSymlinkEscape for symlink loop, got %v", err)
		}
	})

	// Accept valid intra-root chained relative symlinks.
	t.Run("valid intra-root chain", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "real.txt"), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("bar", filepath.Join(root, "lib", "foo")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../real.txt", filepath.Join(root, "lib", "bar")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateSourceDir(root); err != nil {
			t.Fatalf("expected valid intra-root chain to pass, got %v", err)
		}
	})
}

// TestValidateBuildrootHostDirRejectsChainedSymlinkEscape proves that trusted
// Buildroot host sysroot projection rejects chained relative and absolute
// symlink escapes while permitting valid intra-root toolchain symlinks (F4).
func TestValidateBuildrootHostDirRejectsChainedSymlinkEscape(t *testing.T) {
	// Helper to create a minimal populated Buildroot host/ sysroot fixture.
	makeHostFixture := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bin", "gcc"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return real
	}

	// Reject chained relative escape inside the trusted Buildroot host dir.
	t.Run("chained relative escape", func(t *testing.T) {
		hostDir := makeHostFixture(t)
		if err := os.MkdirAll(filepath.Join(hostDir, "sub", "dir"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(hostDir, "sub", "up")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../up/..", filepath.Join(hostDir, "sub", "dir", "escape")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateBuildrootHostDir(hostDir); !errors.Is(err, ErrBuildrootHostInvalid) {
			t.Fatalf("expected ErrBuildrootHostInvalid for chained relative escape, got %v", err)
		}
	})

	// Reject absolute symlink pointing through a chained relative escape.
	t.Run("chained absolute escape", func(t *testing.T) {
		hostDir := makeHostFixture(t)
		if err := os.MkdirAll(filepath.Join(hostDir, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(hostDir, "lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(hostDir, "sub", "up")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(hostDir+"/sub/up/..", filepath.Join(hostDir, "lib", "abs-escape")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateBuildrootHostDir(hostDir); !errors.Is(err, ErrBuildrootHostInvalid) {
			t.Fatalf("expected ErrBuildrootHostInvalid for chained absolute escape, got %v", err)
		}
	})

	// Reject absolute symlink in bin/ even when its target is inside hostDir.
	t.Run("absolute symlink in bin", func(t *testing.T) {
		hostDir := makeHostFixture(t)
		if err := os.Symlink(filepath.Join(hostDir, "bin", "gcc"), filepath.Join(hostDir, "bin", "cc")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateBuildrootHostDir(hostDir); !errors.Is(err, ErrBuildrootHostInvalid) {
			t.Fatalf("expected ErrBuildrootHostInvalid for absolute symlink in bin/, got %v", err)
		}
	})

	// Accept valid intra-root relative chain in bin/ and absolute link outside bin/.
	t.Run("valid toolchain symlinks", func(t *testing.T) {
		hostDir := makeHostFixture(t)
		if err := os.MkdirAll(filepath.Join(hostDir, "usr", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(hostDir, "lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(hostDir, "usr", "bin", "real-cc"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real-cc", filepath.Join(hostDir, "usr", "bin", "cc")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../usr/bin/cc", filepath.Join(hostDir, "bin", "cc")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(hostDir, "usr", "bin", "cc"), filepath.Join(hostDir, "lib", "cc-link")); err != nil {
			t.Fatal(err)
		}
		if _, err := validateBuildrootHostDir(hostDir); err != nil {
			t.Fatalf("expected valid Buildroot host dir to pass, got %v", err)
		}
	})
}
