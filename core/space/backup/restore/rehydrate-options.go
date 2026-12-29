package space_backup_restore

import (
	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/core/sobject"
	packcopy_world "github.com/s4wave/spacewave/db/block/packcopy/world"
	"github.com/s4wave/spacewave/db/world"
)

// RehydrateOptions configures seeding a fresh writable Space from a
// MountedBackup on a blank computer.
type RehydrateOptions struct {
	// Bus mounts the created Space and nested Secret SharedObjects.
	Bus bus.Bus
	// SharedObjectProvider creates the fresh Space (when TargetEngine is nil)
	// and fresh nested SharedObjects for re-created Secrets.
	SharedObjectProvider sobject.SharedObjectProvider
	// SpaceName names the fresh writable Space created when TargetEngine is nil.
	SpaceName string
	// OwnerType sets the SharedObject owner type for a newly created Space.
	OwnerType string
	// OwnerID sets the SharedObject owner ID for a newly created Space.
	OwnerID string
	// TargetEngine imports into an existing writable Space World engine instead
	// of creating a new Space when non-nil.
	TargetEngine world.Engine
	// TargetSpaceID records the owning Space ID on re-created Secret payloads
	// when TargetEngine is provided.
	TargetSpaceID string
	// RootTypes maps World object type IDs to root block constructors; nil uses
	// optypes.BlockConstructors.
	RootTypes packcopy_world.RootTypes
	// BatchSize bounds objects committed per World transaction; 0 uses default.
	BatchSize int
}
