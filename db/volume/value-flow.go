package volume

// ValueFlow counts the values the volume's storage stored outside its index
// under one key family, and the stored values it replaced or deleted there,
// since the volume opened.
type ValueFlow struct {
	// Family identifies the keys, such as "block" or "graph".
	Family string
	// Written is the length of the values stored.
	Written uint64
	// Freed is the length of the stored values replaced or deleted.
	Freed uint64
}
