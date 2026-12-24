package git_cli_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// overlayDirVar names the scratch directory of the overlay test in the process
// that runs in its own user namespace.
const overlayDirVar = "SPACEWAVE_GIT_TEST_OVERLAY"

// TestOverlayScan commits from a checkout that is an overlay mount, reading only
// the upper directory.
//
// An overlay mount takes a user namespace, so the test runs itself again in one.
// The first process keeps serving the Git RPCs.
func TestOverlayScan(t *testing.T) {
	// Run the commands in the second process.
	if dir := os.Getenv(overlayDirVar); dir != "" {
		runOverlayScan(t, dir)
		return
	}

	// Prepare the lower layer with one file that differs from the index. Only a
	// scan of the lower layer can see that.
	s := newSandbox(t, demoFiles)
	s.write("run.sh", "#!/bin/sh\necho lower differs\n")
	dir, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// Start the second process in new user and mount namespaces.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOverlayScan$", "-test.v")
	cmd.Env = append(s.env, overlayDirVar+"="+dir, "SPACEWAVE_GIT_TEST_LOWER="+s.dir, "SPACEWAVE_GIT_TEST_HEAD="+s.Head.String())
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	if strings.Contains(string(out), "--- SKIP") {
		t.Skipf("no overlay mounts for users on this host:\n%s", out)
	}
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)

	// The commit is in the World.
	_, files := s.stored(strings.TrimSpace(s.git("rev-parse", "HEAD")))
	if files["README.md"] != "0100644 upper\n" || files["src/new.go"] != "0100644 package main\n" || files["src/lib/lib.go"] != "" {
		t.Fatalf("stored files %v", files)
	}
	if files["run.sh"] != "0100755 "+demoFiles["run.sh"] {
		t.Fatalf("the commit took run.sh from the lower layer: %q", files["run.sh"])
	}
}

// runOverlayScan mounts the overlay and runs the commands in it.
func runOverlayScan(t *testing.T, dir string) {
	// Mount the overlay on a file system of its own.
	if err := unix.Mount("tmpfs", dir, "tmpfs", 0, ""); err != nil {
		t.Skipf("mount tmpfs: %v", err)
	}
	upper, merged := filepath.Join(dir, "upper"), filepath.Join(dir, "merged")
	for _, name := range []string{upper, filepath.Join(dir, "work"), merged} {
		if err := os.Mkdir(name, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	options := "userxattr,lowerdir=" + os.Getenv("SPACEWAVE_GIT_TEST_LOWER") + ",upperdir=" + upper + ",workdir=" + filepath.Join(dir, "work")
	if err := unix.Mount("overlay", merged, "overlay", 0, options); err != nil {
		t.Skipf("mount overlay: %v", err)
	}
	defer func() { _ = unix.Unmount(merged, unix.MNT_DETACH) }()

	// Without the variable every file is compared, which finds the difference in
	// the lower layer. With it only the upper directory is read.
	s := &sandbox{t: t, dir: merged, env: os.Environ()}
	s.expect(" M run.sh\n", "status", "--porcelain")
	s.env = append(s.env, "SPACEWAVE_GIT_UPPERDIR=auto", "SPACEWAVE_GIT_LOWER="+os.Getenv("SPACEWAVE_GIT_TEST_HEAD"))
	s.expect("", "status", "--porcelain")

	// Change a file, add some, and replace a directory, which hides the files
	// below it.
	s.write("README.md", "upper\n")
	s.write("src/new.go", "package main\n")
	s.write("docs/a", "a\n")
	s.write("debug.log", "ignored\n")
	s.write("build/out", "ignored\n")
	s.remove("src/lib")
	s.write("src/lib/other.go", "package lib\n")
	s.expect(" M README.md\n D src/lib/lib.go\n D src/lib/old.txt\n?? docs/\n?? src/lib/other.go\n?? src/new.go\n", "status", "--porcelain")
	s.expect("README.md\nsrc/lib/lib.go\nsrc/lib/old.txt\n", "diff", "--name-only")
	s.expect(" D src/lib/lib.go\n D src/lib/old.txt\n?? src/lib/other.go\n?? src/new.go\n", "status", "--porcelain", "-uall", "src")

	// Commit. The upper directory still holds the files, and they are clean.
	s.git("add", "-A")
	s.git("commit", "-q", "-m", "upper")
	s.expect("", "status", "--porcelain")

	// Restore a file whose version in the index is not the one below.
	s.remove("README.md")
	s.expect(" D README.md\n", "status", "--porcelain")
	s.git("checkout", "--", "README.md")
	s.expect("", "status", "--porcelain")

	// Bring back the first commit. The files below that it needs show again.
	s.git("checkout", "-q", "-b", "first", "HEAD~1")
	s.expect("", "status", "--porcelain")
	if s.read("src/lib/lib.go") != demoFiles["src/lib/lib.go"] || s.read("README.md") != demoFiles["README.md"] {
		t.Fatal("checkout did not restore the files")
	}
	s.git("checkout", "-q", "master")
	s.expect("", "status", "--porcelain")
}
