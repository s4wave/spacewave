//go:build !js

package pipesock

import (
	"net"
	"os"
	"path/filepath"

	"github.com/pkg/errors"
	listener_control "github.com/s4wave/spacewave/core/resource/listener/control"
	"github.com/s4wave/spacewave/db/coord/filelock"
)

// ErrSocketInUse reports that a running process owns the socket path.
var ErrSocketInUse = errors.New("a running process owns the socket")

// exclusiveListener is a Unix listener that holds the lock of its path.
type exclusiveListener struct {
	*net.UnixListener
	lock *os.File
}

// ListenExclusiveUnix is ListenProtectedUnix for a fixed path that a process
// which died may have left a socket at. It replaces that socket and never one
// whose owner still runs: the owner holds a lock on the file path + ".lock"
// for as long as it listens, and one without that lock answers a connection.
//
// The lock file stays in place, since removing it would let two owners hold
// locks on different files. Closing the listener removes the socket.
func ListenExclusiveUnix(path string) (net.Listener, error) {
	// Claim the path. The lock file needs the parent directory of the socket.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, errors.Wrap(err, "create private socket parent")
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, errors.Wrap(err, "open socket lock")
	}
	locked, err := filelock.TryLockExclusive(lock)
	if err != nil || !locked {
		_ = lock.Close()
		if err != nil {
			return nil, errors.Wrap(err, "lock socket path")
		}
		return nil, errors.Wrap(ErrSocketInUse, path)
	}

	// Bind under the lock, and keep it until the listener closes.
	if err := removeAbandonedSocket(path); err != nil {
		_ = lock.Close()
		return nil, err
	}
	lis, err := ListenProtectedUnix(path)
	if err != nil {
		_ = lock.Close()
		return nil, err
	}
	return &exclusiveListener{UnixListener: lis, lock: lock}, nil
}

// removeAbandonedSocket removes the socket at path unless a process listens on
// it. The caller holds the lock of path.
func removeAbandonedSocket(path string) error {
	// Leave anything that is not a socket for its user to judge.
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return errors.Wrap(err, "inspect socket path")
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.Errorf("socket path is not a socket: %s", path)
	}

	// Only a refused connection proves that no listener is left.
	conn, err := net.Dial("unix", path)
	if err == nil {
		_ = conn.Close()
		return errors.Wrap(ErrSocketInUse, path)
	}
	if !listener_control.NoListener(err) {
		return errors.Wrap(err, "probe socket")
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return errors.Wrap(err, "remove abandoned socket")
	}
	return nil
}

// Close closes the listener, which removes its socket, and then lets the next
// owner have the path.
func (l *exclusiveListener) Close() error {
	err := l.UnixListener.Close()
	_ = l.lock.Close()
	return err
}
