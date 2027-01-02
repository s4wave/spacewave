//go:build !js

// Package proxy connects a Spacewave UI shell to a running Spacewave daemon
// over a transport-agnostic SRPC RuntimeTarget without spawning a duplicate
// spacewave-core or contending on s4db writer locks.
package proxy

import (
	"context"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/pkg/errors"
	proxy_quic "github.com/s4wave/spacewave/core/resource/proxy/quic"
)

// DaemonSocketEnvVar overrides the default daemon RuntimeTarget URI or Unix socket path.
const DaemonSocketEnvVar = "SPACEWAVE_DAEMON_SOCKET"

// TargetScheme identifies the transport protocol of a RuntimeTarget.
type TargetScheme string

const (
	// TargetSchemeUnix dials a local Unix domain socket (default ~/.spacewave/spacewave.sock).
	TargetSchemeUnix TargetScheme = "unix"
	// TargetSchemeSSH tunnels a remote daemon Unix socket over ssh -W.
	TargetSchemeSSH TargetScheme = "ssh"
	// TargetSchemeQUIC dials a Spacewave daemon over direct LAN QUIC.
	TargetSchemeQUIC TargetScheme = "quic"
)

// RuntimeTarget identifies a Spacewave daemon endpoint to attach to.
type RuntimeTarget struct {
	// Raw is the original normalized URI string (for display and state equality).
	Raw string
	// Scheme selects the transport (unix, ssh, or quic).
	Scheme TargetScheme
	// Host holds the SSH user@host[:port] or QUIC host:port for remote targets.
	Host string
	// PeerID optionally holds the expected Bifrost PeerID for quic://peerID@host:port targets.
	PeerID string
	// Path holds the Unix socket path on the local or remote host.
	Path string
}

// DefaultDaemonSocketPath resolves the default local Spacewave daemon socket path.
func DefaultDaemonSocketPath() string {
	// Honor explicit SPACEWAVE_DAEMON_SOCKET, then SPACEWAVE_DATA_DIR, then ~/.spacewave.
	if raw := strings.TrimSpace(os.Getenv(DaemonSocketEnvVar)); raw != "" {
		return raw
	}
	if dataDir := strings.TrimSpace(os.Getenv("SPACEWAVE_DATA_DIR")); dataDir != "" {
		return filepath.Join(dataDir, "spacewave.sock")
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "spacewave.sock"
	}
	return filepath.Join(home, ".spacewave", "spacewave.sock")
}

// ParseRuntimeTarget parses a RuntimeTarget URI (unix://, ssh://, quic://, or bare path).
func ParseRuntimeTarget(raw string) (RuntimeTarget, error) {
	// Default empty input to the local daemon Unix socket.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		trimmed = DefaultDaemonSocketPath()
	}
	if !strings.Contains(trimmed, "://") {
		expanded := expandHome(trimmed)
		return RuntimeTarget{
			Raw:    "unix://" + expanded,
			Scheme: TargetSchemeUnix,
			Path:   expanded,
		}, nil
	}

	// Parse explicit URI schemes and validate required components.
	u, err := url.Parse(trimmed)
	if err != nil {
		return RuntimeTarget{}, errors.Wrapf(err, "parse runtime target %q", raw)
	}
	switch TargetScheme(strings.ToLower(u.Scheme)) {
	case TargetSchemeUnix:
		sockPath := expandHome(u.Path)
		if sockPath == "" {
			return RuntimeTarget{}, errors.New("unix runtime target requires a socket path")
		}
		return RuntimeTarget{Raw: "unix://" + sockPath, Scheme: TargetSchemeUnix, Path: sockPath}, nil
	case TargetSchemeSSH:
		if u.Host == "" {
			return RuntimeTarget{}, errors.New("ssh runtime target requires a host")
		}
		if strings.HasPrefix(u.Host, "-") {
			return RuntimeTarget{}, errors.Errorf("invalid ssh host %q", u.Host)
		}
		host := u.Host
		if u.User != nil && u.User.Username() != "" {
			if strings.HasPrefix(u.User.Username(), "-") {
				return RuntimeTarget{}, errors.Errorf("invalid ssh user %q", u.User.Username())
			}
			host = u.User.Username() + "@" + host
		}
		sockPath := u.Path
		if sockPath == "" {
			sockPath = ".spacewave/spacewave.sock"
		}
		if strings.HasPrefix(sockPath, "-") {
			return RuntimeTarget{}, errors.Errorf("invalid ssh socket path %q", sockPath)
		}
		return RuntimeTarget{Raw: trimmed, Scheme: TargetSchemeSSH, Host: host, Path: sockPath}, nil
	case TargetSchemeQUIC:
		if u.Host == "" {
			return RuntimeTarget{}, errors.New("quic runtime target requires host:port")
		}
		peerID := ""
		if u.User != nil {
			peerID = u.User.Username()
		}
		return RuntimeTarget{Raw: trimmed, Scheme: TargetSchemeQUIC, Host: u.Host, PeerID: peerID}, nil
	default:
		return RuntimeTarget{}, errors.Errorf("unsupported runtime target scheme %q", u.Scheme)
	}
}

// Dial opens one transport connection to t.
func (t RuntimeTarget) Dial(ctx context.Context) (net.Conn, error) {
	switch t.Scheme {
	case TargetSchemeUnix:
		return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", t.Path)
	case TargetSchemeSSH:
		return dialSSHUnixSocket(ctx, t.Host, t.Path)
	case TargetSchemeQUIC:
		return proxy_quic.Dial(ctx, t.Host, t.PeerID)
	default:
		return nil, errors.Errorf("unsupported runtime target scheme %q", t.Scheme)
	}
}

// dialSSHUnixSocket tunnels a remote Unix socket over ssh -W as a net.Conn.
func dialSSHUnixSocket(ctx context.Context, host, remoteSock string) (net.Conn, error) {
	// Reject leading dashes to prevent ssh option injection.
	if strings.HasPrefix(host, "-") {
		return nil, errors.Errorf("invalid ssh host %q", host)
	}
	if strings.HasPrefix(remoteSock, "-") {
		return nil, errors.Errorf("invalid ssh socket path %q", remoteSock)
	}

	// Spawn ssh in batch mode forwarding stdin/stdout to the remote Unix socket.
	cmd := exec.CommandContext(ctx, "ssh",
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=10",
		"-W", remoteSock,
		"--", host,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, errors.Wrap(err, "ssh stdin pipe")
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Wrap(err, "ssh stdout pipe")
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Wrapf(err, "start ssh tunnel to %s", host)
	}
	return &sshStdioConn{cmd: cmd, r: stdout, w: stdin, addr: dummyAddr(host)}, nil
}

// expandHome expands a leading ~/ prefix against the user's home directory.
func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// sshStdioConn adapts an ssh -W child process's stdin/stdout pipes to net.Conn.
type sshStdioConn struct {
	// cmd is the running ssh subprocess.
	cmd *exec.Cmd
	// r reads bytes from the remote socket via ssh stdout.
	r io.ReadCloser
	// w writes bytes to the remote socket via ssh stdin.
	w io.WriteCloser
	// addr identifies the remote SSH target for net.Conn metadata.
	addr dummyAddr
	// closeOnce ensures Close tears down the subprocess once.
	closeOnce sync.Once
}

// Read reads from the remote socket stream.
func (c *sshStdioConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// Write writes to the remote socket stream.
func (c *sshStdioConn) Write(p []byte) (int, error) { return c.w.Write(p) }

// Close closes the pipes and terminates the ssh subprocess.
func (c *sshStdioConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		_ = c.w.Close()
		_ = c.r.Close()
		if c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		err = c.cmd.Wait()
	})
	return err
}

// LocalAddr returns a placeholder local net.Addr.
func (c *sshStdioConn) LocalAddr() net.Addr { return dummyAddr("local") }

// RemoteAddr returns the SSH target address.
func (c *sshStdioConn) RemoteAddr() net.Addr { return c.addr }

// SetDeadline is a no-op for stdio-backed SSH pipes.
func (c *sshStdioConn) SetDeadline(time.Time) error { return nil }

// SetReadDeadline is a no-op for stdio-backed SSH pipes.
func (c *sshStdioConn) SetReadDeadline(time.Time) error { return nil }

// SetWriteDeadline is a no-op for stdio-backed SSH pipes.
func (c *sshStdioConn) SetWriteDeadline(time.Time) error { return nil }

// dummyAddr implements net.Addr for SSH stdio connections.
type dummyAddr string

// Network returns the ssh network name.
func (a dummyAddr) Network() string { return "ssh" }

// String returns the target label.
func (a dummyAddr) String() string { return string(a) }

// _ verifies sshStdioConn implements net.Conn.
var _ net.Conn = (*sshStdioConn)(nil)
