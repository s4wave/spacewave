//go:build linux

package sandbox_s4fsns

import (
	"context"

	"github.com/s4wave/spacewave/db/unixfs"
	os_container "github.com/s4wave/spacewave/os/container"
)

// runNamespace executes the container inside isolated Linux namespaces over
// /dev/s4fs using os/container.
func runNamespace(
	ctx context.Context,
	spec *os_container.ContainerSpec,
	rootCursor unixfs.FSCursor,
	upperCursor unixfs.FSCursor,
	mountDir string,
) (*os_container.ExecResult, error) {
	return os_container.RunInNamespaceWithOptions(ctx, spec, rootCursor, upperCursor, mountDir)
}
