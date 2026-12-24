//go:build !windows && !js && !wasip1

package sandbox_kvmqemu

import "syscall"

// signalProcessGroup delivers sig to the process group pid leads, or to pid alone
// when it leads none. A process that has exited is not an error.
func signalProcessGroup(pid int, sig syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	if err := syscall.Kill(-pid, sig); err == nil {
		return nil
	}
	if err := syscall.Kill(pid, sig); err != nil && err != syscall.ESRCH {
		return err
	}
	return nil
}
