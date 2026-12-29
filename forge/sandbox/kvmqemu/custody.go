package sandbox_kvmqemu

import (
	"context"
	stderrors "errors"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/pkg/errors"
)

// ownerTagSep separates the sandbox name from the owning daemon's PID in the
// QEMU -name argument.
const ownerTagSep = ".owner-"

// ownedChild is one child process that must not outlive this daemon.
type ownedChild struct {
	// cmd is the started child.
	cmd *exec.Cmd
	// done closes once the child has been reaped.
	done chan struct{}
	// waitErr is the result of cmd.Wait, read only after done closes.
	waitErr error
}

// startOwnedChild starts cmd in its own process group and reaps it. On Linux the
// kernel kills the child when the thread that forked it exits, so one locked
// thread forks the child and stays with it until it is reaped. The kernel then
// delivers the signal exactly when the daemon dies, however it dies.
func startOwnedChild(cmd *exec.Cmd) (*ownedChild, error) {
	// Fork, wait, and reap on one thread that nothing else can end.
	configureOwnedProcess(cmd)
	child := &ownedChild{cmd: cmd, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		// Start the child on a thread that this goroutine keeps.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		started <- err
		if err != nil {
			return
		}

		// Reap the child on the same thread.
		child.waitErr = cmd.Wait()
		close(child.done)
	}()

	// Report the launch result before the caller registers the child.
	if err := <-started; err != nil {
		return nil, err
	}
	return child, nil
}

// kill force-kills the child's process group and waits for it to be reaped. It
// does nothing on nil.
func (c *ownedChild) kill() {
	if c == nil {
		return
	}
	_ = signalProcessGroup(c.cmd.Process.Pid, syscall.SIGKILL)
	<-c.done
}

// hostProcess is one entry of the host process table.
type hostProcess struct {
	// pid is the process ID.
	pid int
	// ppid is the parent process ID.
	ppid int
	// command is the argument vector joined with spaces.
	command string
}

// ownerTag returns the QEMU -name value recording that this process owns the VM.
func ownerTag(runtimeID string) string {
	return sanitizeName(runtimeID) + ownerTagSep + strconv.Itoa(os.Getpid())
}

// cutLast returns what follows the last sep in s.
func cutLast(s, sep string) (string, bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return "", false
	}
	return s[i+len(sep):], true
}

// hasPIDFile reports whether command is a QEMU started with pidFile. A process
// table joins arguments with spaces, so the kernel command line, which the spec
// extends, can hold text that looks like a flag. Only the first -pidfile counts,
// because the launch plan puts it before the kernel command line.
func hasPIDFile(command, pidFile string) bool {
	_, rest, ok := strings.Cut(command, " -pidfile ")
	return ok && strings.HasPrefix(rest+" ", pidFile+" ")
}

// ownerPID returns the daemon PID a QEMU command line was tagged with. Only the
// last -name counts, because Start adds the tag after every argument that the
// spec can extend.
func ownerPID(command string) (int, bool) {
	// Read the value of the last -name.
	rest, ok := cutLast(command, " -name ")
	if !ok {
		return 0, false
	}
	name, _, _ := strings.Cut(rest, " ")

	// Read the PID at its end.
	digits, ok := cutLast(name, ownerTagSep)
	if !ok {
		return 0, false
	}
	pid, err := strconv.Atoi(digits)
	return pid, err == nil && pid > 0
}

// isReaper reports whether p adopts processes whose parent died.
func isReaper(p hostProcess) bool {
	name, _, _ := strings.Cut(p.command, " ")
	switch path.Base(name) {
	case "systemd", "init", "launchd":
		return true
	}
	return p.pid == 1
}

// isOrphan reports whether no ancestor of p is the daemon that started it. A
// process changes parent only when its parent dies, so a VM whose ancestry
// still reaches its tagged owner is live, and any other VM has lost its daemon.
// A recycled owner PID cannot become an ancestor. A VM from a release that did
// not tag its owner counts as an orphan once a reaper has adopted it.
func isOrphan(table map[int]hostProcess, p hostProcess) bool {
	// Fall back to the adopting parent for a VM without an owner tag.
	owner, tagged := ownerPID(p.command)
	if !tagged {
		parent, ok := table[p.ppid]
		return !ok || isReaper(parent)
	}

	// Walk the ancestry, which a wrapper script around QEMU can lengthen.
	for range len(table) + 1 {
		if p.ppid == owner {
			return false
		}
		parent, ok := table[p.ppid]
		if !ok {
			return true
		}
		p = parent
	}
	return true
}

// findQemu returns the processes started with pidFile as their QEMU pidfile.
// The pidfile's content is never trusted: the host reuses PIDs, and QEMU can
// outlive the file.
func findQemu(table map[int]hostProcess, pidFile string) []hostProcess {
	var found []hostProcess
	for _, p := range table {
		if hasPIDFile(p.command, pidFile) {
			found = append(found, p)
		}
	}
	return found
}

// orphanRuntimeDirs returns the runtime directories under baseDir whose QEMU
// lost its daemon, sorted.
func orphanRuntimeDirs(table map[int]hostProcess, baseDir string) []string {
	// Find each QEMU by its pidfile argument and keep those without an owner.
	dirs := make(map[string]struct{})
	for _, p := range table {
		_, rest, _ := strings.Cut(p.command, " -pidfile ")
		rest, ok := strings.CutPrefix(rest, baseDir+string(filepath.Separator))
		if !ok {
			continue
		}
		name, _, ok := strings.Cut(rest+" ", string(filepath.Separator)+"qemu.pid ")
		if !ok || name == "." || name == ".." || name != sanitizeName(name) || !isOrphan(table, p) {
			continue
		}
		dirs[filepath.Join(baseDir, name)] = struct{}{}
	}
	return slices.Sorted(maps.Keys(dirs))
}

// vsockCIDsInUse returns the guest CIDs of every QEMU in table. The last CID in a
// command line counts, because the launch plan adds the device after the kernel
// command line, which the spec extends.
func vsockCIDsInUse(table map[int]hostProcess) map[uint32]struct{} {
	inUse := make(map[uint32]struct{})
	for _, p := range table {
		rest, ok := cutLast(p.command, ",guest-cid=")
		if !ok {
			continue
		}
		digits, _, _ := strings.Cut(rest, " ")
		digits, _, _ = strings.Cut(digits, ",")
		if cid, err := strconv.ParseUint(digits, 10, 32); err == nil {
			inUse[uint32(cid)] = struct{}{}
		}
	}
	return inUse
}

// killRuntimeDBusDaemon kills a private dbus-daemon left behind by a VM this
// process did not start.
func killRuntimeDBusDaemon(runtimeDir string) {
	table, err := readProcessTable()
	if err != nil {
		return
	}
	conf := " --config-file=" + filepath.Join(runtimeDir, "dbus.conf") + " "
	for _, p := range table {
		if strings.Contains(p.command+" ", conf) {
			_ = signalProcessGroup(p.pid, syscall.SIGKILL)
		}
	}
}

// ReapOrphans stops every QEMU under this Runtime's base directory whose daemon
// has died, and returns their runtime directory names. A Worker calls it before
// it starts any sandbox, because an orphan still holds its disk, vsock CID, and
// memory. A VM owned by another live daemon is left alone.
func (r *Runtime) ReapOrphans(ctx context.Context) ([]string, error) {
	// Sweep persisted owner records first, then union with live /proc orphans.
	persistedDirs := persistedOrphanRuntimeDirs(r.baseDir)
	table, err := readProcessTable()
	if err != nil {
		return nil, errors.Wrap(err, "kvm-qemu: read process table")
	}
	dirSet := make(map[string]struct{}, len(persistedDirs))
	for _, dir := range persistedDirs {
		dirSet[dir] = struct{}{}
	}
	for _, dir := range orphanRuntimeDirs(table, r.baseDir) {
		dirSet[dir] = struct{}{}
	}
	dirs := slices.Sorted(maps.Keys(dirSet))

	// Stop them together, so the total wait is that of the slowest one.
	ids := make([]string, len(dirs))
	errs := make([]error, len(dirs))
	var wg sync.WaitGroup
	for i, dir := range dirs {
		ids[i] = filepath.Base(dir)
		wg.Go(func() {
			if _, err := r.Stop(ctx, ids[i]); err != nil {
				errs[i] = errors.Wrapf(err, "kvm-qemu: reap orphan %s", ids[i])
			}
		})
	}
	wg.Wait()
	return ids, stderrors.Join(errs...)
}

// StopAll stops every sandbox this Runtime tracks. A Worker calls it last on
// exit, so no VM depends on its individual owner having stopped it.
func (r *Runtime) StopAll(ctx context.Context) error {
	// Snapshot the tracked runtimes outside the stops.
	r.mtx.Lock()
	ids := slices.Sorted(maps.Keys(r.instances))
	r.mtx.Unlock()

	// Stop them together, so the total wait is that of the slowest one.
	errs := make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			if _, err := r.Stop(ctx, id); err != nil {
				errs[i] = errors.Wrapf(err, "kvm-qemu: stop %s", id)
			}
		})
	}
	wg.Wait()
	return stderrors.Join(errs...)
}
