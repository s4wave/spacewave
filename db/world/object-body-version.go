package world

// ObjectBodyVersion identifies one verified object revision held by a caller
// from a prior authorized read in the same access scope. Both fields must be
// non-zero to permit skipping an unchanged body fetch.
type ObjectBodyVersion struct {
	// Rev is the object revision observed in the prior read.
	Rev uint64
	// ModSeqno is the World seqno of the commit that last wrote the object.
	ModSeqno uint64
}
