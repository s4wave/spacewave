//go:build !js

package display

import (
	"context"
	"image"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/callback"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/display/gstencoder"
	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/core/frametrack"
	"github.com/s4wave/spacewave/core/testpattern"
	track_server "github.com/s4wave/spacewave/core/track/server"
	"github.com/s4wave/spacewave/core/transport"
)

// version is the display controller version.
var version = controller.MustParseVersion("0.0.1")

// Factory builds the display controller on the Device's Session bus.
type Factory struct {
	// b is the Session bus serving display streams.
	b bus.Bus
	// virtualSessions indexes sandbox virtual display sessions by capability ID.
	virtualSessions *display_virtual.SessionRegistry
}

// NewFactory builds the display factory for the Session bus.
func NewFactory(b bus.Bus) *Factory {
	return NewFactoryWithVirtualSessions(b, nil)
}

// NewFactoryWithVirtualSessions builds the display factory sharing sessions
// with sandbox virtual display publishers on the same host.
func NewFactoryWithVirtualSessions(b bus.Bus, sessions *display_virtual.SessionRegistry) *Factory {
	if sessions == nil {
		sessions = display_virtual.NewSessionRegistry()
	}
	return &Factory{
		b:               b,
		virtualSessions: sessions,
	}
}

// VirtualSessions returns the registry used to bind SOURCE_SANDBOX_VIRTUAL
// sessions on this display factory.
func (f *Factory) VirtualSessions() *display_virtual.SessionRegistry {
	return f.virtualSessions
}

// GetConfigID returns the configuration ID the factory accepts.
func (f *Factory) GetConfigID() string {
	return ConfigID
}

// GetControllerID returns the display controller ID.
func (f *Factory) GetControllerID() string {
	return ControllerID
}

// ConstructConfig constructs a display controller configuration for decoding.
func (f *Factory) ConstructConfig() config.Config {
	return &Config{}
}

// Construct creates the controller that runs the selected display source.
func (f *Factory) Construct(_ context.Context, config config.Config, opts controller.ConstructOpts) (controller.Controller, error) {
	// Validate the rendition before publishing the controller.
	conf := config.(*Config)
	if err := conf.Validate(); err != nil {
		return nil, err
	}
	codec := conf.GetCodec()
	id := ControlProtocolID(conf.GetCapabilityId())
	admit := transport.AuthorizeAccountSessionPeer
	if spaceID := conf.GetSpaceId(); spaceID != "" {
		admit = transport.SpaceReaders(spaceID)
	}
	info := controller.NewInfo(ControllerID, version, "device display controller")
	le := opts.GetLogger().WithField("controller", ControllerID)

	// serve runs source's track, applying each viewer's input to observe.
	serve := func(ctx context.Context, source frametrack.Source, window int, observe func(*frametrack.Input)) error {
		input := frametrack.ServeInput(le, frametrack.ObserveInput(observe))
		return track_server.Serve(ctx, le, f.b, admit, id, frametrack.TrackSource(source), window, input)
	}

	// Serve one source per controller execution. Only JPEG can repaint bars.
	return callback.NewCallbackController(info, func(ctx context.Context) error {
		// Bind Plasma capture and its track to the same portal session.
		if conf.GetSource() == Source_SOURCE_PLASMA {
			return servePlasma(ctx, le, f.b, id)
		}

		// Bind a sandbox headless Wayland VirtualDisplaySource and refcounted input sink.
		if conf.GetSource() == Source_SOURCE_SANDBOX_VIRTUAL {
			sess, ok := f.virtualSessions.Lookup(conf.GetCapabilityId())
			if !ok {
				return errors.Errorf("sandbox virtual display session %q is not registered", conf.GetCapabilityId())
			}
			window := 4
			if codec == frametrack.Codec_CODEC_JPEG {
				window = 1
			}
			input := frametrack.ServeInputWithEvents(le, sess.NewInput, sess.SubscribeCursor, sess.SubscribeAudio)
			return track_server.Serve(ctx, le, f.b, admit, id, frametrack.TrackSource(sess.Source()), window, input)
		}

		// Pass the GPU encoder's pictures straight through to the frame track.
		if conf.GetSource() == Source_SOURCE_GSTREAMER_TEST {
			source, err := gstencoder.OpenSource(ctx, gstencoder.Executable)
			if err != nil {
				return err
			}
			return serve(ctx, source, 4, func(*frametrack.Input) {})
		}

		// The pre-encoded clip takes input without changing its pictures.
		if codec == frametrack.Codec_CODEC_H264_AVC {
			return serve(ctx, testpattern.NewH264Source(), 4, func(*frametrack.Input) {})
		}

		// Draw the most recent pointer on the next JPEG from this source.
		source := testpattern.NewJPEGSource()
		return serve(ctx, source, 1, func(input *frametrack.Input) {
			if pointer := input.GetPointer(); pointer != nil {
				source.SetPointer(image.Pt(
					min(testpattern.Width-1, int(pointer.X*testpattern.Width)),
					min(testpattern.Height-1, int(pointer.Y*testpattern.Height)),
				))
			}
		})
	}, nil, nil), nil
}

// GetVersion returns the display controller version.
func (f *Factory) GetVersion() controller.Version {
	return version
}

// _ is a type assertion.
var _ controller.Factory = (*Factory)(nil)
