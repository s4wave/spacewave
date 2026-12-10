package wifiaware

import (
	"context"
	"net"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	"github.com/s4wave/spacewave/net/transport/common/pconn"
	"github.com/sirupsen/logrus"
)

// Transport implements a Wi-Fi Aware (NAN) bifrost transport by wrapping a
// NAN IPv6 link-local PacketConn in pconn.Transport and tagging every link
// with link.PathLocal.
type Transport struct {
	*pconn.Transport

	// driver is the underlying Wi-Fi Aware platform driver.
	driver Driver
	// pc is the bound NAN IPv6 link-local packet connection.
	pc net.PacketConn
	// pathHandler wraps established and lost links to report PathLocal.
	pathHandler *pathLocalHandler
}

// NewTransport constructs a Wi-Fi Aware transport backed by driver.
// It checks driver.Available(ctx) and binds a NAN IPv6 link-local PacketConn
// via driver.Start(ctx), returning ErrUnsupported immediately on unsupported
// platforms without blocking.
func NewTransport(
	ctx context.Context,
	le *logrus.Entry,
	privKey crypto.PrivKey,
	handler transport.TransportHandler,
	pconnOpts *pconn.Opts,
	uuid uint64,
	driver Driver,
	staticPeerMap map[string]*dialer.DialerOpts,
) (*Transport, error) {
	// Require a driver and verify platform support before opening a socket.
	if driver == nil {
		return nil, ErrUnsupported
	}
	if err := driver.Available(ctx); err != nil {
		return nil, err
	}

	// Bind an IPv6 link-local PacketConn on the NAN data interface.
	pc, err := driver.Start(ctx)
	if err != nil {
		return nil, err
	}

	// Wrap the transport handler so every produced link reports link.PathLocal.
	wrappedHandler := newPathLocalHandler(handler)
	pct, err := pconn.NewTransport(
		ctx,
		le,
		privKey,
		wrappedHandler,
		pconnOpts,
		uuid,
		pc,
		driver.ResolveAddr,
		staticPeerMap,
	)
	if err != nil {
		_ = pc.Close()
		return nil, errors.Wrap(err, "build wifiaware pconn transport")
	}

	// Return the initialized Wi-Fi Aware transport.
	return &Transport{
		Transport:   pct,
		driver:      driver,
		pc:          pc,
		pathHandler: wrappedHandler,
	}, nil
}

// MatchTransportType reports whether transportType matches Wi-Fi Aware.
func (t *Transport) MatchTransportType(transportType string) bool {
	return transportType == TransportType
}

// LocalAddr returns the bound NAN IPv6 link-local packet address.
func (t *Transport) LocalAddr() net.Addr {
	return t.pc.LocalAddr()
}

// Driver returns the underlying Wi-Fi Aware driver.
func (t *Transport) Driver() Driver {
	return t.driver
}

// DialPeer dials peerID at addr over the NAN packet connection and returns the
// link wrapped to report link.PathLocal.
func (t *Transport) DialPeer(ctx context.Context, peerID peer.ID, addr string) (link.Link, bool, error) {
	lnk, retry, err := t.Transport.DialPeer(ctx, peerID, addr)
	if err != nil || lnk == nil {
		return lnk, retry, err
	}
	return t.pathHandler.lookupOrWrap(lnk), retry, nil
}

// Close closes the underlying NAN packet connection and pconn transport.
func (t *Transport) Close() error {
	_ = t.pc.Close()
	return t.Transport.Close()
}

var (
	// _ is a type assertion.
	_ transport.Transport = (*Transport)(nil)
	// _ is a type assertion.
	_ dialer.TransportDialer = (*Transport)(nil)
)
