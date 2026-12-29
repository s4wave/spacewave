package s4wave_backup_world

import (
	s4wave_flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
	s4wave_objecttype_registry "github.com/s4wave/spacewave/sdk/objecttype/registry"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
)

// machineProfileObjectType wraps the MachineProfile ObjectType with Flowgraph
// EventSource metadata so Flowgraph bindings resolve its "event" output port.
type machineProfileObjectType struct {
	// ObjectType is the wrapped World ObjectType.
	objecttype.ObjectType
}

// GetObjectTypeMetadata exposes the timer EventSource "event" activation port
// on backup/machine-profile objects.
func (machineProfileObjectType) GetObjectTypeMetadata() *s4wave_objecttype_registry.ObjectTypeMetadata {
	return &s4wave_objecttype_registry.ObjectTypeMetadata{
		DisplayName: "Machine Backup Profile",
		Description: "Mac backup profile and automatic Flowgraph schedule source",
		Ports: []*s4wave_objecttype_registry.ObjectTypePort{
			{
				Name:      s4wave_flowgraph_timer.EventPortName,
				Direction: s4wave_objecttype_registry.ObjectTypePortDirection_OBJECT_TYPE_PORT_DIRECTION_OUTPUT,
				TypeId:    s4wave_flowgraph_timer.ActivationPortTypeID,
			},
		},
	}
}

// _ is a type assertion.
var _ s4wave_objecttype_registry.MetadataProvider = machineProfileObjectType{}
