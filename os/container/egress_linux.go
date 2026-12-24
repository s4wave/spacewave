//go:build linux

package os_container

import (
	"context"
	"errors"
	"net"

	"github.com/s4wave/spacewave/os/container/egress"
	"golang.org/x/sys/unix"
)

// egressAddr is where a container with an egress allowlist finds its proxy. The
// container's own loopback interface carries it, so containers do not conflict.
const egressAddr = "127.0.0.1:3128"

// egressEnv names the proxy to programs in the container. A variable the spec
// sets itself takes precedence.
var egressEnv = []string{
	"HTTPS_PROXY=http://" + egressAddr,
	"https_proxy=http://" + egressAddr,
}

// startEgress moves the calling locked thread into a new network namespace whose
// only interface is loopback, and serves proxy there. A process the thread then
// starts inherits the namespace. The proxy's own connections leave from the
// host's network, because the listener is all it takes from the namespace.
//
// The returned func ends the proxy and its connections.
func startEgress(ctx context.Context, proxy *egress.Proxy) (func(), error) {
	// Replace the thread's network and bring its loopback interface up.
	if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
		return nil, errors.Join(errors.New("container: unshare network namespace"), err)
	}
	if err := setLoopbackUp(); err != nil {
		return nil, errors.Join(errors.New("container: start loopback interface"), err)
	}

	// Open the listener on this thread, which places it in the new namespace.
	lis, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", egressAddr)
	if err != nil {
		return nil, errors.Join(errors.New("container: listen for egress"), err)
	}

	// Serve it from threads that stay in the host's network.
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = proxy.Serve(ctx, lis)
	}()
	return func() {
		cancel()
		<-done
	}, nil
}

// setLoopbackUp brings up the loopback interface of the calling thread's network
// namespace.
func setLoopbackUp() error {
	// Address the interface through any socket of the namespace.
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()

	// Set its flags.
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	ifr.SetUint16(unix.IFF_UP | unix.IFF_RUNNING)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}
