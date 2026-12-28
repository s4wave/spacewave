package sobject

// SOEquivocation is evidence that an author signed several operations at one sequence.
type SOEquivocation struct {
	// PeerID is the author.
	PeerID string
	// Nonce is the author sequence.
	Nonce uint64
	// Hashes are the conflicting operations in byte order.
	Hashes [][]byte
}
