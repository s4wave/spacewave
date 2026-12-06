package os_container

import (
	"context"
	"errors"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_s4fs "github.com/s4wave/spacewave/db/unixfs/s4fs"
)

// NamespaceRunner mounts a ContainerSpec's root FSCursor (native UnixFS or
// direct OCI HTTP RANGE layer stack) through an s4fs server without a Docker
// daemon.
type NamespaceRunner struct {
	// spec holds the validated container specification.
	spec *ContainerSpec
	// server serves the container's root filesystem over s4fs.
	server *unixfs_s4fs.Server
}

// NewNamespaceRunner validates spec and starts an s4fs Server over rootCursor
// with workers concurrent request handlers.
func NewNamespaceRunner(spec *ContainerSpec, rootCursor unixfs.FSCursor, workers int) (*NamespaceRunner, error) {
	// Validate the spec and construct the s4fs server for the container root.
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if rootCursor == nil {
		return nil, errors.New("container: root cursor is required")
	}
	srv, err := unixfs_s4fs.NewServer(rootCursor, workers)
	if err != nil {
		return nil, err
	}
	return &NamespaceRunner{
		spec:   spec,
		server: srv,
	}, nil
}

// Spec returns the container's validated specification.
func (r *NamespaceRunner) Spec() *ContainerSpec {
	return r.spec
}

// Server returns the container's s4fs userspace server.
func (r *NamespaceRunner) Server() *unixfs_s4fs.Server {
	return r.server
}

// ServeRoot serves the container's root filesystem over the s4fs request and
// response queues until ctx is canceled.
func (r *NamespaceRunner) ServeRoot(ctx context.Context, reqs <-chan unixfs_s4fs.Request, resps chan<- unixfs_s4fs.Response) {
	r.server.Serve(ctx, reqs, resps)
}

// Close releases the container's s4fs server and open inode handles.
func (r *NamespaceRunner) Close() {
	if r.server != nil {
		r.server.Close()
	}
}
