package stream_listening

import (
	"context"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	ma "github.com/aperturerobotics/go-multiaddr"
	manet "github.com/aperturerobotics/go-multiaddr/net"
	"github.com/aperturerobotics/util/ioproxy"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/sirupsen/logrus"
)

// openStreamTimeout is the amount of time to wait for the stream to be opened.
const openStreamTimeout = time.Second * 10

// Controller implements the listening controller. The controller listens on a
// multiaddress and forwards incoming connections as streams to the target peer
// with the configured protocol ID attached.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// conf is the config.
	conf *Config
	// bus is the controller bus.
	bus bus.Bus

	// listenMa is the listen multiaddr.
	listenMa ma.Multiaddr
	// localPeerID is the local peer id.
	localPeerID peer.ID
	// remotePeerID is the remote peer id.
	remotePeerID peer.ID
	// protocolID is the protocol ID to use.
	protocolID protocol.ID
}

// NewController constructs a new listening controller.
func NewController(
	le *logrus.Entry,
	conf *Config,
	bus bus.Bus,
) (*Controller, error) {
	// Parse the network address the stream controller will listen on.
	listenMa, err := conf.ParseListenMultiaddr()
	if err != nil {
		return nil, err
	}

	// Resolve the local peer identity used to open forwarded streams.
	localPeerID, err := conf.ParseLocalPeerID()
	if err != nil {
		return nil, err
	}

	// Resolve the remote peer receiving forwarded streams.
	remotePeerID, err := conf.ParseRemotePeerID()
	if err != nil {
		return nil, err
	}

	// Validate the protocol attached to forwarded streams.
	pid := protocol.ID(conf.GetProtocolId())
	if err := pid.Validate(); err != nil {
		return nil, err
	}

	return &Controller{
		le:       le.WithField("listen-addr", listenMa.String()),
		conf:     conf,
		bus:      bus,
		listenMa: listenMa,

		localPeerID:  localPeerID,
		remotePeerID: remotePeerID,
		protocolID:   pid,
	}, nil
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"listening controller",
	)
}

// Execute executes the listening controller.
func (c *Controller) Execute(ctx context.Context) error {
	// Listen on the configured multiaddress.
	le := c.le
	listener, err := manet.Listen(c.listenMa)
	if err != nil {
		return err
	}
	defer listener.Close()

	// Start accepting connections while the listener remains active.
	errCh := make(chan error, 1)
	go func() {
		errCh <- c.acceptPump(ctx, listener)
	}()

	// Wait for cancellation or an accept-loop failure.
	le.Debug("listening on multiaddr")
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errCh:
		return err
	}
}

// acceptPump accepts incoming connections.
func (c *Controller) acceptPump(ctx context.Context, listener manet.Listener) error {
	for {
		// Accept each incoming connection and hand it to a stream routine.
		conn, err := listener.Accept()
		if err != nil {
			return err
		}

		// Log and dispatch the accepted connection.
		c.le.Debug("accepted connection")
		go c.handleConn(ctx, conn)
	}
}

// handleConn handles a connection.
func (c *Controller) handleConn(ctx context.Context, conn manet.Conn) {
	// Bound stream establishment and release its timeout context on return.
	openCtx, openCtxCancel := context.WithTimeout(ctx, openStreamTimeout)
	defer openCtxCancel()

	// Open the configured mounted stream for the remote endpoint.
	opts := stream.OpenOpts{}
	mstrm, rel, err := link.OpenStreamWithPeerEx(
		openCtx,
		c.bus,
		c.protocolID,
		c.localPeerID,
		c.remotePeerID,
		c.conf.GetTransportId(),
		opts,
	)
	if err != nil {
		conn.Close()
		c.le.WithError(err).Warn("unable to open stream to handle conn")
		return
	}

	// Close both ends when the controller stops. Closing them ends the proxy.
	strm := mstrm.GetStream()
	stop := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		_ = strm.Close()
	})

	// Proxy the network connection through the mounted stream.
	ioproxy.ProxyStreams(conn, strm, func() {
		stop()
		rel()
		_ = conn.Close()
	})
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	return nil, nil
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
