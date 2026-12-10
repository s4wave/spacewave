package wifiaware

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	"github.com/s4wave/spacewave/net/transport/common/pconn"
	tc "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/sirupsen/logrus"
)

// Config configures a Wi-Fi Aware transport controller.
type Config struct {
	// TransportPeerID constrains which local peer identity the controller binds.
	TransportPeerID peer.ID
	// Driver is the Wi-Fi Aware driver instance to use. When nil, the platform
	// default driver is used.
	Driver Driver
	// PacketOpts configures the underlying QUIC/pconn transport.
	PacketOpts *pconn.Opts
	// Dialers holds optional static peer dial addresses.
	Dialers map[string]*dialer.DialerOpts
	// Verbose enables verbose transport controller logging.
	Verbose bool
}

// NewController builds a transport controller backed by Wi-Fi Aware.
func NewController(le *logrus.Entry, b bus.Bus, conf *Config, opts ...tc.Option) (*tc.Controller, error) {
	// Resolve configuration defaults.
	if conf == nil {
		conf = &Config{}
	}
	drv := conf.Driver
	if drv == nil {
		drv = NewDefaultDriver(le)
	}

	// Construct the transport controller around the Wi-Fi Aware transport.
	return tc.NewController(
		le,
		b,
		controller.NewInfo(ControllerID, Version, "wi-fi aware transport"),
		conf.TransportPeerID,
		conf.Verbose,
		func(
			ctx context.Context,
			le *logrus.Entry,
			pkey crypto.PrivKey,
			handler transport.TransportHandler,
		) (transport.Transport, error) {
			return NewTransport(
				ctx,
				le,
				pkey,
				handler,
				conf.PacketOpts,
				0,
				drv,
				conf.Dialers,
			)
		},
		opts...,
	), nil
}
