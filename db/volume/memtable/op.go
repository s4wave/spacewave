package memtable

// Op is one change a write transaction made.
type Op struct {
	// Key is the key.
	Key []byte
	// Value is the value a set stores.
	Value []byte
	// Delete deletes the key.
	Delete bool
}
