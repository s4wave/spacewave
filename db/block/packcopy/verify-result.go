package packcopy

// VerifyResult reports a verify pass.
type VerifyResult struct {
	// Blocks is the blocks read and matched to their hash.
	Blocks uint64
	// Undecoded is those among them whose refs only their pack vouches for,
	// since they have no type or their type does not decode them. It is set
	// once the pass ends.
	Undecoded uint64
	// Faults is the other faults found in them.
	Faults uint64
	// Absent counts the blocks the target did not serve, by hole reason.
	Absent map[string]uint64
	// Queued is the blocks reached and not read yet.
	Queued int64
}

// Good reports whether a finished pass found the copy whole.
func (r *VerifyResult) Good() bool {
	return r.Faults == 0 && r.Undecoded == 0 && len(r.Absent) == 0
}
