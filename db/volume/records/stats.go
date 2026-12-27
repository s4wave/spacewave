package records

// Stats counts a store's transactions.
type Stats struct {
	// Reads counts Get, Has, and Scan calls.
	Reads int
	// Commits counts Commit calls.
	Commits int
	// Durable counts durable Commit calls.
	Durable int
	// Bytes counts the key and value bytes committed.
	Bytes int64
}
