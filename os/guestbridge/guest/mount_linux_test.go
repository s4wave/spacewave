//go:build linux

package guest

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v6/osfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	sandbox_command "github.com/s4wave/spacewave/forge/sandbox/command"
	"github.com/s4wave/spacewave/os/guestbridge"
	"github.com/s4wave/spacewave/os/guestbridge/host"
	"golang.org/x/sys/unix"
)

// requireFUSE skips a test on a machine that cannot make a FUSE mount.
func requireFUSE(t *testing.T) {
	// An unprivileged FUSE mount needs the device and the setuid helper.
	t.Helper()
	if f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0); err != nil {
		t.Skipf("no usable /dev/fuse: %v", err)
	} else {
		_ = f.Close()
	}
	if _, err := exec.LookPath("fusermount3"); err != nil && os.Geteuid() != 0 {
		t.Skip("no fusermount3")
	}
}

// connectMountGuest connects a host client to a guest server in this process and
// closes both when the test ends.
func connectMountGuest(t *testing.T) *host.Client {
	// Serve the guest end of an in-memory connection.
	t.Helper()
	hostConn, guestConn := net.Pipe()
	serveCtx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = NewServer(nil, nil).ServeRWC(serveCtx, guestConn)
	}()
	t.Cleanup(func() {
		cancel()
		_ = guestConn.Close()
		<-served
	})

	// Connect the host end.
	client, err := host.NewClient(t.Context(), hostConn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// TestMountKernel mounts a tree through the real kernel and checks that another
// process reads it, that writes to it fail, and that it is gone after the host
// closes it.
func TestMountKernel(t *testing.T) {
	// Connect a host to a guest that mounts with FUSE.
	requireFUSE(t)
	ctx := t.Context()
	client := connectMountGuest(t)

	// Mount a host directory at a path that does not exist yet.
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "main.js"), []byte("build 1"), 0o644); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	bfs, err := osfs.FromRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "srv", "app")
	mount, err := client.MountUnixFS(ctx, target, unixfs_billy.NewBillyFSCursor(bfs, ""), true)
	if err != nil {
		t.Fatalf("MountUnixFS: %v", err)
	}
	if !isMountpoint(target) {
		t.Fatalf("%s is not a mountpoint", target)
	}

	// Read it from another process, as the sandboxed app would.
	readCtx, cancelRead := context.WithTimeout(ctx, 20*time.Second)
	defer cancelRead()
	out, err := exec.CommandContext(readCtx, "cat", filepath.Join(target, "main.js")).CombinedOutput()
	if err != nil || string(out) != "build 1" {
		t.Fatalf("cat = %q, %v, want build 1", out, err)
	}

	// The kernel refuses writes.
	if err := os.WriteFile(filepath.Join(target, "main.js"), []byte("tampered"), 0o644); err == nil {
		t.Fatal("wrote through a read-only mount")
	}
	if err := os.WriteFile(filepath.Join(target, "new"), nil, 0o644); err == nil {
		t.Fatal("created a file in a read-only mount")
	}

	// Closing the mount leaves an empty directory even while a file is open.
	// Open it without os.Open, which polls the file from inside the Go scheduler
	// and can stop this process from answering that poll.
	held, err := unix.Open(filepath.Join(target, "main.js"), unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(held) //nolint:errcheck
	mount.Close()
	deadline := time.Now().Add(10 * time.Second)
	for isMountpoint(target) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still mounted", target)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
		t.Fatalf("ReadDir after close = %v, %v, want an empty directory", entries, err)
	}
}

// commandInMountTarget names the variable that gives the child process of
// TestExecInsideMount its mountpoint.
const commandInMountTarget = "SPACEWAVE_TEST_MOUNT_TARGET"

// TestExecInsideMount runs a program of a mounted tree, in a directory of that
// tree, on a guest with one CPU. The guest answers the kernel for both.
func TestExecInsideMount(t *testing.T) {
	// Serve the mount in a child process, which a deadlock stops entirely.
	requireFUSE(t)
	if target := os.Getenv(commandInMountTarget); target != "" {
		execInsideMount(t, target)
		return
	}
	target := filepath.Join(t.TempDir(), "srv")
	cmd := exec.Command(os.Args[0], "-test.run=^TestExecInsideMount$", "-test.v") //nolint:gosec // this test binary
	cmd.Env = append(os.Environ(), "GOMAXPROCS=1", commandInMountTarget+"="+target)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Abort the mount of a child that hangs, because not even a kill ends it.
	hung := time.AfterFunc(20*time.Second, func() { abortFUSE(target); _ = cmd.Process.Kill() })
	err := cmd.Wait()
	if !hung.Stop() {
		t.Fatalf("the guest stopped while it started the command:\n%s", out.Bytes())
	}
	if err != nil {
		t.Fatalf("%v:\n%s", err, out.Bytes())
	}
}

// execInsideMount mounts a tree at target and runs its program in its directory.
func execInsideMount(t *testing.T, target string) {
	// Mount a tree that holds a program in a directory.
	src := t.TempDir()
	if err := os.Mkdir(filepath.Join(src, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "app", "run"), []byte("#!/bin/sh\npwd; echo \"$@\"\n"), 0o755); err != nil { //nolint:gosec // the test runs it
		t.Fatal(err)
	}
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	bfs, err := osfs.FromRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	client := connectMountGuest(t)
	mount, err := client.MountUnixFS(t.Context(), target, unixfs_billy.NewBillyFSCursor(bfs, ""), true)
	if err != nil {
		t.Fatal(err)
	}
	defer mount.Close()

	// Run the program by its path in the directory.
	var stdout, stderr bytes.Buffer
	dir := filepath.Join(target, "app")
	code, err := client.Exec(t.Context(), &guestbridge.ExecRequest{
		Argv:    []string{"./run", "one", "two"},
		Workdir: dir,
	}, &stdout, &stderr)
	if want := dir + "\none two\n"; err != nil || code != 0 || stdout.String() != want {
		t.Fatalf("Exec = %d, %v, stdout %q, stderr %q, want stdout %q", code, err, stdout.String(), stderr.String(), want)
	}

	// A command whose program or directory the tree lacks fails to start. The
	// kernel asks this process about each missing name.
	commands, err := client.OpenCommands(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	shell := []string{"/bin/sh", "-c", "true"}
	for i, tc := range []struct {
		argv []string
		dir  string
	}{
		{argv: []string{"./absent"}, dir: dir},
		{argv: shell, dir: filepath.Join(target, "missing")},
		{argv: shell, dir: filepath.Join(target, "missing", "nested")},
		{argv: shell, dir: filepath.Join(dir, "run", "nested")},
		{argv: []string{filepath.Join(target, "missing")}},
		{argv: []string{filepath.Join(target, "missing", "run")}},
	} {
		// Exec checks the directory before it starts a child. StartCommand sets
		// process attributes, with which Go leaves that check to the child.
		t.Logf("start %q in %q", tc.argv, tc.dir)
		if _, err := commands.StartCommand(t.Context(), &sandbox_command.StartCommandRequest{
			CommandId: "missing-" + strconv.Itoa(i),
			Argv:      tc.argv,
			Workdir:   tc.dir,
		}); err == nil {
			t.Errorf("StartCommand started %q in %q", tc.argv, tc.dir)
		}
		if _, err := client.Exec(t.Context(), &guestbridge.ExecRequest{Argv: tc.argv, Workdir: tc.dir}, &stdout, &stderr); err == nil {
			t.Errorf("Exec started %q in %q", tc.argv, tc.dir)
		}
	}
}

// abortFUSE fails every request on the FUSE mount at target and detaches it.
func abortFUSE(target string) {
	// Find the mount's device, whose minor number names its connection.
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return
	}
	for line := range strings.Lines(string(mounts)) {
		fields := strings.Fields(line)
		if len(fields) < 5 || fields[4] != target {
			continue
		}
		if _, minor, ok := strings.Cut(fields[2], ":"); ok {
			_ = os.WriteFile("/sys/fs/fuse/connections/"+minor+"/abort", []byte("1"), 0o200)
		}
	}

	// Detach what the aborted connection left behind.
	_ = exec.Command("fusermount3", "-u", "-z", "--", target).Run() //nolint:gosec // the test's own directory
}
