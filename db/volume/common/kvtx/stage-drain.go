package kvtx

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/volume"
)

// stageDrainRetryMin and stageDrainRetryMax bound the wait between attempts of
// a failed drain of the released stages. The first retry waits the minimum, and
// each failure doubles the wait up to the maximum. They are variables so a test
// can shorten them before it releases a stage.
var (
	stageDrainRetryMin = time.Second
	stageDrainRetryMax = time.Minute
)

// wakeStageDrain asks the idle drain for a pass, keeping at most one request
// pending. A Volume without a drain ignores the request.
func (v *Volume) wakeStageDrain() {
	select {
	case v.stageWake <- struct{}{}:
	default:
	}
}

// hasReleasedStages reports whether a released stage waits for its roots to be
// released.
func (v *Volume) hasReleasedStages() bool {
	// Read the queue under the lock that guards it.
	unlock, err := v.rootPinMu.Lock(context.Background())
	if err != nil {
		return false
	}
	defer unlock()
	return len(v.releasedStages) != 0
}

// runStageDrain releases the roots of the released stages that no writer
// carried, each time a stage is released or a slice leaves one over, until ctx
// ends. A released stage never waits on an unrelated writer to free its
// blocks. Each pass is one changing transaction of the same bounded slice a
// writer carries, with background admission so a foreground writer goes first,
// and the loop takes the writer again for the next slice only after the
// previous one committed and released it. It waits on a request, not a timer,
// except after a failed pass.
func (v *Volume) runStageDrain(ctx context.Context) {
	// Drain as background work.
	defer close(v.drainDone)
	ctx = block.WithBackground(ctx)
	var wait time.Duration
	for {
		// Wait for a released stage.
		select {
		case <-ctx.Done():
			return
		case <-v.stageWake:
		}

		// Release one slice at a time until none is left, backing off after a
		// failure.
		for v.hasReleasedStages() {
			err := v.withDirectAtomic(ctx, nil)
			if v.drainPass != nil {
				v.drainPass(err)
			}
			if err == nil {
				wait = 0
				continue
			}
			if ctx.Err() != nil || errors.Is(err, volume.ErrVolumeClosed) {
				return
			}
			if v.le != nil {
				v.le.WithError(err).Warn("releasing the roots of a released stage failed; retrying")
			}
			wait = min(max(2*wait, stageDrainRetryMin), stageDrainRetryMax)
			timer := time.NewTimer(wait) //gostyle:timer backoff
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}
