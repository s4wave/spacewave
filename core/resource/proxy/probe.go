//go:build !js

package proxy

import (
	"context"
	"net"
	"os"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/resource/listener/control"
)

// SocketStatus classifies a local Unix daemon socket without requesting takeover.
type SocketStatus string

const (
	// SocketAbsent means no file exists at the socket path.
	SocketAbsent SocketStatus = "absent"
	// SocketStale means a socket file exists but no daemon is listening on it.
	SocketStale SocketStatus = "stale"
	// SocketLive means a daemon is actively accepting connections on the socket.
	SocketLive SocketStatus = "live"
)

// ProbeLiveSocket non-destructively checks whether a live Spacewave daemon is
// listening on sockPath without sending Shutdown or Yield RPCs.
func ProbeLiveSocket(ctx context.Context, sockPath string) (SocketStatus, error) {
	// Check whether a socket entry exists at sockPath.
	info, err := os.Stat(sockPath)
	if err != nil {
		if os.IsNotExist(err) {
			return SocketAbsent, nil
		}
		return SocketAbsent, errors.Wrapf(err, "stat socket %q", sockPath)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return SocketAbsent, errors.Errorf("path %q is not a Unix socket", sockPath)
	}

	// Attempt a short non-destructive connect and close immediately on success.
	dialer := &net.Dialer{Timeout: time.Second}
	conn, dialErr := dialer.DialContext(ctx, "unix", sockPath)
	if dialErr == nil {
		_ = conn.Close()
		return SocketLive, nil
	}
	if control.NoListener(dialErr) {
		return SocketStale, nil
	}
	return SocketAbsent, errors.Wrapf(dialErr, "probe socket %q", sockPath)
}
