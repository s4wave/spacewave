//go:build !js

package camera

import (
	"context"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/callback"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/camera/v4l2"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/media/testpattern"
	"github.com/s4wave/spacewave/media/track"
	track_server "github.com/s4wave/spacewave/media/track/server"
	"github.com/s4wave/spacewave/net/protocol"
)

// version is the camera controller version.
var version = controller.MustParseVersion("0.0.1")

// FactoryOption configures a camera Factory.
type FactoryOption func(*Factory)

// WithKeyMounter configures the Space key mounter used when a camera seals
// frames with a Space key epoch engine.
func WithKeyMounter(mountKeys track.KeyMounter) FactoryOption {
	return func(f *Factory) {
		f.mountKeys = mountKeys
	}
}

// Factory builds the camera controller on a Session bus.
type Factory struct {
	// b is the Session bus serving camera streams.
	b bus.Bus
	// mountKeys resolves Space frame keys when FrameKeyEngineId is set.
	mountKeys track.KeyMounter
}

// NewFactory builds a camera factory for the Session bus.
func NewFactory(b bus.Bus, opts ...FactoryOption) *Factory {
	f := &Factory{b: b}
	for _, opt := range opts {
		if opt != nil {
			opt(f)
		}
	}
	return f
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
	spaceID, keyEngineID := cfg.GetSpaceId(), cfg.GetFrameKeyEngineId()
	admit := track.AuthorizeAccountSessionPeer
	if spaceID != "" {
		admit = track.SpaceReaders(spaceID)
	}
	info := controller.NewInfo(ControllerID, version, "device camera controller")
	le := opts.GetLogger().WithField("controller", ControllerID)

	// Open one view-only source for this controller execution.
	return callback.NewCallbackController(info, func(ctx context.Context) error {
		// Follow the Space's key epochs before opening the camera, so a
		// Space that cannot supply keys never serves plaintext frames.
		var keys track.KeyProvider
		if keyEngineID != "" {
			if f.mountKeys == nil {
				return errors.New("camera factory has no space key mounter configured")
			}
			_, ring, release, err := f.mountKeys(ctx, f.b, keyEngineID)
			if err != nil {
				return err
			}
			if release != nil {
				defer release()
			}
			if ring == nil {
				return errors.New("camera space key mounter returned nil key provider")
			}
			keys = ring
		}

		// Open the configured camera source and its pending-frame window.
		source, window, err := openSource(ctx, device, pattern)
		if err != nil {
			return err
		}

		// Seal each frame once before fan-out to viewers and relays.
		if keys != nil {
			source = track.NewEncryptingSource(source, spaceID, keys)
		}
		return track_server.Serve(ctx, le, f.b, admit, id, source, window, nil)
	}, nil, nil), nil
}

// openSource opens the camera's frame source and returns the window its track
// uses: the JPEG test pattern when device is empty, an HTTP(S) MJPEG stream
// when device is a URL, and otherwise a local V4L2 device.
func openSource(ctx context.Context, device string, pattern TestPattern) (track.Source, int, error) {
	// With no device configured, serve the selected JPEG pattern.
	if device == "" {
		if pattern == TestPattern_TEST_PATTERN_TAGS {
			source, err := testpattern.NewTagSource(ctx)
			if err != nil {
				return nil, 0, err
			}
			return frametrack.TrackSource(source), 1, nil
		}
		return frametrack.TrackSource(testpattern.NewJPEGSource()), 1, nil
	}

	// Serve an HTTP(S) MJPEG stream when device is a URL.
	if strings.HasPrefix(device, "http://") || strings.HasPrefix(device, "https://") {
		return frametrack.TrackSource(newHTTPMJPEGSource(device)), 1, nil
	}

	// Serve the device's negotiated compressed frames, using a 2-frame
	// window for grouped JPEG streams so frames flow continuously over one
	// QUIC stream while bounding latency, and 4 for H.264 deltas.
	source, err := v4l2.NewSource(device)
	if err != nil {
		return nil, 0, err
	}
	window := 4
	if codec, ok := source.(interface{ Codec() frametrack.Codec }); ok && codec.Codec() == frametrack.Codec_CODEC_JPEG {
		window = 2
	}
	return frametrack.TrackSource(source), window, nil
}

// GetVersion returns the camera controller version.
func (f *Factory) GetVersion() controller.Version {
	return version
}

// _ is a type assertion.
var _ controller.Factory = (*Factory)(nil)
