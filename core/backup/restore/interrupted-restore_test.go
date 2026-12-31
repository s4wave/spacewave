//go:build !js && !wasm

package backup_restore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// errSourceLost is the failure failingSource injects.
var errSourceLost = errors.New("injected backup read failure")

// failingSource is a snapshot source that fails partway through the secret and
// the dotfile it restores.
type failingSource struct {
	backup_restore.SnapshotSource
	// failSecret fails each secret read.
	failSecret bool
	// failDotfile fails the dotfile after some of it was written.
	failDotfile bool
}

// ReadSecret fails or reads the wrapped source.
func (s *failingSource) ReadSecret(ctx context.Context, objectKey string) ([]byte, error) {
	if s.failSecret {
		return nil, errSourceLost
	}
	return s.SnapshotSource.ReadSecret(ctx, objectKey)
}

// RestoreUnixFS fails after writing part of a file or restores it whole.
func (s *failingSource) RestoreUnixFS(ctx context.Context, objectKey, subpath, destPath string) error {
	if !s.failDotfile {
		return s.SnapshotSource.RestoreUnixFS(ctx, objectKey, subpath, destPath)
	}
	if err := os.WriteFile(destPath, []byte("export REST"), 0o600); err != nil {
		return err
	}
	return errSourceLost
}

// emptyGitCloner reports success without writing a checkout.
type emptyGitCloner struct{}

// CloneCheckout writes nothing.
func (emptyGitCloner) CloneCheckout(context.Context, *s4wave_backup.GitCheckoutRecord, string) error {
	return nil
}

// TestInterruptedRestoreKeepsFilesInPlace fails the backup in the middle of a
// secret and of a dotfile. The files in use must stay at their paths, whole and
// not displaced, until a rerun has each restored file complete.
func TestInterruptedRestoreKeepsFilesInPlace(t *testing.T) {
	// Start from a home directory with a key, a dotfile and a checkout.
	fx := buildRestoreFixture(t, false)
	home := filepath.Join(t.TempDir(), "home")
	old := map[string]string{
		".ssh/id_ed25519": "the key in use\n",
		".zshrc":          "export OLD_ZSH=1\n",
		"src/tool/old":    "an old checkout\n",
	}
	for rel, content := range old {
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	source := &failingSource{SnapshotSource: fx.source}
	restore := func(cloner backup_restore.GitCloner) (*backup_restore.Result, error) {
		orch, err := backup_restore.NewOrchestrator(source, backup_restore.Options{
			HomeDir:       home,
			HostOS:        "linux",
			CommandRunner: newMacOSAndGitRunner(t),
			CrossSpace:    fx.crossSpace,
			GitCloner:     cloner,
		})
		if err != nil {
			t.Fatal(err)
		}
		return orch.Execute(t.Context())
	}
	expect := func(rel, want string) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(home, rel)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v, want %q", rel, got, err, want)
		}
	}

	// Lose the backup while it restores the secret.
	source.failSecret = true
	if _, err := restore(nil); !errors.Is(err, errSourceLost) {
		t.Fatalf("Execute = %v, want the injected failure", err)
	}
	expect(".ssh/id_ed25519", old[".ssh/id_ed25519"])

	// Lose it again in the middle of the dotfile, twice.
	source.failSecret, source.failDotfile = false, true
	for range 2 {
		if _, err := restore(nil); !errors.Is(err, errSourceLost) {
			t.Fatalf("Execute = %v, want the injected failure", err)
		}
		expect(".ssh/id_ed25519", fx.secretPlaintext)
		expect(".zshrc", old[".zshrc"])
	}

	// Finish the restore but for a clone that leaves nothing to install.
	source.failDotfile = false
	if _, err := restore(emptyGitCloner{}); err != nil {
		t.Fatal(err)
	}
	expect(".zshrc", "export RESTORED_ZSH=1\n")
	expect("src/tool/old", old["src/tool/old"])

	// Finish it. Each replaced file was displaced once, and no staging is left.
	res, err := restore(nil)
	if err != nil {
		t.Fatal(err)
	}
	displaced := make(map[string]string)
	for _, d := range res.DisplacedFiles {
		if _, ok := displaced[d.OriginalRelPath]; ok {
			t.Errorf("%s was displaced twice", d.OriginalRelPath)
		}
		displaced[d.OriginalRelPath] = d.BackupPath
	}
	for rel, sub := range map[string]string{".ssh/id_ed25519": "", ".zshrc": "", "src/tool": "old"} {
		got, err := os.ReadFile(filepath.Join(displaced[rel], sub))
		if want := old[filepath.Join(rel, sub)]; err != nil || string(got) != want {
			t.Errorf("displaced %s = %q, %v, want %q", rel, got, err, want)
		}
	}
	if err := filepath.WalkDir(home, func(path string, _ os.DirEntry, err error) error {
		if strings.HasPrefix(filepath.Base(path), ".spacewave-stage-") {
			t.Errorf("left %s behind", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
