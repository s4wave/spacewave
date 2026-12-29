//go:build !js && !tinygo

package bldr_sandbox

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-billy/v6/memfs"
	"github.com/go-git/go-billy/v6/osfs"
	bldr_manifest "github.com/s4wave/spacewave/bldr/manifest"
	bldr_manifest_builder "github.com/s4wave/spacewave/bldr/manifest/builder"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
)

// newSampleBundle writes a valid deterministic bundle into dir and returns it.
func newSampleBundle(t *testing.T, dir string) *SandboxBuildBundle {
	// Populate minimal dist and assets filesystems in memory.
	t.Helper()
	distFS := memfs.New()
	f, err := distFS.OpenFile("plugin.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("compiled-plugin-binary")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	assetsFS := memfs.New()
	if err := assetsFS.MkdirAll("static", 0o755); err != nil {
		t.Fatal(err)
	}
	af, err := assetsFS.OpenFile("static/app.js", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := af.Write([]byte("export default 1;\n")); err != nil {
		t.Fatal(err)
	}
	if err := af.Close(); err != nil {
		t.Fatal(err)
	}

	// Write the deterministic bundle into dir.
	built := bldr_manifest.NewManifest(&bldr_manifest.ManifestMeta{
		ManifestId: "sample-plugin",
		BuildType:  string(bldr_manifest.BuildType_DEV),
		PlatformId: "desktop/linux/amd64",
		Rev:        1,
	}, "plugin.bin")
	inputManifest := bldr_manifest_builder.NewInputManifest([]string{"bldr.yaml", "main.go"}, nil)
	logs := []*SandboxBuildLog{
		{Level: "info", Message: "building sample-plugin"},
	}
	bundle, err := WriteBundle(t.Context(), dir, built, inputManifest, distFS, assetsFS, logs)
	if err != nil {
		t.Fatalf("WriteBundle: %v", err)
	}
	return bundle
}

// TestSandboxBundleRoundTripAndDeterminism verifies WriteBundle produces
// byte-identical digests and ReadAndValidateBundle reconstructs the exact files.
func TestSandboxBundleRoundTripAndDeterminism(t *testing.T) {
	// Write the same bundle into two independent directories and compare digests.
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	b1 := newSampleBundle(t, dir1)
	b2 := newSampleBundle(t, dir2)
	if !bytes.Equal(b1.GetManifestDigest(), b2.GetManifestDigest()) {
		t.Fatalf("manifest digests differ across identical builds: %x vs %x", b1.GetManifestDigest(), b2.GetManifestDigest())
	}

	// Read and validate the first bundle through a UnixFS cursor.
	cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir1), "")
	defer cursor.Release()
	got, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
	if err != nil {
		t.Fatalf("ReadAndValidateBundle: %v", err)
	}
	if !bytes.Equal(got.ManifestDigest, b1.GetManifestDigest()) {
		t.Fatalf("validated digest mismatch")
	}

	// Verify the validated dist entrypoint bytes match what was written.
	f, err := got.DistFS.Open("plugin.bin")
	if err != nil {
		t.Fatalf("open validated entrypoint: %v", err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil || string(data) != "compiled-plugin-binary" {
		t.Fatalf("entrypoint content = %q, err = %v", data, err)
	}
	if len(got.Logs) != 1 || got.Logs[0].GetMessage() != "building sample-plugin" {
		t.Fatalf("unexpected logs: %+v", got.Logs)
	}
}

// TestReadAndValidateBundleRejectsTampering tests adversarial /out mutations:
// digest mismatch, platform spoofing, manifest ID spoofing, symlinks, extra
// files, path traversal, and size limits.
func TestReadAndValidateBundleRejectsTampering(t *testing.T) {
	t.Run("platform mismatch", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "js", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrPlatformMismatch) {
			t.Fatalf("got %v, want ErrPlatformMismatch", err)
		}
	})

	t.Run("manifest id mismatch", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "other-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrManifestIDMismatch) {
			t.Fatalf("got %v, want ErrManifestIDMismatch", err)
		}
	})

	t.Run("digest mismatch on file mutation", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		if err := os.WriteFile(filepath.Join(dir, DistDirName, "plugin.bin"), []byte("tampered-plugin-binary"), 0o755); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrDigestMismatch) {
			t.Fatalf("got %v, want ErrDigestMismatch", err)
		}
	})

	t.Run("digest mismatch on bundle metadata mutation", func(t *testing.T) {
		dir := t.TempDir()
		bundle := newSampleBundle(t, dir)
		bundle.ManifestDigest[0] ^= 0xff
		raw, err := bundle.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, BundleFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err = ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrDigestMismatch) {
			t.Fatalf("got %v, want ErrDigestMismatch", err)
		}
	})

	t.Run("symlink escape in dist", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		if err := os.Symlink("/etc/passwd", filepath.Join(dir, DistDirName, "leak.txt")); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrSymlinkNotAllowed) {
			t.Fatalf("got %v, want ErrSymlinkNotAllowed", err)
		}
	})

	t.Run("unexpected top-level output entry", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		if err := os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrUnexpectedOutput) {
			t.Fatalf("got %v, want ErrUnexpectedOutput", err)
		}
	})

	t.Run("entrypoint path traversal", func(t *testing.T) {
		dir := t.TempDir()
		bundle := newSampleBundle(t, dir)
		bundle.Entrypoint = "../outside"
		bundle.ManifestDigest = ComputeManifestDigest(bundle)
		raw, err := bundle.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, BundleFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err = ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("got %v, want ErrUnsafePath", err)
		}
	})

	t.Run("artifact byte limit exceeded", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{
			MaxArtifactBytes: 10,
		})
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("got %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("forged build type mismatch", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_RELEASE), BundleLimits{})
		if !errors.Is(err, ErrBuildTypeMismatch) {
			t.Fatalf("got %v, want ErrBuildTypeMismatch", err)
		}
	})

	t.Run("invalid platform id when expectedPlatformID empty", func(t *testing.T) {
		dir := t.TempDir()
		bundle := newSampleBundle(t, dir)
		bundle.ManifestMeta.PlatformId = "not-a-valid-platform"
		bundle.ManifestDigest = ComputeManifestDigest(bundle)
		raw, err := bundle.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, BundleFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err = ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrPlatformMismatch) {
			t.Fatalf("got %v, want ErrPlatformMismatch", err)
		}
	})

	t.Run("invalid startup input unknown kind", func(t *testing.T) {
		dir := t.TempDir()
		bundle := newSampleBundle(t, dir)
		bundle.InputManifest.StartupInputs = []*bldr_manifest_builder.InputManifest_StartupInput{
			{Kind: bldr_manifest_builder.InputManifest_StartupInputKind_UNKNOWN, Key: "k"},
		}
		raw, err := bundle.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, BundleFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err = ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("got %v, want ErrInvalidBundle", err)
		}
	})

	t.Run("duplicate startup input key", func(t *testing.T) {
		dir := t.TempDir()
		bundle := newSampleBundle(t, dir)
		bundle.InputManifest.StartupInputs = []*bldr_manifest_builder.InputManifest_StartupInput{
			{Kind: bldr_manifest_builder.InputManifest_StartupInputKind_ENV_VAR, Key: "FOO", StringValue: "1"},
			{Kind: bldr_manifest_builder.InputManifest_StartupInputKind_ENV_VAR, Key: "FOO", StringValue: "2"},
		}
		raw, err := bundle.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, BundleFileName), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err = ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{})
		if !errors.Is(err, ErrInvalidBundle) {
			t.Fatalf("got %v, want ErrInvalidBundle", err)
		}
	})

	t.Run("excessive empty directories", func(t *testing.T) {
		dir := t.TempDir()
		newSampleBundle(t, dir)
		for _, name := range []string{"d1", "d2", "d3"} {
			if err := os.Mkdir(filepath.Join(dir, AssetsDirName, name), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
		defer cursor.Release()
		_, err := ReadAndValidateBundle(t.Context(), cursor, "sample-plugin", "desktop/linux/amd64", string(bldr_manifest.BuildType_DEV), BundleLimits{
			MaxArtifactDirs: 2,
		})
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("got %v, want ErrLimitExceeded", err)
		}
	})
}
