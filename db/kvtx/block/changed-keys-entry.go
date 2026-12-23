package kvtx_block

// ChangedEntry is one key whose value differs between two page trees.
type ChangedEntry struct {
	// Key is the changed key. It is valid until the callback returns.
	Key []byte
	// Before is the key's value in the older tree.
	Before ChangedValue
	// After is the key's value in the newer tree.
	After ChangedValue
}
