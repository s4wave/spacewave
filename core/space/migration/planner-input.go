package space_migration

import "github.com/s4wave/spacewave/db/world"

// PlannerInput describes the source and destination Worlds and read-only
// preview inputs.
type PlannerInput struct {
	// SourceSpaceID is the Space the plan reads from.
	SourceSpaceID string
	// DestinationSpaceID is the Space the plan writes to.
	DestinationSpaceID string
	// Source is the read-only World the plan scans.
	Source world.WorldState
	// Destination is the read-only World the plan checks collisions against.
	Destination world.WorldState
	// Operation selects copy, split or merge semantics.
	Operation MigrationOperation
	// SelectedObjectKeys names the source objects to migrate, empty for all.
	SelectedObjectKeys []string
	// DestinationCapacity is the destination's free logical bytes.
	DestinationCapacity uint64
	// CapacityKnown reports whether DestinationCapacity was measured.
	CapacityKnown bool
	// CollisionResolutions carries typed choices keyed by source object key.
	CollisionResolutions map[string]MigrationConflictResolution
}
