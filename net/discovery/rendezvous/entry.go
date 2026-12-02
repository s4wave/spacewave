package rendezvous

// Entry is one scope source feeding the token table.
type Entry struct {
	// Scope is the source class of the key.
	Scope Scope
	// ID identifies the source within its scope.
	ID string
	// Key is the raw source symmetric key, such as the block-encryption key.
	Key []byte
}
