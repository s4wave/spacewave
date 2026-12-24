package host

import (
	"io"
	"net"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	unixfs_rpc_server "github.com/s4wave/spacewave/db/unixfs/rpc/server"
)

// releaseRecorder is a tree service that records how it was released.
type releaseRecorder struct {
	*unixfs_rpc_server.FSCursorService
	// released holds the releaseRoot argument of each Release call.
	released []bool
}

// Release records the call and releases the service.
func (r *releaseRecorder) Release(releaseRoot bool) {
	r.released = append(r.released, releaseRoot)
	r.FSCursorService.Release(releaseRoot)
}

// TestOpenMountConnReleasesService checks that a mount connection that cannot be
// opened releases its service once and leaves the caller's root cursor alone.
func TestOpenMountConnReleasesService(t *testing.T) {
	// Read whatever the host sends.
	hostConn, guestConn := net.Pipe()
	defer hostConn.Close()
	defer guestConn.Close()
	go func() { _, _ = io.Copy(io.Discard, guestConn) }()

	// Make the connection fail with a configuration that yamux refuses.
	conf := srpc.NewYamuxConfig()
	conf.AcceptBacklog = 0
	failed := &releaseRecorder{FSCursorService: unixfs_rpc_server.NewFSCursorService(nil)}
	if _, _, err := openMountConn(t.Context(), hostConn, failed, conf); err == nil {
		t.Fatal("opened a connection with an invalid configuration")
	}
	if len(failed.released) != 1 || failed.released[0] {
		t.Errorf("Release calls = %v, want one that keeps the root cursor", failed.released)
	}

	// Keep the service of a connection that opens.
	served := &releaseRecorder{FSCursorService: unixfs_rpc_server.NewFSCursorService(nil)}
	_, mc, err := openMountConn(t.Context(), hostConn, served, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer mc.Close()
	if len(served.released) != 0 {
		t.Errorf("released a service that is in use: %v", served.released)
	}
}
