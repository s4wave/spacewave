//go:build !windows

package guest

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/pkg/errors"
)

// ptyKillDelay is how long a terminated child may take to exit.
const ptyKillDelay = 2 * time.Second

// ptyProcess wraps a command running inside a Unix pseudo-terminal.
type ptyProcess struct {
	// cmd is the running child process.
	cmd *exec.Cmd
	// ptmx is the controlling PTY master file.
	ptmx *os.File
	// closeOnce ensures Close is idempotent.
	closeOnce sync.Once
}

// startPTY starts cmd inside a Unix PTY sized to cols x rows.
func startPTY(cmd *exec.Cmd, cols, rows uint32) (*ptyProcess, error) {
	// Apply a sensible default terminal size when unset.
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	winSize := &pty.Winsize{
		Cols: uint16(min(cols, 65535)),
		Rows: uint16(min(rows, 65535)),
	}
	ptmx, err := pty.StartWithSize(cmd, winSize)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: start PTY process")
	}
	return &ptyProcess{
		cmd:  cmd,
		ptmx: ptmx,
	}, nil
}

// Read reads output bytes from the PTY master.
func (p *ptyProcess) Read(b []byte) (int, error) {
	return p.ptmx.Read(b)
}

// Write writes input bytes to the PTY master.
func (p *ptyProcess) Write(b []byte) (int, error) {
	return p.ptmx.Write(b)
}

// Resize updates the PTY window dimensions.
func (p *ptyProcess) Resize(cols, rows uint32) error {
	if cols == 0 || rows == 0 {
		return nil
	}
	return pty.Setsize(p.ptmx, &pty.Winsize{
		Cols: uint16(min(cols, 65535)),
		Rows: uint16(min(rows, 65535)),
	})
}

// Terminate hangs up the child process as a closed terminal does, and kills it
// if it is still running after ptyKillDelay.
func (p *ptyProcess) Terminate() error {
	// Hang up first, because an interactive shell ignores SIGTERM.
	if p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM} {
		if err := p.cmd.Process.Signal(sig); err != nil {
			return err
		}
	}

	// Kill a child that ignores both signals. Killing one that Wait already
	// reaped does nothing.
	time.AfterFunc(ptyKillDelay, func() { _ = p.cmd.Process.Kill() })
	return nil
}

// Wait waits for the PTY child process to exit and returns its exit code.
func (p *ptyProcess) Wait() (int32, error) {
	// Wait for the child and decode any ExitError into a numeric exit code.
	err := p.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return clampInt32(exitErr.ExitCode()), nil
	}
	return -1, err
}

// Close closes the PTY master file descriptor.
func (p *ptyProcess) Close() error {
	var err error
	p.closeOnce.Do(func() {
		if p.ptmx != nil {
			err = p.ptmx.Close()
		}
	})
	return err
}
