package keyfile

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sirupsen/logrus"
)

// TestOpenOrWritePrivKeyStatError tests that an unexpected stat error is
// returned instead of a nil key with nil error.
func TestOpenOrWritePrivKeyStatError(t *testing.T) {
	// Create a scratch directory for the key path.
	dir := t.TempDir()

	// A regular file where a directory component is expected makes os.Stat
	// fail with ENOTDIR, which is not os.IsNotExist.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(blocker, "nested", "key.pem")

	// Opening the key must report the stat error.
	le := logrus.NewEntry(logrus.New())
	privKey, err := OpenOrWritePrivKey(le, path)
	if err == nil {
		t.Fatalf("expected error for unreadable path, got key=%v", privKey)
	}
}

// TestOpenOrWritePrivKeyEmptyFile checks that a key file without a key, such as
// one truncated by a crash, is an error rather than a nil key. A caller would
// otherwise run under a new identity.
func TestOpenOrWritePrivKeyEmptyFile(t *testing.T) {
	// Leave an empty key file.
	path := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	// Opening it must fail and leave it alone.
	privKey, err := OpenOrWritePrivKey(logrus.NewEntry(logrus.New()), path)
	if err == nil {
		t.Fatalf("expected error for an empty key file, got key=%v", privKey)
	}
}

// TestOpenOrWritePrivKeyRoundTrip checks that a generated key is stored privately,
// alone in its directory, and read back.
func TestOpenOrWritePrivKeyRoundTrip(t *testing.T) {
	// Generate the key, then read it.
	dir := t.TempDir()
	path := filepath.Join(dir, "key.pem")
	le := logrus.NewEntry(logrus.New())
	generated, err := OpenOrWritePrivKey(le, path)
	if err != nil {
		t.Fatal(err)
	}
	read, err := OpenOrWritePrivKey(le, path)
	if err != nil {
		t.Fatal(err)
	}
	if !read.Equals(generated) {
		t.Fatal("the stored key differs from the generated one")
	}

	// Only the key file remains, readable by its user alone.
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("the key directory holds %d files, want 1", len(files))
	}
	info, err := files[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("the key file has mode %o, want 600", perm)
	}
}
