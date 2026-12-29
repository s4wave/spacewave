//go:build !linux && !js && !tinygo

package space_exec

import (
	"context"
	"net"
	"os"

	"github.com/pkg/errors"
)

// dialSandboxFrontendSocket connects to the per-build frontend Unix domain
// socket at socketPath after verifying Lstat reports a real socket rather than
// a symlink or regular file.
func dialSandboxFrontendSocket(ctx context.Context, socketPath string) (net.Conn, error) {
	// Refuse symlinks and non-socket entries before dialing.
	info, err := os.Lstat(socketPath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
		return nil, errors.Errorf("sandbox frontend: %s is not a socket", socketPath)
	}

	// Dial the verified Unix domain socket.
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", socketPath)
}
