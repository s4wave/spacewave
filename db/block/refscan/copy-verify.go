package refscan

import "sync/atomic"

// copyVerify is the process-wide switch SetCopyVerify sets.
var copyVerify atomic.Bool

// SetCopyVerify sets whether a copy proves, with Verify, the refs of each
// block its source only lists, such as a peer's answer, so the block lands
// with its list marked and a Volume that frees stays Settled through the
// copy. Off, a copy writes those refs as listed, and each such block holds
// the collector's flip until a walk proves its list. Each copy reads the
// switch when it starts. It returns the previous value.
func SetCopyVerify(verify bool) bool {
	return copyVerify.Swap(verify)
}

// CopyVerify reports whether SetCopyVerify turned copy verification on.
func CopyVerify() bool {
	return copyVerify.Load()
}
