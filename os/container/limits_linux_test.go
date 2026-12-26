//go:build linux

package os_container

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_tar "github.com/s4wave/spacewave/db/unixfs/tar"
	"golang.org/x/sys/unix"
)

// limitsHelperEnv selects what TestLimitsHelper does in a child process.
const limitsHelperEnv = "SPACEWAVE_LIMITS_HELPER"

// TestLimitsHelper is the workload the tests in this file run in a child
// process. It does nothing in the test process itself.
func TestLimitsHelper(t *testing.T) {
	switch mode := os.Getenv(limitsHelperEnv); mode {
	default:
		runHelperMode(t, mode)
	case "burn":
		// Use one core until the CPU quota has been spent several times.
		for start := time.Now(); time.Since(start) < time.Second; {
		}
	case "alloc":
		// Touch far more memory than any limit these tests set.
		held := make([][]byte, 0, 512)
		for range 512 {
			held = append(held, bytes.Repeat([]byte{1}, 1<<20))
		}
		runtime.KeepAlive(held)
	case "tmpfs":
		// Require a writable tmpfs at /tmp.
		var st unix.Statfs_t
		if err := unix.Statfs("/tmp", &st); err != nil || st.Type != unix.TMPFS_MAGIC {
			t.Fatalf("statfs /tmp: type %#x, err %v, want tmpfs", st.Type, err)
		}
		if err := os.WriteFile("/tmp/scratch", []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	case "wait":
		// Report readiness, then block until killed.
		conn, err := net.Dial("unix", "/host/ready.sock")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, conn)
	case "readonly":
		// Write below the read-only tree but not to it, or undo that.
		if err := os.WriteFile("/work/cache/a.txt", []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("/work/a.txt", []byte("x"), 0o600); !errors.Is(err, unix.EROFS) {
			t.Fatalf("write to a read-only tree = %v", err)
		}
		if err := unix.Mount("", "/work", "", unix.MS_BIND|unix.MS_REMOUNT, ""); !errors.Is(err, unix.EPERM) {
			t.Fatalf("remount of a read-only tree = %v", err)
		}
	case "write":
		// Write a file whose server never answers.
		_ = os.WriteFile("/work/a.txt", []byte("x"), 0o600)
	case "hold":
		// Hold memory the kernel must free as this process dies, report
		// readiness, then block until the test closes stdin or kills it.
		held := bytes.Repeat([]byte{1}, 40<<20)
		_, _ = os.Stdout.WriteString("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		runtime.KeepAlive(held)
	}
}

// limitsHelper returns the command that runs TestLimitsHelper in mode inside cg.
func limitsHelper(cg *containerCgroup, mode string) *exec.Cmd {
	// Start the child inside cg rather than moving it there afterwards.
	cmd := exec.Command(os.Args[0], "-test.run=^TestLimitsHelper$") //nolint:gosec // this test binary
	cmd.Env = []string{limitsHelperEnv + "=" + mode}
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(cg.dir.Fd())}
	return cmd
}

// readCgroupStat returns the value of key in a flat keyed cgroup file.
func readCgroupStat(t *testing.T, path, key string) uint64 {
	// Read the file.
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// Find the line that starts with key.
	for line := range strings.Lines(string(raw)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name == key {
			n, err := strconv.ParseUint(value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Fatalf("%s has no %s", path, key)
	return 0
}

// TestContainerCgroupEnforcement verifies the kernel throttles a process past
// its CPU limit, kills one past its memory limit, and that remove ends a process
// that is still running. It needs permission to create cgroups.
func TestContainerCgroupEnforcement(t *testing.T) {
	// Create a cgroup with a tenth of a core and 64 MiB.
	if err := CheckCgroupLimits(); err != nil {
		t.Skip(err)
	}
	parent := filepath.Join(cgroupRoot, "spacewave-sandbox-test-enforce")
	t.Cleanup(func() { _ = os.Remove(parent) })
	cg, err := newContainerCgroup(parent, "box", 100, 64<<20)
	if err != nil {
		t.Fatal(err)
	}

	// Spend more CPU time than the quota allows.
	if err := limitsHelper(cg, "burn").Run(); err != nil {
		t.Fatalf("burn: %v", err)
	}
	if n := readCgroupStat(t, filepath.Join(cg.path, "cpu.stat"), "nr_throttled"); n == 0 {
		t.Fatal("the kernel never throttled a process past its CPU limit")
	}

	// Allocate more memory than the limit allows.
	if err := limitsHelper(cg, "alloc").Run(); err == nil {
		t.Fatal("a process allocated past its memory limit")
	}
	if n := readCgroupStat(t, filepath.Join(cg.path, "memory.events"), "oom_kill"); n == 0 {
		t.Fatal("the kernel never killed a process past its memory limit")
	}

	// Start a process that runs until its stdin closes.
	sleeper := limitsHelper(cg, "hold")
	stdin, err := sleeper.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := sleeper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}

	// Wait until it holds its memory.
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(stdout, make([]byte, len("ready"))); err != nil {
		t.Fatal(err)
	}

	// Remove the cgroup, which ends that process.
	if err := cg.remove(); err != nil {
		t.Fatalf("remove with a running process: %v", err)
	}
	if err := sleeper.Wait(); err == nil {
		t.Fatal("remove left the process running to a clean exit")
	}
	if _, err := os.Stat(cg.path); !os.IsNotExist(err) {
		t.Fatalf("cgroup after remove: %v, want not exist", err)
	}
}

// TestMountTmpfs verifies mountTmpfsTarget mounts a real tmpfs with the given size
// and mode, honors read-only, and leaves nothing behind once unmounted. It
// needs permission to create a mount namespace.
func TestMountTmpfs(t *testing.T) {
	// Keep the mounts in a namespace that ends with this locked thread.
	root := t.TempDir()
	runtime.LockOSThread()
	if err := enterPrivateMountNamespace(); err != nil {
		runtime.UnlockOSThread()
		t.Skip(err)
	}

	// Mount a bounded tmpfs.
	mounted, err := mountTmpfsTarget(root, "/tmp", 8<<20, false)
	if err != nil {
		t.Fatal(err)
	}
	target := mounted.target

	// Check what the kernel made.
	var st unix.Statfs_t
	if err := unix.Statfs(target, &st); err != nil {
		t.Fatal(err)
	}
	if size := st.Blocks * uint64(st.Bsize); st.Type != unix.TMPFS_MAGIC || size != 8<<20 { //nolint:gosec // a block size is positive
		t.Fatalf("type %#x size %d, want tmpfs of %d", st.Type, size, 8<<20)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if want := os.ModeDir | os.ModeSticky | 0o777; info.Mode() != want {
		t.Fatalf("mode = %v, want %v", info.Mode(), want)
	}

	// Refuse a file larger than the tmpfs.
	file := filepath.Join(target, "scratch")
	if err := os.WriteFile(file, make([]byte, 9<<20), 0o600); err == nil {
		t.Fatal("wrote past the tmpfs size")
	}

	// Unmount it, which drops its files.
	if err := mounted.unmount(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("file after unmount: %v, want not exist", err)
	}

	// Refuse writes to a read-only tmpfs.
	mounted, err = mountTmpfsTarget(root, "/tmp", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err == nil {
		t.Fatal("wrote to a read-only tmpfs")
	}
	if err := mounted.unmount(); err != nil {
		t.Fatal(err)
	}
}

// TestWaitCgroupEmptyWakes verifies the wait ends soon after the last process
// leaves, rather than at its timeout. Each round ends a process while the wait
// starts, to meet the change at a different point. It needs permission to create
// cgroups.
func TestWaitCgroupEmptyWakes(t *testing.T) {
	// Create a cgroup without limits.
	if err := CheckCgroupLimits(); err != nil {
		t.Skip(err)
	}
	parent := filepath.Join(cgroupRoot, "spacewave-sandbox-test-wait")
	t.Cleanup(func() { _ = os.Remove(parent) })
	cg, err := newContainerCgroup(parent, "box", 0, 0)
	if err != nil {
		t.Fatal(err)
	}

	for round := range 100 {
		// Kill a process at a slightly later moment in each round.
		cmd := limitsHelper(cg, "burn")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		killed := make(chan error, 1)
		go func() {
			// Spin, since a timer cannot wait for so short a time.
			for start := time.Now(); time.Since(start) < time.Duration(round)*2*time.Microsecond; {
			}

			// Kill the process and reap it.
			err := cmd.Process.Kill()
			_ = cmd.Wait()
			killed <- err
		}()

		// Wait for the cgroup to empty.
		start := time.Now()
		if err := waitCgroupEmpty(cg.path, 10*time.Second); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("round %d: waited %s for a process that was killed at once", round, took)
		}
		if err := <-killed; err != nil {
			t.Fatal(err)
		}
	}
	if err := cg.remove(); err != nil {
		t.Fatal(err)
	}
}

// shareHelper returns a directory that holds this test binary as helper.
func shareHelper(t *testing.T) string {
	// Copy the binary.
	t.Helper()
	host := t.TempDir()
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "helper"), self, 0o700); err != nil { //nolint:gosec // an executable
		t.Fatal(err)
	}
	return host
}

// newImageRoot returns an image root whose /tmp is a symlink to its own /etc.
func newImageRoot(t *testing.T) unixfs.FSCursor {
	// Write the image.
	t.Helper()
	var image bytes.Buffer
	tw := tar.NewWriter(&image)
	for _, hdr := range []*tar.Header{
		{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "tmp", Typeflag: tar.TypeSymlink, Linkname: "/etc", Mode: 0o777},
	} {
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	// Serve it.
	root, err := unixfs_tar.NewTarFSCursor(bytes.NewReader(image.Bytes()), int64(image.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// stuckCursor serves a tree whose writes never finish.
type stuckCursor struct {
	unixfs.FSCursor
	// writing is called by each write.
	writing func()
	// optimal is the size of a write worth buffering for.
	optimal int64
}

// GetProxyCursor returns the wrapped proxy.
func (c *stuckCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	proxy, err := c.FSCursor.GetProxyCursor(ctx)
	if proxy == nil || err != nil {
		return nil, err
	}
	return &stuckCursor{FSCursor: proxy, writing: c.writing, optimal: c.optimal}, nil
}

// GetCursorOps returns the wrapped operations.
func (c *stuckCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	ops, err := c.FSCursor.GetCursorOps(ctx)
	if ops == nil || err != nil {
		return nil, err
	}
	return &stuckOps{FSCursorOps: ops, cursor: c}, nil
}

// stuckOps are the operations of a stuckCursor.
type stuckOps struct {
	unixfs.FSCursorOps
	// cursor is the one these belong to.
	cursor *stuckCursor
}

// Lookup returns the wrapped child.
func (o *stuckOps) Lookup(ctx context.Context, name string) (unixfs.FSCursor, error) {
	child, err := o.FSCursorOps.Lookup(ctx, name)
	if err != nil {
		return nil, err
	}
	return &stuckCursor{FSCursor: child, writing: o.cursor.writing, optimal: o.cursor.optimal}, nil
}

// GetOptimalWriteSize returns the size the test chose. With zero, every write
// reaches WriteAt at once.
func (o *stuckOps) GetOptimalWriteSize(context.Context) (int64, error) { return o.cursor.optimal, nil }

// WriteAt waits until the server gives up.
func (o *stuckOps) WriteAt(ctx context.Context, _ int64, _ []byte, _ time.Time) error {
	o.cursor.writing()
	<-ctx.Done()
	return ctx.Err()
}

// TestStopWithStuckServer stops a container whose program wrote to a mount that
// never stores anything. A killed program keeps waiting for such a write, and so
// does the unmount for bytes the server still holds, so only disconnecting the
// mount ends the container. It needs root and /dev/s4fs.
func TestStopWithStuckServer(t *testing.T) {
	needContainers(t)
	stall := stopStall
	stopStall = 3 * time.Second
	defer func() { stopStall = stall }()
	for _, tc := range []struct {
		name    string
		optimal int64
	}{{"write waits", 0}, {"write is buffered", 1 << 20}} {
		t.Run(tc.name, func(t *testing.T) {
			// Serve a tree whose first write asks for the stop.
			work, _, err := NewWritableRootCursor(newImageRoot(t), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer work.Release()
			ctx, stop := context.WithCancel(t.Context())
			defer stop()

			// Write to it.
			spec := &ContainerSpec{
				Name:       "stuck",
				Image:      "test://empty",
				Entrypoint: []string{"/host/helper", "-test.run=^TestLimitsHelper$"},
				Env:        []string{limitsHelperEnv + "=write"},
				Mounts: []MountSpec{
					{Source: shareHelper(t), Target: "/host"},
					{Cursor: &stuckCursor{FSCursor: work, writing: stop, optimal: tc.optimal}, Target: "/work"},
				},
			}
			start := time.Now()
			res, err := RunInNamespaceWithOptions(ctx, spec, newImageRoot(t), nil, filepath.Join(t.TempDir(), "root"))
			if ctx.Err() == nil {
				t.Fatalf("nothing was written: %v, output: %s", err, res.Output)
			}

			// Require the program and the mounts to be gone, and the loss told.
			if c := res.Cleanup; !c.RuntimeStopped || !c.UnmountedRoot || c.Error != "" || !strings.Contains(c.LostWrites, "/work") {
				t.Fatalf("cleanup = %+v", c)
			}
			if took := time.Since(start); took > 20*time.Second {
				t.Fatalf("the stop took %s", took)
			}
		})
	}
}

// TestRunInNamespaceLimits runs whole containers over s4fs with limits and a
// tmpfs, and verifies that one that exits, one that runs out of memory and one
// that is cancelled each leave no mount and no cgroup. It needs /dev/s4fs and
// permission to create cgroups.
func TestRunInNamespaceLimits(t *testing.T) {
	// Skip where this process cannot run a container.
	if _, err := os.Stat("/dev/s4fs"); err != nil {
		t.Skip(err)
	}
	if err := CheckCgroupLimits(); err != nil {
		t.Skip(err)
	}

	// Share this test binary with the containers.
	host := shareHelper(t)
	for _, tc := range []struct {
		// mode is the TestLimitsHelper workload.
		mode string
		// wantErr is the text of the run's error, or empty for a clean exit.
		wantErr string
	}{
		{"tmpfs", ""},
		{"alloc", "signal: killed"},
		{"wait", "signal: killed"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			// Cancel the run once the waiting workload is up.
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			sock := filepath.Join(host, "ready.sock")
			_ = os.Remove(sock)
			ready, err := net.Listen("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer ready.Close()
			go func() {
				if _, err := ready.Accept(); err == nil {
					cancel()
				}
			}()

			// Run the container.
			spec := &ContainerSpec{
				Name:       "limits-" + tc.mode,
				Image:      "test://empty",
				Entrypoint: []string{"/host/helper", "-test.run=^TestLimitsHelper$"},
				Env:        []string{limitsHelperEnv + "=" + tc.mode},
				Mounts: []MountSpec{
					{Source: host, Target: "/host"},
					{Target: "/tmp", Tmpfs: true},
				},
				MilliCPU:    1000,
				MemoryBytes: 128 << 20,
			}
			res, err := RunInNamespaceWithOptions(ctx, spec, newImageRoot(t), nil, filepath.Join(t.TempDir(), "root"))
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.wantErr {
				t.Fatalf("run error = %q, want %q; output: %s", got, tc.wantErr, res.Output)
			}

			// Require a complete teardown.
			if c := res.Cleanup; !c.RuntimeStopped || !c.UnmountedRoot || c.Error != "" {
				t.Fatalf("cleanup = %+v", c)
			}
			left, err := filepath.Glob(filepath.Join(DefaultCgroupParent, spec.Name+"-*."+strconv.Itoa(os.Getpid())))
			if err != nil || len(left) != 0 {
				t.Fatalf("cgroups after the run = %v, %v, want none", left, err)
			}
		})
	}
}
