// Package s4wave_sandbox_world registers the spacewave/sandbox World
// ObjectType for both native and GoScript Spaces.
package s4wave_sandbox_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	s4wave_sandbox "github.com/s4wave/spacewave/sdk/sandbox"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// SandboxType is the ObjectType for spacewave/sandbox World objects.
var SandboxType = objecttype.NewObjectType(s4wave_sandbox.SandboxTypeID, sandboxObjectFactory)

// sandboxObjectFactory exposes SandboxResourceService for spacewave/sandbox
// objects so viewers can open terminals and run commands.
func sandboxObjectFactory(
	ctx context.Context,
	_ *logrus.Entry,
	b bus.Bus,
	_ world.Engine,
	ws world.WorldState,
	objectKey string,
) (srpc.Invoker, func(), error) {
	if ws == nil {
		return nil, nil, objecttype.ErrWorldStateRequired
	}
	resource := s4wave_sandbox.NewSandboxResource(
		b,
		ws,
		objecttype.SessionPeerIDFromContext(ctx),
		objecttype.SpaceIDFromContext(ctx),
		objectKey,
	)
	return resource.GetMux(), func() {}, nil
}
