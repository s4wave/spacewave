//go:build !linux

package guest_command

import "os/exec"

// AvoidMountDeadlock does nothing: only a Linux guest serves mounts.
func AvoidMountDeadlock(*exec.Cmd) {}
