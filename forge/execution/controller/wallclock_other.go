//go:build !darwin

package execution_controller

import (
	"context"
	"time"
)

// waitWallClock blocks until the wall clock reaches deadline, and reports false
// if ctx ends first.
func waitWallClock(ctx context.Context, deadline time.Time) bool {
	return waitTimer(ctx, deadline)
}
