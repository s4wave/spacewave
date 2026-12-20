package world

// ObjectBodyVersion identifies one verified object revision held by a caller
// from a prior authorized read in the same access scope. Rev and ModSeqno must
// be non-zero to permit skipping an unchanged body fetch; when RootHash is
// non-zero it must also match the object's current root reference, bucket, and
// transform configuration.
type ObjectBodyVersion struct {
	// Rev is the object revision observed in the prior read.
	Rev uint64
	// ModSeqno is the World seqno of the commit that last wrote the object.
	ModSeqno uint64
	// RootHash hashes the object's root ref, bucket ID, and transform config so
	// any storage or transform change forces a fresh authorized fetch.
	RootHash uint64
}
