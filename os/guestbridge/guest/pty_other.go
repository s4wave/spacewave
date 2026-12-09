//go:build windows

package guest

import (
	"os/exec"

	"github.com/pkg/errors"
)

// ptyProcess is a stub on platforms without Unix PTYs.
type ptyProcess struct{}

// startPTY reports that Unix PTYs are unavailable on Windows.
func startPTY(_ *exec.Cmd, _, _ uint32) (*ptyProcess, error) {
	return nil, errors.New("guestbridge: PTY unsupported on windows")
}

// Read returns an error on unsupported platforms.
func (*ptyProcess) Read(_ []byte) (int, error) {
	return 0, errors.New("guestbridge: PTY unsupported on windows")
}

// Write returns an error on unsupported platforms.
func (*ptyProcess) Write(_ []byte) (int, error) {
	return 0, errors.New("guestbridge: PTY unsupported on windows")
}

// Resize is a no-op on unsupported platforms.
func (*ptyProcess) Resize(_, _ uint32) error {
	return nil
}

// Terminate is a no-op on unsupported platforms.
func (*ptyProcess) Terminate() error {
	return nil
}

// Wait returns an error on unsupported platforms.
func (*ptyProcess) Wait() (int32, error) {
	return -1, errors.New("guestbridge: PTY unsupported on windows")
}

// Close is a no-op on unsupported platforms.
func (*ptyProcess) Close() error {
	return nil
}
