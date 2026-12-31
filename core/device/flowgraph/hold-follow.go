//go:build !js

package device_flowgraph

import (
	"context"
	"time"

	device_reclaim "github.com/s4wave/spacewave/core/device/reclaim"
	"github.com/sirupsen/logrus"
)

// holdWatchRetry is the time between two tries to watch the hold file.
const holdWatchRetry = time.Second

// FollowHold sets the hold saved at path before it returns, then follows it
// until ctx ends. Call it before anything reads w, so that no Worker admits work
// before the hold is known. While the file cannot be watched, w counts as held,
// since a hold saved then would go unheard. The returned channel closes once the
// watch of the file is released.
func (w *ForgeWorkerWatch) FollowHold(ctx context.Context, le *logrus.Entry, path string) (stopped <-chan struct{}) {
	w.SetHold(device_reclaim.ReadHold(path))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			// Follow the hold until the watch ends.
			watched := false
			err := device_reclaim.WatchHold(ctx, path, func(hold device_reclaim.HoldState) {
				watched = true
				w.SetHold(hold)
			})
			if ctx.Err() != nil {
				return
			}

			// Watch again soon. Hold the computer when the watch did not start.
			le = le.WithField("path", path)
			if watched {
				le.WithError(err).Warn("host reclaim watch ended; watching again")
			} else {
				le.WithError(err).Error("cannot watch the host reclaim hold; this Device runs no work until it can")
				w.SetHold(device_reclaim.HoldState{Held: true, Damaged: true, DamageError: err.Error()})
			}
			select {
			case <-ctx.Done():
				return
			//gostyle:timer backoff
			case <-time.After(holdWatchRetry):
			}
		}
	}()
	return done
}
