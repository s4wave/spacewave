//go:build linux

package guest_command

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// launcherName is the program name this executable runs under as the launcher.
const launcherName = "spacewave-guest-launch"

// init turns a process that AvoidMountDeadlock started into its command, before
// the program that embeds this package starts.
func init() {
	if len(os.Args) > 3 && os.Args[0] == launcherName {
		launch(os.Args[1], os.Args[2], os.Args[3:])
	}
}

// launch enters dir and replaces this process with the program at path. It
// exits with the shell's status for a command that cannot run if that fails.
func launch(dir, path string, argv []string) {
	// Enter the directory and become the command.
	err := os.Chdir(dir)
	if err == nil {
		err = syscall.Exec(path, argv, os.Environ()) //nolint:gosec // the parent authorized this command
	}

	// Report why this process is still the launcher.
	_, _ = os.Stderr.WriteString(path + ": " + err.Error() + "\n")
	os.Exit(126)
}

// AvoidMountDeadlock makes cmd start through a launcher process if its directory
// or program is on a FUSE mount, which this process may be serving. Go starts a
// child with vfork, which stops the calling thread, and the scheduler slot it
// holds, until the child has entered its directory and loaded its program. If
// those need this process to answer the kernel, one CPU or one garbage
// collection is enough to stop every goroutine for good. The launcher is loaded
// from outside the mount and reads the mount only after the parent runs again.
// Call it once cmd has its directory and environment.
func AvoidMountDeadlock(cmd *exec.Cmd) {
	// Resolve the program as the child does, relative to its directory.
	if cmd.Err != nil {
		return
	}
	program := cmd.Path
	if !filepath.IsAbs(program) {
		program = filepath.Join(cmd.Dir, program)
	}
	if !onFUSE(cmd.Dir) && !onFUSE(program) {
		return
	}

	// Fail the start, as exec does, for a program that cannot run.
	if err := unix.Access(program, unix.X_OK); err != nil {
		cmd.Err = &os.PathError{Op: "exec", Path: cmd.Path, Err: err}
		return
	}

	// Hand the directory and program to this executable as the launcher.
	dir := cmd.Dir
	if dir == "" {
		dir = "."
	}
	cmd.Env = cmd.Environ()
	cmd.Args = append([]string{launcherName, dir, cmd.Path}, cmd.Args...)
	cmd.Path = "/proc/self/exe"
	cmd.Dir = ""
}

// onFUSE reports whether path exists on a FUSE filesystem.
func onFUSE(path string) bool {
	var st unix.Statfs_t
	return path != "" && unix.Statfs(path, &st) == nil && st.Type == unix.FUSE_SUPER_MAGIC
}
