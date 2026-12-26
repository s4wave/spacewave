package kvtx

// PrefixSuccessor returns the smallest key above the contiguous prefix range.
// The boolean is false when prefix is empty or has no finite successor.
func PrefixSuccessor(prefix []byte) ([]byte, bool) {
	for idx := len(prefix) - 1; idx >= 0; idx-- {
		if prefix[idx] != 0xff {
			successor := make([]byte, idx+1)
			copy(successor, prefix[:idx+1])
			successor[idx]++
			return successor, true
		}
	}
	return nil, false
}
