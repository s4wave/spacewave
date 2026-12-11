//go:build !tinygo && !js && !wasip1

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/core/display"
	display_virtual "github.com/s4wave/spacewave/core/display/virtual"
	"github.com/s4wave/spacewave/core/frametrack"
	"github.com/sirupsen/logrus"
)

// startVirtualDisplayController starts a core/display SOURCE_SANDBOX_VIRTUAL
// controller on b for capabilityID and returns its release function.
func startVirtualDisplayController(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	sessions *display_virtual.SessionRegistry,
	capabilityID string,
) (func(), error) {
	// Skip bus controller launch in unit tests without a Session bus.
	if b == nil {
		return func() {}, nil
	}
	conf := &display.Config{
		Codec:        frametrack.Codec_CODEC_JPEG,
		CapabilityId: capabilityID,
		Source:       display.Source_SOURCE_SANDBOX_VIRTUAL,
	}
	ctrl, err := display.NewFactoryWithVirtualSessions(b, sessions).Construct(
		ctx,
		conf,
		controller.ConstructOpts{Logger: le},
	)
	if err != nil {
		return nil, err
	}
	return b.AddController(ctx, ctrl, nil)
}
