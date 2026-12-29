package backup_gitscan_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	backup_gitscan "github.com/s4wave/spacewave/core/backup/gitscan"
)

// fakeGitRunner records concurrent invocations and simulates per-repo latency
// and unpushed-commit timestamps without spawning subprocesses.
type fakeGitRunner struct {
	// inflight tracks active Run calls.
	inflight atomic.Int32
	// peak tracks the highest observed concurrent Run calls.
	peak atomic.Int32
	// slowDir blocks until context cancellation to exercise RepoTimeout.
	slowDir string
	// delay sleeps briefly on normal repos to overlap concurrent workers.
	delay time.Duration
	// unpushedByDir maps repo directory to raw git log output lines.
	unpushedByDir map[string]string
}

// Run simulates git inspection commands and measures peak concurrency.
func (f *fakeGitRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	// Track active and peak concurrency across worker goroutines.
	cur := f.inflight.Add(1)
	for {
		prev := f.peak.Load()
		if cur <= prev || f.peak.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer f.inflight.Add(-1)

	// Block slowDir until the per-repo timeout fires.
	if dir == f.slowDir {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Return deterministic git command responses.
	if len(args) == 0 {
		return nil, nil
	}
	switch args[0] {
	case "rev-parse":
		if len(args) > 1 && args[1] == "--abbrev-ref" {
			return []byte("main\n"), nil
		}
		return []byte("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"), nil
	case "status":
		return nil, nil
	case "log":
		return []byte(f.unpushedByDir[dir]), nil
	case "for-each-ref":
		return []byte("refs/remotes/origin/main\n"), nil
	default:
		return nil, nil
	}
}

// TestGitScannerBoundedConcurrencyTimeoutAndOldestFirst verifies that
// GitScanner enforces MaxConcurrency, isolates per-repo timeouts, and sorts
// warnings oldest first.
func TestGitScannerBoundedConcurrencyTimeoutAndOldestFirst(t *testing.T) {
	// Create 12 synthetic checkout directories.
	home := t.TempDir()
	const total = 12
	targets := make([]backup_gitscan.ScanTarget, 0, total)
	unpushed := make(map[string]string, total)
	var slowDir string
	for i := range total {
		rel := "wt/repo-" + strconv.Itoa(i)
		abs := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(abs, 0o755); err != nil {
			t.Fatal(err)
		}
		targets = append(targets, backup_gitscan.ScanTarget{RelPath: rel, AbsPath: abs})
		if i == 5 {
			slowDir = abs
			continue
		}
		// Assign decreasing timestamps so higher-index repos are older.
		ts := int64(1700001000 - i*100)
		unpushed[abs] = "1111111111111111111111111111111111111111\t" + strconv.FormatInt(ts, 10) + "\n"
	}

	// Run the scanner with MaxConcurrency=2 and a short per-repo timeout.
	runner := &fakeGitRunner{
		slowDir:       slowDir,
		delay:         5 * time.Millisecond,
		unpushedByDir: unpushed,
	}
	scanner := backup_gitscan.NewScanner(runner)
	res, err := scanner.Scan(t.Context(), home, targets, backup_gitscan.ScanOptions{
		MaxConcurrency: 2,
		RepoTimeout:    150 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify peak concurrency never exceeded MaxConcurrency.
	if peak := runner.peak.Load(); peak > 2 || peak == 0 {
		t.Fatalf("peak concurrency = %d, want in [1, 2]", peak)
	}

	// Verify all 12 repos produced warnings: 11 unpushed sorted oldest first + 1 timeout error.
	if len(res.Warnings) != total {
		t.Fatalf("got %d warnings, want %d", len(res.Warnings), total)
	}
	for i := 1; i < len(res.Warnings)-1; i++ {
		prev := res.Warnings[i-1].GetOldestDirtyUnixMs()
		cur := res.Warnings[i].GetOldestDirtyUnixMs()
		if prev <= 0 || cur < prev {
			t.Fatalf("warnings not sorted oldest first at %d: prev=%d cur=%d", i, prev, cur)
		}
	}
	last := res.Warnings[len(res.Warnings)-1]
	if last.GetPath() != "wt/repo-5" || last.GetScanError() == "" {
		t.Fatalf("expected timed-out repo-5 warning with scan_error at end, got %+v", last)
	}
}

// runRealGit executes git in dir with fixed test identity for worktree tests.
func runRealGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	env := make([]string, 0, len(os.Environ())+5)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=") || strings.HasPrefix(kv, "GIT_INDEX_FILE=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"GIT_AUTHOR_NAME=Test User",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test User",
		"GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_TERMINAL_PROMPT=0",
	)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, out)
	}
}

// TestScannerExcludesOnlyScannedLinkedWorktreeBranches verifies that a primary
// repo excludes branches of linked worktrees included in the scan (preventing
// double-counting) while still reporting unpushed commits of linked worktrees
// located outside the scanned targets.
func TestScannerExcludesOnlyScannedLinkedWorktreeBranches(t *testing.T) {
	// Set up a pushed primary repo with one in-scope worktree and one out-of-scope worktree.
	home := t.TempDir()
	outside := t.TempDir()
	primary := filepath.Join(home, "wt", "primary")
	inScopeWT := filepath.Join(home, "wt", "in-scope")
	outOfScopeWT := filepath.Join(outside, "out-of-scope")
	if err := os.MkdirAll(primary, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, primary, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(primary, "a.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, primary, "add", "a.txt")
	runRealGit(t, primary, "commit", "-m", "base")
	runRealGit(t, primary, "update-ref", "refs/remotes/origin/main", "HEAD")

	// Add an in-scope linked worktree with 1 unpushed commit.
	runRealGit(t, primary, "worktree", "add", "-b", "feat/in-scope", inScopeWT, "main")
	runRealGit(t, inScopeWT, "commit", "--allow-empty", "-m", "in-scope unpushed")

	// Add an out-of-scope linked worktree (outside scanned targets) with 2 unpushed commits.
	runRealGit(t, primary, "worktree", "add", "-b", "feat/out-of-scope", outOfScopeWT, "main")
	runRealGit(t, outOfScopeWT, "commit", "--allow-empty", "-m", "out-of-scope 1")
	runRealGit(t, outOfScopeWT, "commit", "--allow-empty", "-m", "out-of-scope 2")

	// Scan only primary and inScopeWT (outOfScopeWT is NOT in targets).
	res, err := backup_gitscan.NewScanner(nil).Scan(t.Context(), home, []backup_gitscan.ScanTarget{
		{RelPath: "wt/primary", AbsPath: primary},
		{RelPath: "wt/in-scope", AbsPath: inScopeWT},
	}, backup_gitscan.ScanOptions{MaxConcurrency: 2})
	if err != nil {
		t.Fatal(err)
	}

	// Verify in-scope reports 1 unpushed commit and primary reports ONLY the 2
	// unpushed commits from out-of-scope (not the 1 from in-scope).
	byPath := make(map[string]uint32, len(res.Warnings))
	for _, w := range res.Warnings {
		byPath[w.GetPath()] = w.GetUnpushedCommits()
	}
	if byPath["wt/in-scope"] != 1 {
		t.Fatalf("wt/in-scope unpushed = %d, want 1", byPath["wt/in-scope"])
	}
	if byPath["wt/primary"] != 2 {
		t.Fatalf("wt/primary unpushed = %d, want 2 (out-of-scope only, excluding in-scope)", byPath["wt/primary"])
	}
}
