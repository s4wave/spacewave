package repofs_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	git_world "github.com/s4wave/spacewave/db/git/world"
	git_testbed "github.com/s4wave/spacewave/sdk/git/testbed"
)

// testModule is a Go module whose build stamps version control data.
var testModule = map[string]string{
	"go.mod":         "module example.com/demo\n\ngo 1.21\n",
	"main.go":        "package main\n\nfunc main() {}\n",
	"docs/README.md": "# Demo\n",
	"run.sh":         "#!/bin/sh\necho demo\n",
}

// TestWorktreeDotGitAcceptedByGit runs the Git binary against a mount of the
// projected .git directory.
func TestWorktreeDotGitAcceptedByGit(t *testing.T) {
	// Mount the projection next to the checked-out files.
	tb := git_testbed.New(t, testModule)
	dir := t.TempDir()
	tb.WriteFiles(t, dir)
	tb.MountDotGit(t, filepath.Join(dir, ".git"))

	// Git finds the checkout, its branch and its commit.
	head := tb.Head.String()
	for _, tt := range []struct{ args, want string }{
		{"rev-parse HEAD", head},
		{"rev-parse " + head[:8], head},
		{"rev-parse --show-toplevel", dir},
		{"rev-parse --is-bare-repository", "false"},
		{"rev-parse --is-shallow-repository", "false"},
		{"symbolic-ref HEAD", "refs/heads/master"},
		{"log --format=%H:%s", head + ":initial commit"},
		{"ls-files", "docs/README.md\ngo.mod\nmain.go\nrun.sh"},
		{"status --porcelain", ""},
		{"diff HEAD", ""},
		{"fsck --strict", ""},
	} {
		if got := runTool(t, dir, "git", strings.Fields(tt.args)...); got != tt.want {
			t.Errorf("git %s = %q, want %q", tt.args, got, tt.want)
		}
	}

	// Git compares the files with the projected index.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() { }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := runTool(t, dir, "git", "status", "--porcelain"), "M main.go\n?? new.go"; got != want {
		t.Errorf("git status = %q, want %q", got, want)
	}

	// The projection cannot be changed through the mount.
	if err := os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte(head), 0o644); err == nil {
		t.Error("wrote HEAD through the projection")
	}
}

// TestWorktreeDotGitFollowsWorld checks that a mounted projection shows a
// commit made in the World after it was mounted.
func TestWorktreeDotGitFollowsWorld(t *testing.T) {
	// Mount the projection and read its first commit through Git.
	tb := git_testbed.New(t, testModule)
	dir := t.TempDir()
	tb.WriteFiles(t, dir)
	tb.MountDotGit(t, filepath.Join(dir, ".git"))
	if got := runTool(t, dir, "git", "rev-parse", "HEAD"); got != tb.Head.String() {
		t.Fatalf("HEAD = %s, want %s", got, tb.Head)
	}

	// Commit a new file to the worktree in the World.
	var next string
	err := git_world.AccessWorldObjectRepoWithWorktree(
		t.Context(), tb.Logger, tb.WS, git_testbed.RepoKey, git_testbed.WorktreeKey, time.Now(), true, tb.Volume.GetPeerID(),
		func(repo *git.Repository, workdir billy.Filesystem) error {
			// Stage the file.
			file, err := workdir.Create("next.txt")
			if err != nil {
				return err
			}
			if _, err := file.Write([]byte("next\n")); err != nil {
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
			wt, err := repo.Worktree()
			if err != nil {
				return err
			}
			if _, err := wt.Add("next.txt"); err != nil {
				return err
			}

			// Commit it.
			hash, err := wt.Commit("next", &git.CommitOptions{Author: &object.Signature{Name: "a", Email: "a@example.com", When: time.Now()}})
			next = hash.String()
			return err
		},
	)
	if err != nil {
		t.Fatal(err)
	}

	// The mount shows the commit and the index entry once the change arrives.
	deadline := time.Now().Add(10 * time.Second)
	for runTool(t, dir, "git", "rev-parse", "HEAD") != next {
		if time.Now().After(deadline) {
			t.Fatal("the mounted projection still shows the old commit")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := runTool(t, dir, "git", "status", "--porcelain"); got != "D next.txt" {
		t.Fatalf("git status = %q, want the unwritten file reported deleted", got)
	}
}

// TestWorktreeDotGitStampsGoBuild checks that go build stamps a binary with
// the commit and dirty state it reads through the projection.
func TestWorktreeDotGitStampsGoBuild(t *testing.T) {
	// Mount the projection next to the checked-out module.
	tb := git_testbed.New(t, testModule)
	dir := t.TempDir()
	tb.WriteFiles(t, dir)
	tb.MountDotGit(t, filepath.Join(dir, ".git"))

	// build returns the version control settings go build stamps.
	bin := filepath.Join(t.TempDir(), "demo")
	build := func() string {
		runTool(t, dir, "go", "build", "-buildvcs=true", "-o", bin, ".")
		return runTool(t, dir, "go", "version", "-m", bin)
	}
	clean := build()
	for _, want := range []string{"vcs=git", "vcs.revision=" + tb.Head.String(), "vcs.time=2023-11-14T22:13:20Z", "vcs.modified=false"} {
		if !strings.Contains(clean, want) {
			t.Errorf("clean build lacks %s:\n%s", want, clean)
		}
	}

	// An edit marks the build as modified.
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n\nfunc main() { println() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if dirty := build(); !strings.Contains(dirty, "vcs.modified=true") {
		t.Errorf("modified build is not marked:\n%s", dirty)
	}
}

// runTool runs a tool in dir and returns its trimmed output. The environment
// hides the configuration of the host and trusts the mount, whose files belong
// to another user.
func runTool(t *testing.T, dir, name string, args ...string) string {
	// Skip on a host without the tool.
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("no %s", name)
	}

	// Run it and report its output on failure.
	cmd := exec.CommandContext(t.Context(), path, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=safe.directory", "GIT_CONFIG_VALUE_0=*",
		"GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0",
	)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, out, stderr.String())
	}
	return strings.TrimSpace(string(out))
}
