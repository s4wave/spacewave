//go:build !js

package s4wave_flowgraph_test

import (
	"context"

	"github.com/aperturerobotics/starpc/echo"
)

// prefixEchoServer implements echo.SRPCEchoerServer by prefixing each echoed
// body with its replica label so callers can prove which Device copy served
// an OpenNodePort RPC.
type prefixEchoServer struct {
	// EchoServer handles the streaming echo methods unused by unary tests.
	*echo.EchoServer
	// prefix identifies the replica Device serving this port.
	prefix string
}

// newPrefixEchoServer constructs an Echoer that tags replies with prefix.
func newPrefixEchoServer(prefix string) *prefixEchoServer {
	return &prefixEchoServer{EchoServer: echo.NewEchoServer(nil), prefix: prefix}
}

// Echo returns the request body prefixed with the replica label.
func (s *prefixEchoServer) Echo(_ context.Context, msg *echo.EchoMsg) (*echo.EchoMsg, error) {
	return &echo.EchoMsg{Body: s.prefix + ":" + msg.GetBody()}, nil
}

// _ is a type assertion
var _ echo.SRPCEchoerServer = (*prefixEchoServer)(nil)
