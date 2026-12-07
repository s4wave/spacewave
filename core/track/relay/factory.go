package track_relay

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/callback"
	track_server "github.com/s4wave/spacewave/core/track/server"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
)

// version is the track relay controller version.
var version = controller.MustParseVersion("0.0.1")

// Factory builds the track relay controller on a Session bus.
type Factory struct {
	// b is the Session bus serving relayed tracks.
	b bus.Bus
}

// NewFactory builds a track relay factory for the Session bus.
func NewFactory(b bus.Bus) *Factory {
	return &Factory{b: b}
}

// GetConfigID returns the configuration ID the factory accepts.
func (f *Factory) GetConfigID() string {
	return ConfigID
}

// GetControllerID returns the track relay controller ID.
func (f *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig constructs the track relay controller configuration.
func (f *Factory) ConstructConfig() config.Config {
	return &Config{}
}

// Construct creates the controller that relays one upstream track to many viewers.
func (f *Factory) Construct(_ context.Context, conf config.Config, opts controller.ConstructOpts) (controller.Controller, error) {
	// Decode peer and protocol identifiers from the validated configuration.
	cfg := conf.(*Config)
	var localPeer, upstreamPeer peer.ID
	var err error
	if cfg.GetLocalPeerId() != "" {
		if localPeer, err = peer.IDB58Decode(cfg.GetLocalPeerId()); err != nil {
			return nil, err
		}
	}
	if cfg.GetUpstreamPeerId() != "" {
		if upstreamPeer, err = peer.IDB58Decode(cfg.GetUpstreamPeerId()); err != nil {
			return nil, err
		}
	}

	// Select Space reader admission when placed in a Space, else account sessions.
	admit := transport.AuthorizeAccountSessionPeer
	if cfg.GetSpaceId() != "" {
		admit = transport.SpaceReaders(cfg.GetSpaceId())
	}
	window := int(cfg.GetWindow())
	if window <= 0 {
		window = 1
	}
	info := controller.NewInfo(ControllerID, version, "track relay controller")
	le := opts.GetLogger().WithField("controller", ControllerID)

	// Serve the demand-driven passthrough source on the configured protocol.
	return callback.NewCallbackController(info, func(ctx context.Context) error {
		src := NewSource(le, f.b, localPeer, upstreamPeer, protocol.ID(cfg.GetUpstreamProtocolId()), window)
		return track_server.Serve(ctx, le, f.b, admit, protocol.ID(cfg.GetProtocolId()), src, window, nil)
	}, nil, nil), nil
}

// GetVersion returns the track relay controller version.
func (f *Factory) GetVersion() controller.Version {
	return version
}

// _ is a type assertion.
var _ controller.Factory = (*Factory)(nil)
