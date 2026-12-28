package execution_tx

import "strconv"

// StaleClaimEpochError reports a write carrying a non-authoritative claim epoch.
type StaleClaimEpochError struct {
	// ClaimEpoch is the epoch the rejected write carried.
	ClaimEpoch uint64
	// CurrentEpoch is the epoch the durable claim holds now.
	CurrentEpoch uint64
}

// Error returns the stale claim epoch conflict.
func (e *StaleClaimEpochError) Error() string {
	return "stale execution claim epoch " + strconv.FormatUint(e.ClaimEpoch, 10) +
		"; current epoch is " + strconv.FormatUint(e.CurrentEpoch, 10)
}
