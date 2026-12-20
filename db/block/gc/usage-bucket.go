package block_gc

// UsageBucket is the union of what one bucket's roots reached.
type UsageBucket struct {
	// BucketID is the bucket.
	BucketID string
	// Roots counts the bucket's named roots.
	Roots int
	// Tally is the union of its roots' walks. Only counts blocks no other
	// bucket's roots reached.
	Tally UsageTally
}
