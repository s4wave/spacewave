//go:build !js

package git_cli_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing"
	"github.com/go-git/go-git/v6/plumbing/object"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/os/guestbridge"
	guestbridge_host "github.com/s4wave/spacewave/os/guestbridge/host"
	git_cli "github.com/s4wave/spacewave/sdk/git/cli"
	git_testbed "github.com/s4wave/spacewave/sdk/git/testbed"
	s4wave_git_world "github.com/s4wave/spacewave/sdk/git/world"
)

// asGitVar makes the test binary run as git, so other programs can call it.
const asGitVar = "SPACEWAVE_GIT_TEST_AS_GIT"

// TestMain runs one Git command instead of the tests when asGitVar is set.
func TestMain(m *testing.M) {
	// Run the tests.
	if os.Getenv(asGitVar) == "" {
		os.Exit(m.Run())
	}

	// Run as git.
	dir, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	os.Exit(git_cli.Run(context.Background(), &git_cli.Env{
		Args: os.Args[1:], Dir: dir, Environ: os.Environ(), Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
	}))
}

// demoFiles are the committed files of the tests.
var demoFiles = map[string]string{
	".gitignore":      "*.log\n/build/\n",
	"README.md":       "# Demo\n\none\ntwo\nthree\n",
	"run.sh":          "#!/bin/sh\necho run\n",
	"src/main.go":     "package main\n\nfunc main() {}\n",
	"src/lib/lib.go":  "package lib\n",
	"src/lib/old.txt": "old\n",
}

// sandbox is a checkout whose Git RPCs are served on a socket, as in a sandbox.
type sandbox struct {
	*git_testbed.Testbed
	// t is the running test.
	t *testing.T
	// dir is the top of the checkout.
	dir string
	// socket is the socket that serves the Git RPCs.
	socket string
	// env are the environment variables of the commands.
	env []string
	// calls counts the RPCs the commands have made.
	calls atomic.Int64
}

// newSandbox serves a worktree of the files and checks it out.
func newSandbox(t *testing.T, files map[string]string) *sandbox {
	// Build the World and write the files.
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &sandbox{Testbed: git_testbed.New(t, files), t: t, dir: dir}
	s.WriteFiles(t, dir)

	// A projected .git names its worktree. The commands here need no more.
	s.write(".git/config", "[core]\n\tbare = false\n[spacewave]\n\tworktree = "+git_testbed.WorktreeKey+"\n")

	// Serve the RPCs on a socket with a short path.
	socketDir, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	s.socket = filepath.Join(socketDir, "git.sock")
	ln, err := net.Listen("unix", s.socket)
	if err != nil {
		t.Fatal(err)
	}
	rpc := s4wave_git_world.NewWorktreeRPC(s.Logger, s.Bus, s.Engine, s.WS, git_testbed.WorktreeKey)
	server := guestbridge_host.NewSpaceServer(guestbridge.NewSpaceScope("space-1", nil,
		func(ctx context.Context, serviceID, methodID string, payload []byte) ([]byte, error) {
			s.calls.Add(1)
			return rpc.Call(ctx, serviceID, methodID, payload)
		}))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = server.ServeListener(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	// Isolate the commands from the configuration of the host.
	s.env = []string{
		"HOME=" + t.TempDir(),
		"PATH=/usr/bin:/bin",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.com", "GIT_AUTHOR_DATE=1700000100 +0200",
		"GIT_COMMITTER_NAME=Bob", "GIT_COMMITTER_EMAIL=bob@example.com", "GIT_COMMITTER_DATE=1700000200 -0700",
		"SPACEWAVE_GIT_SOCKET=" + s.socket,
		"SPACEWAVE_REAL_GIT=/nonexistent/git",
	}
	return s
}

// write writes a file of the checkout.
func (s *sandbox) write(name, content string) {
	s.t.Helper()
	file := filepath.Join(s.dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// read returns a file of the checkout, or "<missing>".
func (s *sandbox) read(name string) string {
	s.t.Helper()
	content, err := os.ReadFile(filepath.Join(s.dir, name))
	if os.IsNotExist(err) {
		return "<missing>"
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return string(content)
}

// remove deletes a file of the checkout.
func (s *sandbox) remove(name string) {
	s.t.Helper()
	if err := os.RemoveAll(filepath.Join(s.dir, name)); err != nil {
		s.t.Fatal(err)
	}
}

// run runs a command and returns its exit code and output.
func (s *sandbox) run(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = git_cli.Run(s.t.Context(), &git_cli.Env{
		Args: args, Dir: s.dir, Environ: s.env, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
	})
	return code, out.String(), errOut.String()
}

// git runs a command that has to succeed and returns its standard output.
func (s *sandbox) git(args ...string) string {
	s.t.Helper()
	code, stdout, stderr := s.run(args...)
	if code != 0 {
		s.t.Fatalf("git %s: exit %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), code, stdout, stderr)
	}
	return stdout
}

// refuses runs a command that has to fail with a code and a message.
func (s *sandbox) refuses(code int, message string, args ...string) {
	s.t.Helper()
	got, stdout, stderr := s.run(args...)
	if got != code || !strings.Contains(stdout+stderr, message) {
		s.t.Fatalf("git %s: exit %d, want %d and %q\nstdout: %s\nstderr: %s", strings.Join(args, " "), got, code, message, stdout, stderr)
	}
}

// expect compares the standard output of a command.
func (s *sandbox) expect(want string, args ...string) {
	s.t.Helper()
	if got := s.git(args...); got != want {
		s.t.Fatalf("git %s:\n got: %q\nwant: %q", strings.Join(args, " "), got, want)
	}
}

// stored calls cb with a commit read from the World and its files.
func (s *sandbox) stored(hash string) (*object.Commit, map[string]string) {
	s.t.Helper()
	var commit *object.Commit
	files := make(map[string]string)
	_, _, err := git_world.AccessWorldObjectRepo(s.t.Context(), s.WS, git_testbed.RepoKey, false, nil, nil, nil, func(repo *git.Repository) error {
		// Read the commit and each of its files.
		var err error
		commit, err = repo.CommitObject(plumbing.NewHash(hash))
		if err != nil {
			return err
		}
		iter, err := commit.Files()
		if err != nil {
			return err
		}
		return iter.ForEach(func(file *object.File) error {
			reader, err := file.Reader()
			if err != nil {
				return err
			}
			defer reader.Close()
			content, err := io.ReadAll(reader)
			files[file.Name] = file.Mode.String() + " " + string(content)
			return err
		})
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return commit, files
}

// TestEditCommitLog edits files and commits them through the RPCs, and reads the
// commit back from the World.
func TestEditCommitLog(t *testing.T) {
	// A fresh checkout is clean.
	s := newSandbox(t, demoFiles)
	first := s.Head.String()
	s.expect("", "status", "--porcelain")
	s.expect("On branch master\nnothing to commit, working tree clean\n", "status")
	s.expect(first+"\n", "rev-parse", "HEAD")
	s.expect("master\n", "rev-parse", "--abbrev-ref", "HEAD")

	// Edit, add, delete and make executable.
	s.write("README.md", "# Demo\n\none\n2\nthree\n")
	s.write("docs/new file.txt", "new\n")
	s.write("docs/more.txt", "more\n")
	s.write("debug.log", "ignored\n")
	s.write("build/out", "ignored\n")
	s.remove("src/lib/old.txt")
	if err := os.Chmod(filepath.Join(s.dir, "src/main.go"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.expect(" M README.md\n D src/lib/old.txt\n M src/main.go\n?? docs/\n", "status", "--porcelain")
	s.expect(" M README.md\x00 D src/lib/old.txt\x00 M src/main.go\x00?? docs/more.txt\x00?? docs/new file.txt\x00", "status", "-z", "-uall")
	s.expect("README.md\nsrc/lib/old.txt\nsrc/main.go\n", "diff", "--name-only")
	patch := s.git("diff", "README.md")
	for _, want := range []string{"diff --git a/README.md b/README.md\n", "\n@@ -1,5 +1,5 @@\n", "\n-two\n+2\n three\n"} {
		if !strings.Contains(patch, want) {
			t.Fatalf("diff misses %q:\n%s", want, patch)
		}
	}

	// Stage a part, then the rest.
	s.git("add", "README.md")
	s.expect("M  README.md\n D src/lib/old.txt\n M src/main.go\n?? docs/\n", "status", "-s")
	s.write("README.md", "# Demo\n\none\n2\n3\n")
	s.expect("MM README.md\n", "status", "-s", "-uno", "README.md")
	s.expect("1\t1\tREADME.md\n", "diff", "--cached", "--numstat")
	s.expect("2\t2\tREADME.md\n", "diff", "--numstat", "HEAD", "--", "README.md")
	s.git("add", "-A")
	s.expect("M  README.md\nA  docs/more.txt\nA  \"docs/new file.txt\"\nD  src/lib/old.txt\nM  src/main.go\n", "status", "--porcelain")
	s.expect("", "diff")

	// Commit.
	out := s.git("commit", "-s", "-m", "change files", "-m", "body")
	hash := strings.TrimSpace(s.git("rev-parse", "HEAD"))
	if want := "[master " + hash[:7] + "] change files\n 5 files changed, 4 insertions(+), 3 deletions(-)\n"; !strings.HasPrefix(out, want) {
		t.Fatalf("commit printed %q, want %q", out, want)
	}
	s.expect("", "status", "--porcelain")
	s.expect(hash[:7]+" change files\n"+first[:7]+" initial commit\n", "log", "--oneline")
	s.expect(hash+":1700000200\n", "-c", "log.showsignature=false", "log", "-1", "--format=%H:%ct")
	s.expect("Ada <ada@example.com> 2023-11-15T00:15:00+02:00\nBob 1700000200\n", "log", "-n1", "--format=%an <%ae> %aI%n%cn %ct")

	// The World holds the commit with its files.
	commit, files := s.stored(hash)
	if want := "change files\n\nbody\n\nSigned-off-by: Bob <bob@example.com>"; strings.TrimSpace(commit.Message) != want {
		t.Fatalf("stored message %q, want %q", commit.Message, want)
	}
	if len(commit.ParentHashes) != 1 || commit.ParentHashes[0] != s.Head {
		t.Fatalf("stored parents %v, want %s", commit.ParentHashes, first)
	}
	if got := files["README.md"]; got != "0100644 # Demo\n\none\n2\n3\n" {
		t.Fatalf("stored README.md %q", got)
	}
	if got := files["src/main.go"]; !strings.HasPrefix(got, "0100755 ") {
		t.Fatalf("stored src/main.go %q", got)
	}
	if _, ok := files["src/lib/old.txt"]; ok || files["docs/new file.txt"] != "0100644 new\n" {
		t.Fatalf("stored files %v", files)
	}

	// There is nothing more to commit.
	s.refuses(1, "nothing to commit, working tree clean", "commit", "-m", "again")
	s.git("commit", "--allow-empty", "-q", "-m", "empty")
	s.expect("empty\n", "log", "-1", "--format=%s")
}

// TestAddErrors checks the paths that git add refuses.
func TestAddErrors(t *testing.T) {
	// Refuse what is missing, ignored or outside.
	s := newSandbox(t, demoFiles)
	s.write("debug.log", "ignored\n")
	s.refuses(128, "pathspec 'missing' did not match any files", "add", "missing")
	s.refuses(1, "ignored by one of your .gitignore files:\ndebug.log", "add", "debug.log")
	s.refuses(128, "is outside repository", "add", "../x")
	s.git("add", "README.md")
	s.git("add", "-f", "debug.log")
	s.expect("A  debug.log\n", "status", "--porcelain")

	// Unstage it again.
	s.git("reset", "-q", "HEAD", "--", "debug.log")
	s.expect("", "status", "--porcelain")
	s.refuses(1, "not supported in a Spacewave checkout", "commit", "--amend", "-m", "x")
	s.refuses(1, "git merge is not supported", "merge", "x")
	s.refuses(1, "no other git is installed", "blame", "README.md")
}

// TestManyPathsShareCalls names many unchanged files, as a shell does for a
// wildcard, and checks that the calls do not grow with them.
func TestManyPathsShareCalls(t *testing.T) {
	// Commit the files.
	files := make(map[string]string)
	var names []string
	for i := range 200 {
		name := fmt.Sprintf("dir%d/file%d.txt", i%7, i)
		files[name] = "content\n"
		names = append(names, name)
	}
	s := newSandbox(t, files)

	// Count the calls of each command for one path and for all of them.
	for _, command := range [][]string{{"add"}, {"restore"}} {
		start := s.calls.Load()
		s.git(slices.Concat(command, names[:1])...)
		one := s.calls.Load() - start
		s.git(slices.Concat(command, names)...)
		if all := s.calls.Load() - start - one; all > one+1 {
			t.Errorf("git %s: %d calls for %d paths, %d for one", command[0], all, len(names), one)
		}
	}

	// Name the first missing path among the others.
	s.refuses(128, "pathspec 'missing-1' did not match any files", slices.Concat([]string{"add"}, names, []string{"missing-1", "missing-2"})...)
	s.refuses(1, "pathspec 'missing-1' did not match any file(s) known to git",
		slices.Concat([]string{"restore"}, names, []string{"missing-1", "missing-2"})...)
	s.refuses(128, "pathspec '*.none' did not match any files", "add", "dir1", "*.none")
	s.git("add", "dir1", "dir2/*.txt", ":/")
}

// TestReplaceFileWithDirectory stages a file that becomes a directory and a
// directory that becomes a symlink.
func TestReplaceFileWithDirectory(t *testing.T) {
	s := newSandbox(t, demoFiles)
	s.remove("run.sh")
	s.write("run.sh/inner", "inner\n")
	s.remove("src/lib")
	if err := os.Symlink("../docs", filepath.Join(s.dir, "src/lib")); err != nil {
		t.Fatal(err)
	}

	// Like Git, the short list leaves out a directory in place of a tracked file.
	s.expect(" D run.sh\n D src/lib/lib.go\n D src/lib/old.txt\n?? src/lib\n", "status", "--porcelain")
	s.expect(" D run.sh\n?? run.sh/inner\n", "status", "--porcelain", "-uall", "run.sh")
	s.git("add", ".")
	s.git("commit", "-q", "-m", "replace")
	s.expect("", "status", "--porcelain")
	_, files := s.stored(strings.TrimSpace(s.git("rev-parse", "HEAD")))
	if files["src/lib"] != "0120000 ../docs" || files["run.sh/inner"] == "" || files["run.sh"] != "" {
		t.Fatalf("stored files %v", files)
	}

	// Going back restores the file and the directory.
	s.git("checkout", "-q", "-b", "back", "HEAD~1")
	if s.read("run.sh") != demoFiles["run.sh"] || s.read("src/lib/lib.go") != demoFiles["src/lib/lib.go"] {
		t.Fatal("checkout did not restore the files")
	}
	s.expect("", "status", "--porcelain")
}

// TestHooks runs the hooks of a commit in the checkout.
func TestHooks(t *testing.T) {
	// Reject a commit in the pre-commit hook.
	s := newSandbox(t, demoFiles)
	hook := func(name, body string) {
		s.write(".githooks/"+name, "#!/bin/sh\n"+body+"\n")
		if err := os.Chmod(filepath.Join(s.dir, ".githooks", name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(args ...string) []string {
		return slices.Concat([]string{"-c", "core.hooksPath=.githooks", "commit"}, args)
	}
	s.write("README.md", "changed\n")
	hook("pre-commit", "echo checking >&2; test ! -e reject")
	s.write("reject", "")
	s.refuses(1, "checking", commit("-am", "rejected")...)
	s.expect(s.Head.String()+"\n", "rev-parse", "HEAD")

	// Skip it on request, and let the message hooks edit the message.
	hook("commit-msg", "echo 'Reviewed-by: hook' >> \"$1\"")
	hook("post-commit", "pwd > posted")
	s.git(commit("--no-verify", "-am", "unverified")...)
	s.expect("unverified\n\n", "log", "-1", "--format=%B")
	s.remove("reject")
	s.write("README.md", "changed again\n")
	s.git(commit("-am", "verified")...)
	s.expect("verified\nReviewed-by: hook\n\n", "log", "-1", "--format=%B")
	if got := strings.TrimSpace(s.read("posted")); got != s.dir {
		t.Fatalf("post-commit ran in %q, want %q", got, s.dir)
	}
}

// TestBranchCheckout moves between branches without losing changes.
func TestBranchCheckout(t *testing.T) {
	// Commit on a new branch.
	s := newSandbox(t, demoFiles)
	s.git("checkout", "-b", "feature")
	s.expect("feature\n", "branch", "--show-current")
	s.write("README.md", "feature\n")
	s.write("feature/only.txt", "only\n")
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "feature")
	s.git("switch", "master")
	s.expect("  feature\n* master\n", "branch")
	if s.read("README.md") != demoFiles["README.md"] || s.read("feature/only.txt") != "<missing>" {
		t.Fatal("switch did not restore the files")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "feature")); !os.IsNotExist(err) {
		t.Fatalf("switch left the empty directory: %v", err)
	}
	s.expect("", "status", "--porcelain")
	s.expect("README.md\nfeature/only.txt\n", "diff", "--name-only", "master..feature")

	// Refuse to overwrite a change, an untracked file and a staged file.
	s.write("README.md", "mine\n")
	s.refuses(1, "local changes to the following files would be overwritten by checkout:\n\tREADME.md", "checkout", "feature")
	s.git("add", "README.md")
	s.refuses(1, "README.md", "checkout", "feature")
	s.git("restore", "--staged", "README.md")
	s.expect(" M README.md\n", "status", "--porcelain")
	s.git("restore", "README.md")
	s.write("feature/only.txt", "untracked\n")
	s.refuses(1, "untracked working tree files would be overwritten by checkout:\n\tfeature/only.txt", "checkout", "feature")
	s.remove("feature")
	s.expect("master\n", "branch", "--show-current")

	// Keep a change to a file that both branches share.
	s.write("run.sh", "mine\n")
	s.git("checkout", "feature")
	s.expect(" M run.sh\n", "status", "-s")
	if s.read("run.sh") != "mine\n" || s.read("README.md") != "feature\n" {
		t.Fatal("checkout did not keep the change")
	}

	// Force discards it.
	s.git("checkout", "-f", "master")
	s.expect("", "status", "--porcelain")

	// Restore single files, from the index and from another branch.
	s.write("src/main.go", "broken\n")
	s.git("checkout", "--", "src")
	s.git("checkout", "feature", "--", "README.md")
	s.expect("M  README.md\n", "status", "--porcelain")
	s.git("checkout", "-f")
	s.expect("", "status", "--porcelain")

	// Detach HEAD, and delete the branch.
	s.git("checkout", "-q", "--detach", "feature")
	s.expect("HEAD\n", "rev-parse", "--abbrev-ref", "HEAD")
	s.git("checkout", "-q", "master")
	s.refuses(1, "not fully merged", "branch", "-d", "feature")
	s.refuses(1, "cannot delete branch 'master'", "branch", "-D", "master")
	s.git("branch", "-D", "feature")
	s.expect("* master\n", "branch")
	s.refuses(1, "did not match any file(s) known to git", "checkout", "feature")
}

// TestDeleteBranchOnUnbornBranch checks that branch -d keeps a branch when HEAD
// has no commit that could contain it.
func TestDeleteBranchOnUnbornBranch(t *testing.T) {
	// Move HEAD of the worktree to a branch without commits.
	s := newSandbox(t, demoFiles)
	s.git("branch", "other")
	err := git_world.AccessWorldObjectRepoWithIndex(t.Context(), s.WS, git_testbed.RepoKey, git_testbed.WorktreeKey, true, func(repo *git.Repository) error {
		return repo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, "refs/heads/unborn"))
	})
	if err != nil {
		t.Fatal(err)
	}

	// Only force deletes the branch.
	s.refuses(1, "error: the branch 'other' is not fully merged", "branch", "-d", "other")
	s.expect("  master\n  other\n", "branch")
	s.git("branch", "-D", "other")
	s.expect("  master\n", "branch")
}

// TestPostCheckoutHook checks that a failing hook does not fail the checkout it
// follows.
func TestPostCheckoutHook(t *testing.T) {
	// Install a hook that fails.
	s := newSandbox(t, demoFiles)
	s.write(".githooks/post-checkout", "#!/bin/sh\nexit 3\n")
	if err := os.Chmod(filepath.Join(s.dir, ".githooks/post-checkout"), 0o755); err != nil {
		t.Fatal(err)
	}

	// The command warns and has moved HEAD.
	s.refuses(0, "warning: the post-checkout hook failed", "-c", "core.hooksPath=.githooks", "checkout", "-b", "next")
	s.expect("next\n", "branch", "--show-current")
}

// TestLargeContent stages and checks out more than one message can hold.
func TestLargeContent(t *testing.T) {
	// Commit three files of 6 MB each.
	s := newSandbox(t, demoFiles)
	s.git("checkout", "-q", "-b", "large")
	content := strings.Repeat("0123456789abcde\n", 6<<20/16)
	for _, name := range []string{"a", "b", "c"} {
		s.write(name, name+content)
	}
	s.git("add", ".")
	s.git("commit", "-q", "-m", "large")

	// Check them out again.
	s.git("checkout", "-q", "master")
	s.git("checkout", "-q", "large")
	for _, name := range []string{"a", "b", "c"} {
		if s.read(name) != name+content {
			t.Fatalf("%s differs after the checkout", name)
		}
	}
	s.expect("", "status", "--porcelain")
	s.write("d", strings.Repeat("x", 9<<20))
	s.refuses(1, "larger than the 8 MiB", "add", "d")
}
