//go:build linux

package os_container

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/s4wave/spacewave/db/unixfs"
	"golang.org/x/sys/unix"
)

// checkIsolation tries to reach the host from inside a container and returns the
// first way that worked.
func checkIsolation() error {
	// Fail to leave the root directory, as a program with CAP_SYS_CHROOT could if
	// the host's files were still above it.
	if err := unix.Chroot("/dev"); !errors.Is(err, unix.EPERM) {
		return errors.New("chroot was not refused")
	}
	for range 64 {
		if err := os.Chdir(".."); err != nil {
			return err
		}
	}
	if _, err := os.Stat("host/helper"); err != nil {
		return errors.New("the way up does not end in the container's root: " + err.Error())
	}

	// See only the container's processes and mounts.
	if pid, err := os.Readlink("/proc/self"); err != nil || pid != "1" {
		return errors.New("/proc/self is " + pid)
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(mounts)) {
		at := strings.Fields(line)[4]
		if at != "/" && at != "/host" && !strings.HasPrefix(at, "/dev/") && at != "/proc" && !strings.HasPrefix(at, "/proc/") {
			return errors.New("the container has the mount " + at)
		}
	}

	// Hold only the kept capabilities, and pass none on.
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	if err := checkKeptCapabilities(string(status)); err != nil {
		return err
	}

	// Fail to change what programs the host's kernel runs.
	for _, name := range []string{"/proc/sys/kernel/core_pattern", "/proc/sysrq-trigger"} {
		file, err := os.OpenFile(name, os.O_WRONLY, 0)
		if err == nil {
			_ = file.Close()
			return errors.New("opened " + name + " for writing")
		}
	}
	if err := unix.Mount("", "/proc/sys", "", unix.MS_BIND|unix.MS_REMOUNT, ""); !errors.Is(err, unix.EPERM) {
		return errors.New("a remount of /proc/sys was not refused")
	}
	if err := unix.Unmount("/proc/sys", 0); !errors.Is(err, unix.EPERM) {
		return errors.New("an unmount of /proc/sys was not refused")
	}

	// Read nothing of the host's state.
	for _, name := range procHidden {
		file, err := os.Open(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		n, readErr := file.Read(make([]byte, 16))
		names, _ := file.Readdirnames(-1)
		_ = file.Close()
		if n != 0 || len(names) != 0 || readErr == nil {
			return errors.New(name + " has contents")
		}
	}

	// Fail from a namespace of its own users too, where a program has every
	// capability.
	cmd := exec.Command("/host/helper", "-test.run=^TestLimitsHelper$")
	cmd.Env = []string{limitsHelperEnv + "=nested"}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNS | unix.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{Size: 1}},
	}
	out, err := cmd.CombinedOutput()
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.ENOSPC) {
		return nil // This host does not let programs make users.
	}
	if err != nil {
		return errors.New("with its own users: " + err.Error() + ": " + string(out))
	}
	return nil
}

// checkKeptCapabilities requires a process whose /proc status is status to pass on
// no more than keptCapabilities.
func checkKeptCapabilities(status string) error {
	// Write the set as the kernel does.
	var kept uint64
	for _, capability := range keptCapabilities {
		kept |= 1 << capability
	}
	bounding := strconv.FormatUint(kept, 16)
	bounding = strings.Repeat("0", 16-len(bounding)) + bounding

	// Compare each set.
	none := strings.Repeat("0", 16)
	for _, want := range []string{"CapInh:\t" + none, "CapBnd:\t" + bounding, "CapAmb:\t" + none} {
		if !strings.Contains(status, want+"\n") {
			return errors.New("want " + want + " in " + status)
		}
	}
	return nil
}

// TestDropCapabilities drops the capabilities of a thread that would pass extra
// ones on to its children. It needs root.
func TestDropCapabilities(t *testing.T) {
	// Work on a thread that ends with the goroutine.
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	done := make(chan error)
	go func() {
		runtime.LockOSThread()
		done <- func() error {
			// Have it pass on CAP_SYS_ADMIN.
			header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
			var data [2]unix.CapUserData
			if err := unix.Capget(&header, &data[0]); err != nil {
				return err
			}
			data[0].Inheritable |= 1 << unix.CAP_SYS_ADMIN
			if err := unix.Capset(&header, &data[0]); err != nil {
				return err
			}
			if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_RAISE, unix.CAP_SYS_ADMIN, 0, 0); err != nil {
				return err
			}

			// Drop it with the rest.
			if err := dropCapabilities(); err != nil {
				return err
			}
			status, err := os.ReadFile("/proc/thread-self/status")
			return errors.Join(err, checkKeptCapabilities(string(status)))
		}()
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// checkNested tries to uncover the host's controls with every capability over a
// copy of the container's mounts.
func checkNested() error {
	// Change the mounts, which the kernel locks, and make a new one.
	if err := unix.Unmount("/proc/sys", unix.MNT_DETACH); err == nil {
		return errors.New("unmounted /proc/sys")
	}
	if err := unix.Mount("", "/proc/sys", "", unix.MS_BIND|unix.MS_REMOUNT, ""); err == nil {
		return errors.New("made /proc/sys writable")
	}
	if err := unix.Mount("proc", "/etc", "proc", 0, ""); err == nil {
		return errors.New("mounted another /proc")
	}
	return nil
}

// TestContainerIsolation runs a container whose program tries to reach the host.
// It needs root and /dev/s4fs.
func TestContainerIsolation(t *testing.T) {
	needContainers(t)
	if res := runHelper(t, &ContainerSpec{Name: "isolation"}, "isolation"); res.ExitCode != 0 {
		t.Fatalf("exit %d: %s", res.ExitCode, res.Output)
	}
}

// TestStopAfterMountMoved has the program move the directory its mounts are in.
// Every mount must still end with the container.
func TestStopAfterMountMoved(t *testing.T) {
	// Mount one of each kind below /srv.
	needContainers(t)
	work, _, err := NewWritableRootCursor(newImageRoot(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	shared := t.TempDir()
	spec := &ContainerSpec{Name: "moved", Mounts: []MountSpec{
		{Target: "/srv/tmp", Tmpfs: true},
		{Target: "/srv/work", Cursor: work},
		{Target: "/srv/shared", Source: shared},
	}}

	// Move it, and require the written file to be stored.
	res := runHelper(t, spec, "move")
	if res.ExitCode != 0 {
		t.Fatalf("exit %d: %s", res.ExitCode, res.Output)
	}

	// Read the files from outside.
	if got, err := os.ReadFile(filepath.Join(shared, "a.txt")); err != nil || string(got) != "x" {
		t.Fatalf("shared file = %q, %v", got, err)
	}
	stored, err := unixfs.NewFSHandle(work)
	if err != nil {
		t.Fatal(err)
	}
	defer stored.Release()
	file, err := stored.Lookup(t.Context(), "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Release()
	if size, err := file.GetSize(t.Context()); err != nil || size != 1 {
		t.Fatalf("stored size = %d, %v, want 1", size, err)
	}
}

// needContainers skips the test where this process cannot run a container.
func needContainers(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/dev/s4fs"); err != nil {
		t.Skip(err)
	}
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
}

// runHelper runs TestLimitsHelper in mode in a container of spec and requires a
// complete teardown without lost writes.
func runHelper(t *testing.T, spec *ContainerSpec, mode string) *ExecResult {
	// Run it.
	t.Helper()
	spec.Image = "test://empty"
	spec.Entrypoint = []string{"/host/helper", "-test.run=^TestLimitsHelper$"}
	spec.Env = []string{limitsHelperEnv + "=" + mode}
	spec.Mounts = slices.Concat([]MountSpec{{Source: shareHelper(t), Target: "/host"}}, spec.Mounts)
	res, err := RunInNamespaceWithOptions(t.Context(), spec, newImageRoot(t), nil, filepath.Join(t.TempDir(), "root"))
	if err != nil && res.ExitCode < 0 {
		t.Fatalf("%v: %s", err, res.Output)
	}

	// Require every mount to be gone.
	if c := res.Cleanup; !c.RuntimeStopped || !c.UnmountedRoot || c.Error != "" || c.LostWrites != "" {
		t.Fatalf("cleanup = %+v", c)
	}
	return res
}

// runHelperMode does the work of the modes in this file.
func runHelperMode(t *testing.T, mode string) {
	// Pick the check.
	t.Helper()
	var err error
	switch mode {
	case "isolation":
		err = checkIsolation()
	case "nested":
		err = checkNested()
	case "move":
		err = moveMounts()
	case "cache":
		err = changeCache()
	}
	if err != nil {
		t.Fatal(err)
	}
}

// changeCache changes everything in the mount /cache.
func changeCache() error {
	// Read what is there.
	if got, err := os.ReadFile("/cache/dir/old.txt"); err != nil || string(got) != "old" {
		return errors.New("read " + string(got))
	}

	// Change, remove and add a file.
	return errors.Join(
		os.WriteFile("/cache/dir/old.txt", []byte("changed"), 0o600),
		os.Remove("/cache/gone.txt"),
		os.WriteFile("/cache/new.txt", []byte("new"), 0o600),
	)
}

// TestCopyOnWriteMount has a program change a shared directory. The change must
// stay in the container's scratch directory.
func TestCopyOnWriteMount(t *testing.T) {
	// Share two files.
	needContainers(t)
	source, scratch := t.TempDir(), t.TempDir()
	if err := errors.Join(
		os.Mkdir(filepath.Join(source, "dir"), 0o700),
		os.WriteFile(filepath.Join(source, "dir/old.txt"), []byte("old"), 0o600),
		os.WriteFile(filepath.Join(source, "gone.txt"), []byte("kept"), 0o600),
	); err != nil {
		t.Fatal(err)
	}

	// Change them.
	res := runHelper(t, &ContainerSpec{Name: "cache", ScratchDir: scratch, Mounts: []MountSpec{{Source: source, Target: "/cache", CopyOnWrite: true}}}, "cache")
	if res.ExitCode != 0 {
		t.Fatalf("exit %d: %s", res.ExitCode, res.Output)
	}

	// Find them unchanged, and the change in the scratch directory.
	for name, want := range map[string]string{"dir/old.txt": "old", "gone.txt": "kept"} {
		if got, err := os.ReadFile(filepath.Join(source, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(source, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the new file reached the shared directory: %v", err)
	}
	if found, err := filepath.Glob(filepath.Join(scratch, "*/upper/new.txt")); err != nil || len(found) != 1 {
		t.Errorf("new file in the scratch directory: %v, %v", found, err)
	}
}

// moveMounts writes a file to each mount and moves the directory above them.
func moveMounts() error {
	var errs []error
	for _, name := range []string{"tmp", "work", "shared"} {
		errs = append(errs, os.WriteFile("/srv/"+name+"/a.txt", []byte("x"), 0o600))
	}
	return errors.Join(append(errs, os.Rename("/srv", "/moved"), os.Mkdir("/srv", 0o700))...)
}
