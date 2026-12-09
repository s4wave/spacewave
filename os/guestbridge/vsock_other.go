//go:build !linux

package guestbridge

import (
	"context"
	"net"

	"github.com/pkg/errors"
)

// dialVsock reports that AF_VSOCK is available only on Linux hosts.
func dialVsock(_ context.Context, _, _ uint32) (net.Conn, error) {
	return nil, errors.New("guestbridge: AF_VSOCK requires Linux")
}

// listenVsock reports that AF_VSOCK is available only on Linux hosts.
func listenVsock(_, _ uint32) (net.Listener, error) {
	return nil, errors.New("guestbridge: AF_VSOCK requires Linux")
}
