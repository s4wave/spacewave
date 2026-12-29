package backup_flowgraph

import (
	"context"

	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_backup_world "github.com/s4wave/spacewave/sdk/backup/world"
	s4wave_flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// scheduleObjectTypeControllerID identifies ScheduleObjectTypeController on the bus.
const scheduleObjectTypeControllerID = "backup/flowgraph/schedule-object-type"

// ScheduleObjectTypeController resolves LookupObjectType and
// LookupObjectTypeMetadata for backup/machine-profile using an explicit Clock.
type ScheduleObjectTypeController struct {
	// objType is the configured backup/machine-profile ObjectType.
	objType objecttype.ObjectType
	// metadata is the static Flowgraph EventSource metadata for backup/machine-profile.
	metadata *s4wave_objecttype_registry.ObjectTypeMetadata
}

// NewScheduleObjectTypeController constructs a ScheduleObjectTypeController
// serving backup/machine-profile with clock (or RealClock when nil).
func NewScheduleObjectTypeController(clock s4wave_flowgraph_timer.Clock) *ScheduleObjectTypeController {
	objType := s4wave_backup_world.NewMachineProfileObjectType(clock)
	var meta *s4wave_objecttype_registry.ObjectTypeMetadata
	if mp, ok := objType.(s4wave_objecttype_registry.MetadataProvider); ok {
		meta = mp.GetObjectTypeMetadata()
	}
	return &ScheduleObjectTypeController{
		objType:  objType,
		metadata: meta,
	}
}

// GetControllerInfo returns metadata identifying the controller.
func (c *ScheduleObjectTypeController) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		scheduleObjectTypeControllerID,
		captureControllerVersion,
		"Mac backup MachineProfile timer EventSource ObjectType controller",
	)
}

// Execute returns immediately because the controller only handles directives.
func (c *ScheduleObjectTypeController) Execute(context.Context) error {
	return nil
}

// HandleDirective resolves LookupObjectType and LookupObjectTypeMetadata for
// backup/machine-profile.
func (c *ScheduleObjectTypeController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	switch dir := di.GetDirective().(type) {
	case s4wave_objecttype_registry.LookupObjectTypeMetadata:
		if dir.LookupObjectTypeMetadataTypeID() != s4wave_backup.MachineProfileTypeID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]s4wave_objecttype_registry.LookupObjectTypeMetadataValue{c.metadata.CloneVT()}), nil)
	case objecttype.LookupObjectType:
		if dir.LookupObjectTypeID() != s4wave_backup.MachineProfileTypeID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]objecttype.LookupObjectTypeValue{c.objType}), nil)
	default:
		return nil, nil
	}
}

// Close releases nothing.
func (c *ScheduleObjectTypeController) Close() error {
	return nil
}

// _ is a type assertion.
var _ controller.Controller = (*ScheduleObjectTypeController)(nil)
