package execution_tx

import "strconv"

// ClaimHeldError reports that another controller owns the live execution claim.
type ClaimHeldError struct {
	// ClaimID identifies the claim that holds the execution.
	ClaimID string
	// Epoch is the claim epoch the holder recorded.
	Epoch uint64
}

// Error identifies the claim holding the execution and its epoch.
func (e *ClaimHeldError) Error() string {
	return "execution claim held by " + e.ClaimID + " at epoch " + strconv.FormatUint(e.Epoch, 10)
}
