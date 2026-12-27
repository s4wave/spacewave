package space_migration

import "context"

// ReferenceKind identifies the identity namespace and rewrite semantics for
// one embedded identity.
type ReferenceKind int32

const (
	// ReferenceObjectKey identifies a Space-local object key.
	ReferenceObjectKey ReferenceKind = 1
	// ReferenceNestedSharedObject identifies a nested SharedObject ID.
	ReferenceNestedSharedObject ReferenceKind = 2
	// ReferenceCanvasNode identifies a Canvas node ID.
	ReferenceCanvasNode ReferenceKind = 3
	// ReferenceGraphIRI identifies a graph IRI.
	ReferenceGraphIRI ReferenceKind = 4
	// ReferenceExternal identifies an intentionally external reference.
	ReferenceExternal ReferenceKind = 5
	// ReferenceBlockStore identifies a block-store identity.
	ReferenceBlockStore ReferenceKind = 6
)

// TypedReference is one typed dependency or embedded identity.
type TypedReference struct {
	// Kind identifies the identity namespace and rewrite semantics of Value.
	Kind ReferenceKind
	// Value is the source identity within Kind.
	Value string
}

// Handler classifies an ObjectType and owns its typed reference semantics.
type Handler interface {
	// TypeID returns the object type this handler owns.
	TypeID() string
	// Classification reports how the migration treats this object type.
	Classification() Classification
	// Inspect returns the typed closure and disclosure result for object.
	Inspect(context.Context, *ObjectDescriptor) (*Inspection, error)
	// Rewrite returns the rewritten payload and graph identities for object.
	Rewrite(context.Context, *ObjectDescriptor, *IdentityMap) (*RewriteResult, error)
}
