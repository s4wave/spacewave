package memtable

// Snapshot is one immutable version of the table.
type Snapshot struct {
	// tree holds the entries.
	tree *tree
}

// Len returns the number of keys.
func (s Snapshot) Len() int {
	return s.tree.Len()
}

// Scan calls fn with each key and value in key order until fn returns false.
// The key and value must not be changed.
func (s Snapshot) Scan(fn func(key, value []byte) bool) {
	s.tree.Scan(func(e entry) bool { return fn(e.key, e.value) })
}
