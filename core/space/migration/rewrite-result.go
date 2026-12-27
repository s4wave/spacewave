package space_migration

// RewriteResult contains a rewritten typed payload and graph identities.
type RewriteResult struct {
	// Payload is the serialized replacement root payload. It is never sourced
	// from ObjectDescriptor metadata.
	Payload []byte
	// References is the typed reference view of Payload.
	References []TypedReference
	// GraphReferences is the rewritten graph view owned by this payload.
	GraphReferences []string
}
