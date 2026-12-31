//go:build darwin || linux

package restart_test

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/volume"
)

// These variables tell a helper process which files to use. They are unset in
// the test binary's own run.
const (
	databaseEnv = "RESTART_TEST_DATABASE"
	gitDirEnv   = "RESTART_TEST_GIT_DIR"
	firstEnv    = "RESTART_TEST_FIRST"
)

// TestWriterProcess is the body of the process TestKilledWriter starts. It
// writes one revision after another and reports each durable one, until it is
// killed.
func TestWriterProcess(t *testing.T) {
	// Run only as the helper process.
	path, gitDir := os.Getenv(databaseEnv), os.Getenv(gitDirEnv)
	if path == "" {
		t.Skip("helper process of TestKilledWriter")
	}
	rev, err := strconv.Atoi(os.Getenv(firstEnv))
	if err != nil {
		t.Fatal(err)
	}

	// Write until the commits run out, which the parent never waits for.
	commits := strings.Fields(runGit(t, gitDir, "", "rev-list", "--reverse", "master"))
	s := openStores(t, path, commits, gitDir)
	for ; rev <= len(commits); rev++ {
		if err := s.write(t.Context(), rev); err != nil {
			t.Fatal(err)
		}
		fmt.Println("wrote", rev) //nolint:forbidigo // reports to the parent process.
	}
	t.Fatal("the parent did not kill this process")
}

// TestKilledWriter kills a process that pushes commits, stores large files,
// takes backups, records block stores and replaces an object store range, all in
// one database whose collector is at work. Each reopened database must hold a
// whole revision of every family, no older than the last durable one, and must
// keep it once the pending upkeep is done.
func TestKilledWriter(t *testing.T) {
	// Kill one writer after another on the same database.
	gitDir, commits := newRepo(t, 2000)
	path := filepath.Join(t.TempDir(), "world")
	next := 1
	for round := range 4 {
		durable := killWriter(t, path, gitDir, next, time.Duration(300+170*round)*time.Millisecond)
		t.Run("round "+strconv.Itoa(round), func(t *testing.T) {
			// Read everything, with the upkeep the kill cut short still
			// pending, then again after it ran.
			s := openStores(t, path, commits, gitDir)
			before := s.readRevisions(t, durable)
			freed := collectAll(t, s)
			if after := s.readRevisions(t, durable); after != before {
				t.Fatalf("collection moved the stores from %+v to %+v", before, after)
			}
			t.Logf("killed after revision %d was durable, reopened at %+v, then freed %d blocks", durable, before, freed)

			// A new writer continues after the newest revision a family may have.
			next = durable + 2
		})
		if t.Failed() {
			return
		}
	}
}

// killWriter starts a writer process at revision first, kills it after about
// the given time and returns the last revision it reported durable.
func killWriter(t *testing.T, path, gitDir string, first int, after time.Duration) int {
	// Start this test binary as the writer.
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWriterProcess$") //nolint:gosec // re-executes the test binary.
	cmd.Env = append(os.Environ(), databaseEnv+"="+path, gitDirEnv+"="+gitDir, firstEnv+"="+strconv.Itoa(first))
	cmd.Stderr = nil
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Kill it a while after its first durable revision, wherever it then is.
	durable, other := 0, ""
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		rev, ok := strings.CutPrefix(sc.Text(), "wrote ")
		if !ok {
			other += sc.Text() + "\n"
			continue
		}
		if durable == 0 {
			time.AfterFunc(after, func() { _ = cmd.Process.Kill() })
		}
		if durable, err = strconv.Atoi(rev); err != nil {
			t.Fatal(err)
		}
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || exit.Exited() || durable == 0 {
		t.Fatalf("the writer ended with %v:\n%s", err, other)
	}
	return durable
}

// collectAll runs the upkeep that is pending until a full pass finds no more
// work, and returns the number of blocks it freed.
func collectAll(t *testing.T, s *stores) uint64 {
	t.Helper()
	collector, ok := s.tb.Volume.(volume.Collector)
	if !ok {
		t.Fatal("the volume does not collect")
	}
	var freed uint64
	for deadline := time.Now().Add(500 * time.Millisecond); ; {
		res, err := collector.Collect(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		freed += res.Freed + res.Swept
		if !res.More && time.Now().After(deadline) {
			return freed
		}
	}
}

// revisions is the revision each family that replaces its contents holds.
type revisions struct {
	branch, backup, objects int
}

// readRevisions reads every family whole and returns the revisions they hold.
// Each must hold the durable revision or the next one, which the killed process
// may have written to some of them.
func (s *stores) readRevisions(t *testing.T, durable int) revisions {
	// Fetch the branch with its whole history.
	t.Helper()
	ctx := t.Context()
	var got revisions
	var err error
	if got.branch, err = s.branch(ctx); err != nil || got.branch == 0 {
		t.Fatalf("branch at revision %d, %v", got.branch, err)
	}
	commit := s.commits[got.branch-1]
	dir, err := s.fetch(t, commit)
	if err != nil {
		t.Fatalf("fetch revision %d: %v", got.branch, err)
	}
	runGit(t, dir, "", "fsck", "--full", "--no-dangling", commit)

	// Restore the newest backup, and read the object store.
	keys, err := s.snapshots(ctx)
	if err != nil || len(keys) == 0 {
		t.Fatalf("backups = %v, %v", keys, err)
	}
	if got.backup, err = s.restore(ctx, keys[len(keys)-1], t.TempDir()); err != nil {
		t.Errorf("restore the newest backup: %v", err)
	}
	if got.objects, err = s.readObjects(ctx); err != nil {
		t.Errorf("read the object store: %v", err)
	}
	for _, rev := range []int{got.branch, got.backup, got.objects} {
		if rev < durable || rev > durable+1 {
			t.Errorf("the stores hold %+v, want %d or the next", got, durable)
			break
		}
	}

	// The families that keep every revision have the durable one.
	if err := s.readLarge(ctx, durable); err != nil {
		t.Errorf("large file %d: %v", durable, err)
	}
	if id, err := s.readState(ctx, durable); err != nil || id != strconv.Itoa(durable) {
		t.Errorf("block store %d has the state of %q, %v", durable, id, err)
	}
	return got
}
