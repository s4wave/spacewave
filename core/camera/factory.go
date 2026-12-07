//go:build !js

package camera

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/callback"
	"github.com/s4wave/spacewave/core/camera/v4l2"
	"github.com/s4wave/spacewave/core/frametrack"
	"github.com/s4wave/spacewave/core/testpattern"
	track_server "github.com/s4wave/spacewave/core/track/server"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/protocol"
)

// version is the camera controller version.
var version = controller.MustParseVersion("0.0.1")

// Factory builds the camera controller on a Session bus.
type Factory struct {
	// b is the Session bus serving camera streams.
	b bus.Bus
}

// NewFactory builds a camera factory for the Session bus.
func NewFactory(b bus.Bus) *Factory {
	return &Factory{b: b}
}

// GetConfigID returns the configuration ID the factory accepts.
func (f *Factory) GetConfigID() string {
	return ConfigID
}

// GetControllerID returns the camera controller ID.
func (f *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig constructs the camera controller configuration.
func (f *Factory) ConstructConfig() config.Config {
	return &Config{}
}

// Construct creates the controller that serves one track while it executes.
func (f *Factory) Construct(_ context.Context, conf config.Config, opts controller.ConstructOpts) (controller.Controller, error) {
	// Bind the configured camera source and protocol to this Session bus.
	cfg := conf.(*Config)
	device, pattern, id := cfg.GetDevice(), cfg.GetPattern(), protocol.ID(cfg.GetProtocolId())
	admit := transport.AuthorizeAccountSessionPeer
	if spaceID := cfg.GetSpaceId(); spaceID != "" {
		admit = transport.SpaceReaders(spaceID)
	}
	info := controller.NewInfo(ControllerID, version, "device camera controller")
	le := opts.GetLogger().WithField("controller", ControllerID)

	// Open one view-only source for this controller execution.
	return callback.NewCallbackController(info, func(ctx context.Context) error {
		// With no device configured, serve the selected JPEG pattern.
		if device == "" {
			if pattern == TestPattern_TEST_PATTERN_TAGS {
				source, err := testpattern.NewTagSource(ctx)
				if err != nil {
					return err
				}
				return track_server.Serve(ctx, le, f.b, admit, id, frametrack.TrackSource(source), 1, nil)
			}
			return track_server.Serve(ctx, le, f.b, admit, id, frametrack.TrackSource(testpattern.NewJPEGSource()), 1, nil)
		}

		// Serve an HTTP(S) MJPEG stream when device is a URL, otherwise a local V4L2 device.
		if strings.HasPrefix(device, "http://") || strings.HasPrefix(device, "https://") {
			return track_server.Serve(ctx, le, f.b, admit, id, frametrack.TrackSource(newHTTPMJPEGSource(device)), 1, nil)
		}

		// Serve the device's negotiated compressed frames, using a 2-frame
		// window for grouped JPEG streams so frames flow continuously over one
		// QUIC stream while bounding latency, and 4 for H.264 deltas.
		source, err := v4l2.NewSource(device)
		if err != nil {
			return err
		}
		window := 4
		if codec, ok := source.(interface{ Codec() frametrack.Codec }); ok && codec.Codec() == frametrack.Codec_CODEC_JPEG {
			window = 2
		}
		return track_server.Serve(ctx, le, f.b, admit, id, frametrack.TrackSource(source), window, nil)
	}, nil, nil), nil
}

// GetVersion returns the camera controller version.
func (f *Factory) GetVersion() controller.Version {
	return version
}

// _ is a type assertion.
var _ controller.Factory = (*Factory)(nil)
