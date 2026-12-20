package block_gc

import (
	"context"
	"time"
)

// RootLease is the state of the lease that holds a named root, at one time.
type RootLease uint8

const (
	// RootUnleased is a root held until a writer releases it.
	RootUnleased RootLease = iota
	// RootLeaseLive is a root whose lease expires after the time.
	RootLeaseLive
	// RootLeaseLapsed is a root whose lease expired. It holds its blocks
	// until the collector releases the lease.
	RootLeaseLapsed
	// RootLeaseReleased is a root whose lease the collector released. It
	// holds its blocks until the collector's release reaches it.
	RootLeaseReleased
	// RootLeaseMissing is a root whose lease has no record.
	RootLeaseMissing
)

// String returns the lease state in words.
func (l RootLease) String() string {
	switch l {
	case RootUnleased:
		return "unleased"
	case RootLeaseLive:
		return "live"
	case RootLeaseLapsed:
		return "lapsed"
	case RootLeaseReleased:
		return "released"
	case RootLeaseMissing:
		return "missing"
	}
	return "unknown"
}

// readRootLease returns the state at now of the lease id, as LeaseLive
// reads it. It reads one key, none for an empty id.
func readRootLease(ctx context.Context, rec *Records, id string, now time.Time) (RootLease, error) {
	if id == "" {
		return RootUnleased, nil
	}
	expires, found, err := rec.GetLease(ctx, id)
	switch {
	case err != nil:
		return RootUnleased, err
	case !found:
		return RootLeaseMissing, nil
	case expires == 0:
		return RootLeaseReleased, nil
	case expires <= now.UnixMilli():
		return RootLeaseLapsed, nil
	}
	return RootLeaseLive, nil
}
