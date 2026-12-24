// Package guestbridge defines the persistent muxed virtio-vsock / Unix domain
// socket GuestBridge protocol and transport used for zero-SSH guest console,
// command execution, and capability-scoped Space RPC forwarding.
package guestbridge

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

const (
	// ProtocolVersion identifies the current GuestBridge wire protocol version.
	ProtocolVersion = "guestbridge-v1"
	// DefaultVsockPort is the default virtio-vsock port served by GuestBridge
	// inside KVM guests.
	DefaultVsockPort uint32 = 4242
	// CapabilityExec advertises command execution support.
	CapabilityExec = "exec"
	// CapabilityTerminal advertises interactive PTY terminal support.
	CapabilityTerminal = "terminal"
	// CapabilityMount advertises guest mounts of trees the host serves.
	CapabilityMount = "mount"
	// CapabilitySpaceRPC advertises single-Space scoped RPC forwarding support.
	CapabilitySpaceRPC = "space-rpc"
	// CapabilityUIInspect advertises headless UI inspection, CDP tunnel, and
	// input injection support.
	CapabilityUIInspect = "ui-inspect"
	// CapabilityCommand advertises supervised commands, which outlive the calls
	// and connections that use them.
	CapabilityCommand = "command"
	// GitSocketPath is the Unix socket inside a sandbox where the host serves
	// the Git RPCs of the checkout mounted there.
	GitSocketPath = "/run/spacewave/git.sock"
)

// TransportKind selects the underlying byte stream transport for GuestBridge.
type TransportKind string

const (
	// TransportUnix carries GuestBridge over a private Unix domain socket.
	TransportUnix TransportKind = "unix"
	// TransportVsock carries GuestBridge over Linux virtio-vsock (AF_VSOCK).
	TransportVsock TransportKind = "vsock"
)

// Address identifies a GuestBridge endpoint over either a private Unix domain
// socket or Linux virtio-vsock.
type Address struct {
	// Kind selects whether this endpoint uses Unix sockets or virtio-vsock.
	Kind TransportKind
	// SocketPath is the filesystem path when Kind is TransportUnix.
	SocketPath string
	// CID is the virtio-vsock context identifier when Kind is TransportVsock.
	CID uint32
	// Port is the virtio-vsock port when Kind is TransportVsock.
	Port uint32
}

// ParseAddress parses a GuestBridge endpoint URI of the form
// "unix:///path/to/socket" or "vsock://<cid>:<port>".
func ParseAddress(raw string) (*Address, error) {
	// Reject empty addresses before inspecting the scheme prefix.
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("guestbridge: address is required")
	}

	// Parse Unix domain socket URIs.
	if path, ok := strings.CutPrefix(trimmed, "unix://"); ok {
		if strings.TrimSpace(path) == "" {
			return nil, errors.New("guestbridge: unix socket path is required")
		}
		return &Address{
			Kind:       TransportUnix,
			SocketPath: path,
		}, nil
	}

	// Parse virtio-vsock URIs of the form vsock://<cid>:<port>.
	if rest, ok := strings.CutPrefix(trimmed, "vsock://"); ok {
		cidStr, portStr, hasColon := strings.Cut(rest, ":")
		if !hasColon {
			return nil, errors.Errorf("guestbridge: invalid vsock address %q", raw)
		}
		cid, err := strconv.ParseUint(strings.TrimSpace(cidStr), 10, 32)
		if err != nil {
			return nil, errors.Wrapf(err, "guestbridge: parse vsock cid in %q", raw)
		}
		port, err := strconv.ParseUint(strings.TrimSpace(portStr), 10, 32)
		if err != nil || port == 0 {
			return nil, errors.Errorf("guestbridge: invalid vsock port in %q", raw)
		}
		return &Address{
			Kind: TransportVsock,
			CID:  uint32(cid),
			Port: uint32(port),
		}, nil
	}
	return nil, errors.Errorf("guestbridge: unsupported address scheme in %q", raw)
}

// String formats the address as a canonical URI.
func (a *Address) String() string {
	if a == nil {
		return ""
	}
	switch a.Kind {
	case TransportUnix:
		return "unix://" + a.SocketPath
	case TransportVsock:
		return "vsock://" + strconv.FormatUint(uint64(a.CID), 10) + ":" + strconv.FormatUint(uint64(a.Port), 10)
	default:
		return ""
	}
}

// Dial connects to the GuestBridge endpoint over Unix domain socket or
// virtio-vsock.
func (a *Address) Dial(ctx context.Context) (net.Conn, error) {
	// Dispatch to the configured transport implementation.
	if a == nil {
		return nil, errors.New("guestbridge: address is required")
	}
	switch a.Kind {
	case TransportUnix:
		var d net.Dialer
		return d.DialContext(ctx, "unix", a.SocketPath)
	case TransportVsock:
		return dialVsock(ctx, a.CID, a.Port)
	default:
		return nil, errors.Errorf("guestbridge: unsupported transport %q", a.Kind)
	}
}

// Listen opens a listener for the GuestBridge endpoint over Unix domain socket
// or virtio-vsock.
func (a *Address) Listen() (net.Listener, error) {
	// Dispatch to the configured transport listener.
	if a == nil {
		return nil, errors.New("guestbridge: address is required")
	}
	switch a.Kind {
	case TransportUnix:
		if err := os.MkdirAll(filepath.Dir(a.SocketPath), 0o700); err != nil {
			return nil, errors.Wrap(err, "guestbridge: create socket directory")
		}
		_ = os.Remove(a.SocketPath)
		ln, err := net.Listen("unix", a.SocketPath)
		if err != nil {
			return nil, errors.Wrap(err, "guestbridge: listen unix socket")
		}
		_ = os.Chmod(a.SocketPath, 0o600)
		return ln, nil
	case TransportVsock:
		return listenVsock(a.CID, a.Port)
	default:
		return nil, errors.Errorf("guestbridge: unsupported transport %q", a.Kind)
	}
}
