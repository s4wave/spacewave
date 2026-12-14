//go:build !linux

package sandbox_kvmqemu

import (
	"context"
	"os/exec"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// startPrivateDBusDaemon is only supported on Linux KVM hosts.
func startPrivateDBusDaemon(_, _ string) (*exec.Cmd, error) {
	return nil, errors.New("kvm-qemu: private dbus-daemon requires Linux")
}

// openDBusDisplayAttachment is only supported on Linux KVM hosts.
func openDBusDisplayAttachment(_ context.Context, _, _, _ string) (*forge_sandbox.AttachSession, error) {
	return nil, errors.New("kvm-qemu: dbus display requires Linux")
}
