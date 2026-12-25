//go:build linux

package os_container

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// cgroupDrainTimeout bounds how long remove waits for killed processes to leave
// a cgroup.
const cgroupDrainTimeout = 10 * time.Second

// containerCgroup is the cgroup v2 directory of one container.
//
// The container's processes enter it with CLONE_INTO_CGROUP, so no process of
// the container ever runs outside its limits.
type containerCgroup struct {
	// path is the cgroup directory.
	path string
	// dir is the open directory the container's first process is cloned into.
	dir *os.File
}

// CheckCgroupLimits reports an error unless this process can enforce CPU and
// memory limits: the host mounts cgroup v2 with both controllers and lets this
// process create cgroups. It costs one file read and one syscall.
func CheckCgroupLimits() error {
	// Require both controllers at the cgroup v2 root.
	raw, err := os.ReadFile(filepath.Join(cgroupRoot, "cgroup.controllers"))
	if err != nil {
		return errors.Join(errors.New("container: cgroup v2 is not mounted"), err)
	}
	have := make(map[string]struct{}, 8)
	for name := range strings.FieldsSeq(string(raw)) {
		have[name] = struct{}{}
	}
	for _, want := range []string{"cpu", "memory"} {
		if _, ok := have[want]; !ok {
			return errors.New("container: the " + want + " cgroup controller is not available")
		}
	}

	// Require permission to create cgroups.
	if err := unix.Faccessat(unix.AT_FDCWD, cgroupRoot, unix.W_OK, unix.AT_EACCESS); err != nil {
		return errors.Join(errors.New("container: cannot create cgroups"), err)
	}
	return nil
}

// newContainerCgroup creates the cgroup name under parent and writes its CPU
// and memory limits. A zero limit leaves that resource unlimited. An empty
// parent selects DefaultCgroupParent.
//
// The directory name has a random part, so containers of the same name, such as
// those of two Spaces, each get their own cgroup. It ends in this process's ID,
// so a later daemon can tell which cgroups were left by one that died.
func newContainerCgroup(parent, name string, milliCPU, memoryBytes uint64) (*containerCgroup, error) {
	// Give the parent's children the two controllers.
	if parent == "" {
		parent = DefaultCgroupParent
	}
	if err := delegateCgroupControllers(parent); err != nil {
		return nil, err
	}
	removeDeadCgroups(parent)

	// Create the container's cgroup.
	path, err := os.MkdirTemp(parent, cgroupName(name)+"-*."+strconv.Itoa(os.Getpid()))
	if err != nil {
		return nil, err
	}
	cg := &containerCgroup{path: path}

	// Write the limits before any process enters it. Without swap, a container
	// past its memory limit is reclaimed or killed instead of paging the host.
	limits := make([][2]string, 0, 3)
	if milliCPU != 0 {
		limits = append(limits, [2]string{"cpu.max", cpuMax(milliCPU)})
	}
	if memoryBytes != 0 {
		limits = append(limits,
			[2]string{"memory.max", strconv.FormatUint(memoryBytes, 10)},
			[2]string{"memory.swap.max", "0"})
	}
	for _, limit := range limits {
		err := writeCgroupFile(filepath.Join(cg.path, limit[0]), limit[1])
		if limit[0] == "memory.swap.max" && errors.Is(err, fs.ErrNotExist) {
			// A kernel without swap accounting has no such file.
			continue
		}
		if err != nil {
			_ = os.Remove(cg.path)
			return nil, errors.Join(errors.New("container: set "+limit[0]+" to "+limit[1]), err)
		}
	}

	// Open the directory for CLONE_INTO_CGROUP.
	dir, err := os.Open(cg.path)
	if err != nil {
		_ = os.Remove(cg.path)
		return nil, err
	}
	cg.dir = dir
	return cg, nil
}

// remove kills any process left in the cgroup, waits for it to exit, and
// deletes the cgroup. The container's PID namespace has already ended, which
// reaps every process it held, so the kill finds one only if something else
// joined the cgroup. The caller may call remove again after it fails, and a
// cgroup that is already gone counts as removed.
func (c *containerCgroup) remove() error {
	// Kill what is left. The kernel delivers the kill after the write returns.
	_ = c.dir.Close()
	if err := writeCgroupFile(filepath.Join(c.path, "cgroup.kill"), "1"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// Delete the cgroup once it is empty, since the kernel refuses to before.
	err := waitCgroupEmpty(c.path, cgroupDrainTimeout)
	if err == nil {
		err = os.Remove(c.path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// waitCgroupEmpty blocks until no process is left in the cgroup at path or in
// its descendants, or fails after timeout. The kernel wakes it on each change of
// cgroup.events.
func waitCgroupEmpty(path string, timeout time.Duration) error {
	// Open the file the kernel notifies.
	events, err := os.Open(filepath.Join(path, "cgroup.events"))
	if err != nil {
		return err
	}
	defer events.Close()

	// Read the state, then wait for a change after that read. Each pass reads
	// with one system call, since the kernel compares the next change with the
	// last read.
	deadline := time.Now().Add(timeout)
	fd := int(events.Fd())
	buf := make([]byte, 256)
	for {
		n, err := unix.Pread(fd, buf, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if bytes.Contains(buf[:n], []byte("populated 0\n")) {
			return nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return errors.New("container: processes did not leave cgroup " + path)
		}
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLPRI}} //nolint:gosec // a file descriptor fits int32
		if _, err := unix.Poll(fds, int(left.Milliseconds())+1); err != nil && !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// cgroupName maps a container name to one path element.
func cgroupName(name string) string {
	return strings.NewReplacer("/", "_", "\x00", "_").Replace(name)
}

// delegateCgroupControllers creates parent and gives the children of every
// cgroup from the root down to it the cpu and memory controllers.
func delegateCgroupControllers(parent string) error {
	// Require a directory below the cgroup v2 mount.
	rel, err := filepath.Rel(cgroupRoot, filepath.Clean(parent))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return errors.New("container: cgroup parent must be below " + cgroupRoot + ": " + parent)
	}

	// Create and enable each level from the root down.
	dir := cgroupRoot
	for _, part := range append([]string{""}, strings.Split(rel, "/")...) {
		if part != "" {
			dir = filepath.Join(dir, part)
			if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
		}
		if err := writeCgroupFile(filepath.Join(dir, "cgroup.subtree_control"), "+cpu +memory"); err != nil {
			return errors.Join(errors.New("container: enable cgroup controllers in "+dir), err)
		}
	}
	return nil
}

// removeDeadCgroups deletes the cgroups under parent that daemons left when
// they died. A daemon's containers die with it, so its cgroups are empty, and
// the kernel refuses to delete one that is not.
func removeDeadCgroups(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, ent := range entries {
		// Read the creating process's ID from a name newContainerCgroup made,
		// which is the container's name, a dot and the ID.
		name := ent.Name()
		dot := strings.LastIndexByte(name, '.')
		if dot <= 0 {
			continue
		}
		pid, err := strconv.Atoi(name[dot+1:])
		if !ent.IsDir() || err != nil || pid <= 0 {
			continue
		}

		// Delete the cgroup once that process is gone.
		if errors.Is(unix.Kill(pid, 0), unix.ESRCH) {
			_ = os.Remove(filepath.Join(parent, name))
		}
	}
}

// writeCgroupFile writes value to a cgroup control file. It never creates the
// file, so a missing control reports fs.ErrNotExist.
func writeCgroupFile(path, value string) error {
	// Report a failed write or close.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(value)
	return errors.Join(err, f.Close())
}
