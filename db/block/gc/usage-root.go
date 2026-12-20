package block_gc

import "github.com/s4wave/spacewave/db/block"

// UsageRoot is one named root and what its walk reached.
type UsageRoot struct {
	// BucketID is the bucket of the root.
	BucketID string
	// Name is the root's name in the bucket.
	Name string
	// Target is the block the root names.
	Target *block.BlockRef
	// Attested reports that a store layered below the Volume holds Target.
	// The root holds nothing, so nothing is walked from it.
	Attested bool
	// Lease is the ID of the lease holding the root, empty for none.
	Lease string
	// LeaseState is the lease's state at the measure's time.
	LeaseState RootLease
	// Tally is what the root reached. Only counts blocks no other root
	// reached.
	Tally UsageTally
}
