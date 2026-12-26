//go:build !unix

package device_reclaim

import (
	"context"
	"time"
)

// InspectOwnedProcessGroup reports the group as running, since this platform
// cannot prove which process a record names.
func InspectOwnedProcessGroup(ProcessRecord) (SignalOutcome, error) {
	return OutcomeStillRunning, errIdentityUnsupported
}

// SignalOwnedProcessGroup signals nothing on this platform.
func SignalOwnedProcessGroup(_ context.Context, rec ProcessRecord, _ time.Duration) (SignalOutcome, error) {
	return InspectOwnedProcessGroup(rec)
}
