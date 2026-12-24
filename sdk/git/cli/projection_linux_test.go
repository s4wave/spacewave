package git_cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestProjectedGitDir uses this command and the real Git on the same checkout,
// with .git mounted as a sandbox mounts it. It then builds a Go program with
// this command as the only git.
func TestProjectedGitDir(t *testing.T) {
	// Replace the .git of the test with the projected one.
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	s := newSandbox(t, map[string]string{
		"go.mod":     "module example.com/demo\n\ngo 1.22\n",
		"main.go":    "package main\n\nfunc main() {}\n",
		".gitignore": "/demo\n",
	})
	s.remove(".git")
	if err := os.Mkdir(filepath.Join(s.dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	s.MountDotGit(t, filepath.Join(s.dir, ".git"))

	// Commit with this command.
	s.write("main.go", "package main\n\nfunc main() { println(1) }\n")
	s.write("extra.go", "package main\n")
	s.git("add", ".")
	s.git("commit", "-q", "-m", "second")
	hash := s.git("rev-parse", "HEAD")

	// The real Git sees the same commit, and a clean checkout.
	real := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), realGit, append([]string{"-c", "safe.directory=*"}, args...)...)
		cmd.Dir = s.dir
		cmd.Env = append(s.env, "GIT_OPTIONAL_LOCKS=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("real git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	if got := real("rev-parse", "HEAD"); got != hash {
		t.Fatalf("real git is at %s, want %s", got, hash)
	}
	if got := real("status", "--porcelain"); got != "" {
		t.Fatalf("real git status: %q", got)
	}
	real("fsck", "--strict")

	// Both print the same status and patch, and this command hands over what it
	// does not implement.
	s.write("main.go", "package main\n\nfunc main() { println(2) }\n")
	s.write("new.txt", "new\n")
	s.expect(real("status", "--porcelain"), "status", "--porcelain")
	s.expect(real("diff", "--full-index", "--no-color"), "diff")
	s.expect(real("diff", "--stat"), "diff", "--stat")
	s.expect(real("log"), "log")
	s.env = append(s.env, "SPACEWAVE_REAL_GIT="+realGit)
	s.expect(real("ls-files", "-s"), "ls-files", "-s")

	// Without a connection the real Git answers the commands that read.
	s.env = append(s.env, "SPACEWAVE_GIT_SOCKET=", "SPACEWAVE_SOCKET_PATH=")
	s.expect(real("status", "--porcelain"), "status", "--porcelain")
	s.refuses(128, "read-only", "add", ".")

	// ripgrep recognizes the repository, so it honors the ignore file.
	s.write("demo", "ignored\n")
	if rg, err := exec.LookPath("rg"); err != nil {
		t.Log("ripgrep is not installed")
	} else {
		cmd := exec.CommandContext(t.Context(), rg, "--no-config", "--files", "--sort=path")
		cmd.Dir = s.dir
		cmd.Env = s.env
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "extra.go\ngo.mod\nmain.go\nnew.txt\n" {
			t.Fatalf("rg listed %q, %v", out, err)
		}
	}
	s.remove("demo")

	// Build with this command as the only git.
	bin := t.TempDir()
	if err := os.Symlink(os.Args[0], filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not installed")
	}
	build := func() string {
		t.Helper()
		target := filepath.Join(t.TempDir(), "demo")
		cmd := exec.CommandContext(t.Context(), goBin, "build", "-buildvcs=true", "-o", target, ".")
		cmd.Dir = s.dir
		cmd.Env = append(os.Environ(),
			"PATH="+bin, asGitVar+"=1", "GOWORK=off", "GOFLAGS=",
			"SPACEWAVE_GIT_SOCKET="+s.socket, "SPACEWAVE_REAL_GIT=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
		out, err := exec.CommandContext(t.Context(), goBin, "version", "-m", target).CombinedOutput()
		if err != nil {
			t.Fatalf("go version: %v\n%s", err, out)
		}
		return string(out)
	}
	if info := build(); !strings.Contains(info, "vcs.revision="+strings.TrimSpace(hash)) || !strings.Contains(info, "vcs.modified=true") {
		t.Fatalf("build info of a changed checkout:\n%s", info)
	}
	s.remove("new.txt")
	s.write("main.go", "package main\n\nfunc main() { println(1) }\n")
	if info := build(); !strings.Contains(info, "vcs.revision="+strings.TrimSpace(hash)) || !strings.Contains(info, "vcs.modified=false") {
		t.Fatalf("build info of a clean checkout:\n%s", info)
	}
}
