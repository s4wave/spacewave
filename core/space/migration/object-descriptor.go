package space_migration

import (
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
)

// ObjectDescriptor is the secret-free metadata required by a migration handler.
type ObjectDescriptor struct {
	// ObjectKey is the Space-local object key.
	ObjectKey string
	// ObjectType is the object's type ID.
	ObjectType string
	// Revision is the object's revision as the source World records it.
	Revision uint64
	// RootDigest is the digest of the object root.
	RootDigest string
	// LogicalBytes is the measured logical size of the object's blocks.
	LogicalBytes uint64
	// LogicalBytesKnown reports whether the size provider measured the object.
	LogicalBytesKnown bool
	// World is the read-only source World used for typed payload inspection.
	World world.WorldState
	// BlockStoreID is the source block-store identity from the object root.
	BlockStoreID string
	// root is the object's root, whose blocks the planner measures.
	root *bucket.ObjectRef
	// GraphReferences are graph IRIs attached to this object by the read-only scan.
	GraphReferences []string
	// Dependencies are the object keys the graph references reach.
	Dependencies []string
	// References are the typed dependencies the payload declares.
	References []TypedReference
	// ExternalReferences are the references that leave the Space.
	ExternalReferences []string
	// NestedSharedObjectIDs are the nested SharedObject IDs the object embeds.
	NestedSharedObjectIDs []string
	// CanvasNodeIDs are the Canvas node IDs the object embeds.
	CanvasNodeIDs []string
}
