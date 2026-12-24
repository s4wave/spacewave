//go:build windows || js || wasip1

package sandbox_kvmqemu

import "os/exec"

// configureOwnedProcess does nothing: this platform runs no kvm-qemu sandbox.
func configureOwnedProcess(_ *exec.Cmd) {}

// readProcessTable returns no processes: this platform runs no kvm-qemu sandbox.
func readProcessTable() (map[int]hostProcess, error) {
	return nil, nil
}

// processCommand returns empty: this platform runs no kvm-qemu sandbox.
func processCommand(_ int) string {
	return ""
}
