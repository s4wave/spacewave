//go:build !darwin && !linux

package device_reclaim

import "github.com/pkg/errors"

// errIdentityUnsupported is returned where this package cannot prove which
// process a record names, so it signals none.
var errIdentityUnsupported = errors.New("process identity is not supported on this platform")

// CurrentBootID always fails on this platform.
func CurrentBootID() (string, error) {
	return "", errIdentityUnsupported
}

// ProcessStartTime always fails on this platform.
func ProcessStartTime(int) (int64, error) {
	return 0, errIdentityUnsupported
}
