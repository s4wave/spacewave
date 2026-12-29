package backup_flowgraph

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

const (
	// ScheduleStatusTypeID is the World ObjectType ID for backup schedule status sinks.
	ScheduleStatusTypeID = s4wave_backup.ScheduleStatusTypeID
	// DefaultStatusObjectKey is the default World object key updated by the status sink.
	DefaultStatusObjectKey = "backup/schedule-status"
)

// NewScheduleStatusBlock constructs an empty ScheduleStatus protobuf block.
func NewScheduleStatusBlock() block.Block {
	return &s4wave_backup.ScheduleStatus{}
}

// ReadScheduleStatus reads the Protobuf ScheduleStatus stored at key,
// returning nil when the object does not yet exist.
func ReadScheduleStatus(ctx context.Context, ws world.WorldState, key string) (*s4wave_backup.ScheduleStatus, error) {
	// Validate arguments and look up the World object.
	if ws == nil {
		return nil, ErrWorldStateRequired
	}
	if strings.TrimSpace(key) == "" {
		return nil, world.ErrEmptyObjectKey
	}
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil || !found {
		world.ReleaseObjectState(obj)
		return nil, err
	}
	defer world.ReleaseObjectState(obj)

	// Unmarshal the ScheduleStatus protobuf root block.
	var status *s4wave_backup.ScheduleStatus
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var unmarshalErr error
		status, unmarshalErr = block.UnmarshalBlock[s4wave_backup.ScheduleStatus](ctx, bcs)
		return unmarshalErr
	})
	if err != nil {
		return nil, errors.Wrapf(err, "read schedule status %q", key)
	}
	if status == nil {
		return &s4wave_backup.ScheduleStatus{}, nil
	}
	return status, nil
}

// WriteScheduleStatus creates or updates the Protobuf ScheduleStatus World
// object at key.
func WriteScheduleStatus(ctx context.Context, ws world.WorldState, key string, status *s4wave_backup.ScheduleStatus) error {
	// Validate arguments and normalize a nil status to an empty protobuf message.
	if ws == nil {
		return ErrWorldStateRequired
	}
	if strings.TrimSpace(key) == "" {
		return world.ErrEmptyObjectKey
	}
	if status == nil {
		status = &s4wave_backup.ScheduleStatus{}
	}

	// Create the object when absent or update its protobuf root block in place.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil {
		world.ReleaseObjectState(obj)
		return err
	}
	if !found {
		world.ReleaseObjectState(obj)
		created, _, createErr := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
			bcs.SetBlock(status, true)
			return nil
		})
		world.ReleaseObjectState(created)
		if createErr != nil {
			return errors.Wrapf(createErr, "create schedule status %q", key)
		}
		return world_types.SetObjectType(ctx, ws, key, ScheduleStatusTypeID)
	}
	defer world.ReleaseObjectState(obj)
	_, _, err = world.AccessObjectState(ctx, obj, true, func(bcs *block.Cursor) error {
		bcs.SetBlock(status, true)
		return nil
	})
	if err != nil {
		return errors.Wrapf(err, "update schedule status %q", key)
	}
	return world_types.SetObjectType(ctx, ws, key, ScheduleStatusTypeID)
}

// _ is a type assertion.
var _ block.Block = (*s4wave_backup.ScheduleStatus)(nil)
