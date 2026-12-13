//go:build !linux && !tinygo && !js && !wasip1

package sandbox_s4fsns

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_container "github.com/s4wave/spacewave/os/container"
)

// runNamespace returns ErrBackendUnavailable on non-Linux hosts where /dev/s4fs
// and Linux namespaces do not exist.
func runNamespace(
	_ context.Context,
	_ *os_container.ContainerSpec,
	_ unixfs.FSCursor,
	_ unixfs.FSCursor,
	_ string,
) (*os_container.ExecResult, error) {
	return &os_container.ExecResult{ExitCode: -1}, errors.Wrap(forge_sandbox.ErrBackendUnavailable, "s4fs-ns requires Linux")
}

// checkHost reports ErrBackendUnavailable on non-Linux hosts.
func checkHost() error {
	return errors.Wrap(forge_sandbox.ErrBackendUnavailable, "s4fs-ns requires Linux")
}
