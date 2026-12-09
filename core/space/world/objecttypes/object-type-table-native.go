//go:build !tinygo && !goscript

package objecttypes

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox_checkpoint "github.com/s4wave/spacewave/forge/sandbox/checkpoint"
	s4wave_forge_world "github.com/s4wave/spacewave/sdk/forge/world"
	s4wave_org "github.com/s4wave/spacewave/sdk/org"
	s4wave_org_world "github.com/s4wave/spacewave/sdk/org/world"
	s4wave_secret_world "github.com/s4wave/spacewave/sdk/secret/world"
	s4wave_timeseries "github.com/s4wave/spacewave/sdk/timeseries"
	s4wave_timeseries_world "github.com/s4wave/spacewave/sdk/timeseries/world"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

var compiledObjectTypes = extendObjectTypes(commonObjectTypes, map[string]objecttype.ObjectType{
	space_world.SpaceSettingsTypeID:                  objecttype.NewObjectType(space_world.SpaceSettingsTypeID, spaceSettingsReadOnlyFactory),
	s4wave_org.OrgStateTypeID:                        s4wave_org_world.OrganizationType,
	s4wave_secret_world.SecretTypeID:                 s4wave_secret_world.SecretType,
	s4wave_timeseries.TypeID:                         s4wave_timeseries_world.TimeSeriesType,
	forge_sandbox_checkpoint.SandboxCheckpointTypeID: objecttype.NewObjectType(forge_sandbox_checkpoint.SandboxCheckpointTypeID, s4wave_forge_world.ForgeReadOnlyFactory),
})

func spaceSettingsReadOnlyFactory(
	ctx context.Context,
	le *logrus.Entry,
	b bus.Bus,
	engine world.Engine,
	ws world.WorldState,
	objectKey string,
) (srpc.Invoker, func(), error) {
	if ws == nil {
		return nil, nil, objecttype.ErrWorldStateRequired
	}
	return nil, func() {}, nil
}
