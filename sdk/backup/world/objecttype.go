// Package s4wave_backup_world registers Mac backup ObjectTypes in the Space World.
package s4wave_backup_world

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// MachineProfileTypeID is the World ObjectType ID for backup/machine-profile.
const MachineProfileTypeID = s4wave_backup.MachineProfileTypeID

// BackupSnapshotTypeID is the World ObjectType ID for backup/snapshot.
const BackupSnapshotTypeID = s4wave_backup.BackupSnapshotTypeID

// MachineProfileType is the ObjectType for backup/machine-profile objects.
var MachineProfileType = objecttype.NewObjectType(MachineProfileTypeID, backupReadOnlyFactory)

// BackupSnapshotType is the ObjectType for immutable backup/snapshot objects.
var BackupSnapshotType = objecttype.NewObjectType(BackupSnapshotTypeID, backupReadOnlyFactory)

// backupReadOnlyFactory exposes backup World objects for direct block state
// reads without spawning a per-object RPC server.
func backupReadOnlyFactory(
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
