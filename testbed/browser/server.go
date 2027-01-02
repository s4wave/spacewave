//go:build !js

package browser_testbed

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/aperturerobotics/go-websocket"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/sirupsen/logrus"
)

// Server exposes an srpc.Mux over WebSocket for browser E2E tests.
type Server struct {
	le  *logrus.Entry
	mux srpc.Mux

	// mu guards the running server's fields.
	mu sync.Mutex
	// httpServer is the running HTTP server, or nil when stopped.
	httpServer *http.Server
	// cancel ends the running server's WebSocket sessions.
	cancel context.CancelFunc
	// port is the running server's port, or 0 when stopped.
	port int
}

// NewServer creates a new Server with the given mux.
func NewServer(le *logrus.Entry, mux srpc.Mux) *Server {
	return &Server{
		le:  le,
		mux: mux,
	}
}

// Start starts the WebSocket server on an available loopback port. Sessions end
// when ctx is canceled or Stop is called.
func (s *Server) Start(ctx context.Context) (int, error) {
	// Serialize startup with Stop.
	s.mu.Lock()
	defer s.mu.Unlock()

	// Reject a duplicate start without replacing the active listener.
	if s.httpServer != nil {
		return 0, errors.New("server already running")
	}

	// Serve the RPC mux at the browser WebSocket endpoint.
	handler, err := srpc.NewHTTPServer(s.mux, "/ws", &websocket.AcceptOptions{
		InsecureSkipVerify: true, // browser tests accept clients from ephemeral origins.
	})
	if err != nil {
		return 0, errors.Wrap(err, "failed to create HTTP server")
	}

	// Bind an ephemeral loopback listener for the browser client.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, errors.Wrap(err, "failed to create listener")
	}

	// Configure the HTTP server. Shutdown does not track upgraded connections,
	// so the sessions take a context that Stop cancels.
	serveCtx, cancel := context.WithCancel(ctx)
	httpServer := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: time.Second * 30,
		BaseContext:       func(net.Listener) context.Context { return serveCtx },
	}
	s.httpServer = httpServer
	s.cancel = cancel
	s.port = listener.Addr().(*net.TCPAddr).Port

	// Serve requests until Stop shuts down the HTTP server.
	s.le.Infof("browser test server listening on port %d", s.port)
	go func() {
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			s.le.Errorf("HTTP server error: %v", err)
		}
	}()

	return s.port, nil
}

// Stop ends every session and stops the server.
func (s *Server) Stop(ctx context.Context) error {
	// Serialize shutdown with Start.
	s.mu.Lock()
	defer s.mu.Unlock()

	// Leave the server unchanged when it is not running.
	if s.httpServer == nil {
		return nil
	}

	// Mark the server stopped, then end its sessions and its listener.
	httpServer, cancel := s.httpServer, s.cancel
	s.httpServer, s.cancel, s.port = nil, nil, 0
	cancel()
	return httpServer.Shutdown(ctx)
}

// GetPort returns the port the server is listening on, or 0 if not running.
func (s *Server) GetPort() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.port
}
