// Package s4wave_backup_world registers Mac backup ObjectTypes in the Space World.
package s4wave_backup_world

import (
	"context"
	"math"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
	s4wave_flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// MachineProfileTypeID is the World ObjectType ID for backup/machine-profile.
const MachineProfileTypeID = s4wave_backup.MachineProfileTypeID

// BackupSnapshotTypeID is the World ObjectType ID for backup/snapshot.
const BackupSnapshotTypeID = s4wave_backup.BackupSnapshotTypeID

// MachineProfileType is the ObjectType for backup/machine-profile objects.
// Its resource serves Flowgraph timer EventSourceService backed by RealClock.
var MachineProfileType = NewMachineProfileObjectType(nil)

// BackupSnapshotType is the ObjectType for immutable backup/snapshot objects.
var BackupSnapshotType = objecttype.NewObjectType(BackupSnapshotTypeID, backupReadOnlyFactory)

// NewMachineProfileObjectType builds the backup/machine-profile ObjectType
// using clock for its Flowgraph timer EventSourceService. A nil clock defaults
// to RealClock.
func NewMachineProfileObjectType(clock s4wave_flowgraph_timer.Clock) objecttype.ObjectType {
	// Resolve the clock once so every opened resource shares the same time source.
	if clock == nil {
		clock = s4wave_flowgraph_timer.NewRealClock()
	}

	// Build a factory serving EventSourceService with the profile interval fallback.
	factory := func(
		_ context.Context,
		_ *logrus.Entry,
		_ bus.Bus,
		_ world.Engine,
		ws world.WorldState,
		objectKey string,
	) (srpc.Invoker, func(), error) {
		// Require WorldState so the timer can inspect MachineProfile.schedule_interval_seconds.
		if ws == nil {
			return nil, nil, objecttype.ErrWorldStateRequired
		}

		// Register the deterministic Flowgraph timer EventSourceService on a fresh mux.
		src := s4wave_flowgraph_timer.NewSource(clock, objectKey, func(ctx context.Context) (time.Duration, error) {
			// Load the MachineProfile so its configured schedule interval applies when set.
			profile, err := s4wave_backup.ReadMachineProfile(ctx, ws, objectKey)
			if err != nil {
				return 0, err
			}

			// Bound ScheduleIntervalSeconds before converting to time.Duration.
			const maxSeconds = uint64(math.MaxInt64 / int64(time.Second))
			if secs := profile.GetScheduleIntervalSeconds(); secs > 0 {
				if secs > maxSeconds {
					return 0, s4wave_flowgraph_timer.ErrInvalidSchedule
				}
				return time.Duration(secs) * time.Second, nil
			}
			return 0, nil
		})
		mux := srpc.NewMux()
		if err := flowgraph_eventsource.SRPCRegisterEventSourceService(mux, src); err != nil {
			return nil, nil, err
		}
		return mux, func() {}, nil
	}
	return machineProfileObjectType{
		ObjectType: objecttype.NewObjectType(MachineProfileTypeID, factory),
	}
}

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
