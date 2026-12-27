package space_migration

// Inspection is the typed closure and disclosure result from a handler.
type Inspection struct {
	// Dependencies are the object keys the handler's closure needs.
	Dependencies []string
	// References are the typed dependencies the payload declares.
	References []TypedReference
	// ExternalReferences are the references that leave the Space.
	ExternalReferences []string
}
