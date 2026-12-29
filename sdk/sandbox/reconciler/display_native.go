//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/media/display"
	display_virtual "github.com/s4wave/spacewave/media/display/virtual"
	"github.com/s4wave/spacewave/media/frametrack"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// startVirtualDisplayController starts a media/display SOURCE_SANDBOX_VIRTUAL
// controller on the Session transport bus for peerID and returns its control
// protocol ID and release function.
func startVirtualDisplayController(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	peerID peer.ID,
	spaceID string,
	sessions *display_virtual.SessionRegistry,
	capabilityID string,
) (string, func(), error) {
	// Derive the control protocol ID for the virtual display capability.
	protocolID := string(display.ControlProtocolID(capabilityID))

	// Skip bus controller launch in unit tests without a Session bus.
	if b == nil {
		return protocolID, func() {}, nil
	}

	// Borrow the Session's Bifrost transport bus so incoming display streams
	// reach the controller on this Device peer.
	transportBus, releaseTransport, err := transport.ResolveSessionBus(ctx, b, peerID, nil)
	if err != nil {
		return "", nil, err
	}
	conf := &display.Config{
		Codec:        frametrack.Codec_CODEC_H264_AVC,
		CapabilityId: capabilityID,
		Source:       display.Source_SOURCE_SANDBOX_VIRTUAL,
		SpaceId:      spaceID,
	}
	ctrl, err := display.NewFactoryWithVirtualSessions(transportBus, sessions).Construct(
		ctx,
		conf,
		controller.ConstructOpts{Logger: le},
	)
	if err != nil {
		releaseTransport()
		return "", nil, err
	}
	ctrlRelease, err := transportBus.AddController(ctx, ctrl, func(exitErr error) {
		if exitErr != nil && ctx.Err() == nil {
			le.WithError(exitErr).WithField("capability-id", capabilityID).Warn("sandbox virtual display controller exited")
		}
	})
	if err != nil {
		releaseTransport()
		return "", nil, err
	}
	return protocolID, func() {
		ctrlRelease()
		releaseTransport()
	}, nil
}
