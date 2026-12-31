//go:build !js && !wasm

package core_backup_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	core_backup "github.com/s4wave/spacewave/core/backup"
	"github.com/s4wave/spacewave/db/world"
)

// errCommitRefused is the failure committingEngine injects.
var errCommitRefused = errors.New("injected commit failure")

// committingEngine runs a hook before each commit, which can refuse it.
type committingEngine struct {
	world.Engine
	// before runs before each commit of a write transaction.
	before func() error
}

// NewTransaction opens a transaction whose Commit runs the hook.
func (e *committingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	tx, err := e.Engine.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	return &committingTx{Tx: tx, before: e.before}, nil
}

// committingTx runs a hook before its commit.
type committingTx struct {
	world.Tx
	// before runs before the commit.
	before func() error
}

// Commit runs the hook, then commits unless it failed.
func (t *committingTx) Commit(ctx context.Context) error {
	if err := t.before(); err != nil {
		t.Discard()
		return err
	}
	return t.Tx.Commit(ctx)
}

// TestLiveFileStaysUntilReplaced backs up a changed file and a changed link
// again. At every commit of the pass, and after a pass that fails at any of
// them, the live tree must hold the old or the new entry and never lack it.
func TestLiveFileStaysUntilReplaced(t *testing.T) {
	// Back up a home directory with one file and one link.
	home := t.TempDir()
	write := func(content string) {
		link := filepath.Join(home, ".profile")
		_ = os.Remove(link)
		if err := errors.Join(
			os.WriteFile(filepath.Join(home, ".zshrc"), []byte(content), 0o600),
			os.Symlink(content, link),
		); err != nil {
			t.Fatal(err)
		}
	}
	eng, idx, _, _, le := newTestWorldEngine(t)
	before := func() error { return nil }
	runner := core_backup.NewBackupRunner(&committingEngine{Engine: eng, before: func() error { return before() }}, idx, nil, nil)
	opts := core_backup.RunOptions{HomeDir: home, MachineID: "mac-live"}
	write("first")
	first, err := runner.Run(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}

	// expectLive requires both entries in the live tree.
	expectLive := func(when string) {
		t.Helper()
		for _, name := range []string{".zshrc", ".profile"} {
			got, err := readSnapshotEntry(t, eng, le, core_backup.DefaultLiveFilesObjectKey, name)
			if err != nil || got != "first" && got != "second" {
				t.Errorf("%s: live %s = %q, %v", when, name, got, err)
			}
		}
	}

	// Refuse each commit of the second pass in turn, then let one pass finish.
	write("second")
	var second *core_backup.RunResult
	for refuse := int32(1); second == nil; refuse++ {
		var commits atomic.Int32
		before = func() error {
			expectLive("before a commit")
			if commits.Add(1) == refuse {
				return errCommitRefused
			}
			return nil
		}
		res, err := runner.Run(t.Context(), opts)
		if err != nil && !errors.Is(err, errCommitRefused) {
			t.Fatal(err)
		}
		if commits.Load() < refuse {
			second = res
		}
		expectLive("after a pass")
	}

	// Each snapshot holds its own revision.
	for want, key := range map[string]string{
		"first":  first.SnapshotFilesObjectKey,
		"second": second.SnapshotFilesObjectKey,
	} {
		for _, name := range []string{".zshrc", ".profile"} {
			if got, err := readSnapshotEntry(t, eng, le, key, name); err != nil || got != want {
				t.Errorf("snapshot %s = %q, %v, want %q", name, got, err, want)
			}
		}
	}
}

// TestUnreadableFileKeepsLastCapture checks that a file the pass cannot read
// fails the pass and keeps the last captured copy in the live tree.
func TestUnreadableFileKeepsLastCapture(t *testing.T) {
	// Capture a file.
	home := t.TempDir()
	path := filepath.Join(home, ".zshrc")
	if err := os.WriteFile(path, []byte("captured"), 0o600); err != nil {
		t.Fatal(err)
	}
	eng, idx, _, _, le := newTestWorldEngine(t)
	runner := core_backup.NewBackupRunner(eng, idx, nil, nil)
	opts := core_backup.RunOptions{HomeDir: home, MachineID: "mac-unreadable"}
	if _, err := runner.Run(t.Context(), opts); err != nil {
		t.Fatal(err)
	}

	// Make it unreadable and back up again.
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err == nil {
		t.Skip("this user reads files without permission")
	}
	if _, err := runner.Run(t.Context(), opts); err == nil {
		t.Fatal("a pass over an unreadable file succeeded")
	}
	if got, err := readSnapshotEntry(t, eng, le, core_backup.DefaultLiveFilesObjectKey, ".zshrc"); err != nil || got != "captured" {
		t.Fatalf("live file = %q, %v, want the captured one", got, err)
	}
}
