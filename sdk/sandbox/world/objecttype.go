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

// sandboxObjectFactory validates WorldState presence for spacewave/sandbox
// objects whose metadata and lifecycle state are read and mutated through
// World blocks and registered World operations.
func sandboxObjectFactory(
	_ context.Context,
	_ *logrus.Entry,
	_ bus.Bus,
	_ world.Engine,
	ws world.WorldState,
	_ string,
) (srpc.Invoker, func(), error) {
	if ws == nil {
		return nil, nil, objecttype.ErrWorldStateRequired
	}
	return nil, func() {}, nil
}
