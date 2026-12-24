//go:build !linux && !tinygo && !js && !wasip1

package sandbox_s4fsns

import (
	"context"
	"net"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// dialRunDirSocket reports ErrBackendUnavailable: only a Linux host runs a
// workload that serves the socket.
func dialRunDirSocket(context.Context, string) (net.Conn, error) {
	return nil, errors.Wrap(forge_sandbox.ErrBackendUnavailable, "s4fs-ns requires Linux")
}
