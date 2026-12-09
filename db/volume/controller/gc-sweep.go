package volume_controller

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
	"github.com/s4wave/spacewave/db/volume"
)

// gcDelegator is implemented by a volume that views another controller's
// storage. That controller sees every owner's references and sweeps through the
// storage's own block store, so this controller tracks references and never
// collects.
type gcDelegator interface {
	// DelegatesGC marks the volume as a view of collected storage.
	DelegatesGC()
}

// storageMaintainer is implemented by a volume whose storage reclaims the
// space of removed blocks in a separate step.
type storageMaintainer interface {
	// Maintenance reclaims the space of removed blocks.
	Maintenance(ctx context.Context) error
}

// writerWaiter is implemented by a volume that reports when a foreground write
// transaction is waiting on its backing store writer.
type writerWaiter interface {
	// WritersWaiting reports whether a foreground write transaction waits.
	WritersWaiting() bool
}

// frontProveBurst bounds how long runGCSweep bursts ProveFront calls while
// forward progress continues before yielding back to Collect for live netting
// and frees.
const frontProveBurst = 5 * time.Second

// gcYieldPause is how long runGCSweep backs off between passes when a
// foreground writer is waiting on the volume's backing store. Tests shorten it.
var gcYieldPause = 100 * time.Millisecond

// gcContinuePause is the minimum pause between back-to-back passes when more
// work remains and no foreground writer is waiting, so foreground readers and
// RPCs get CPU and I/O headroom between slices. Tests shorten it.
var gcContinuePause = 10 * time.Millisecond

// writersWaiting reports whether vol has a foreground write transaction waiting.
func writersWaiting(vol volume.Volume) bool {
	w, ok := vol.(writerWaiter)
	return ok && w.WritersWaiting()
}

// runGCSweep runs the periodic collection goroutine. It waits for the volume
// to become ready, then collects on each interval, at once while a pass stops
// with work left, and at once when the volume enters its disk reserve.
func (c *Controller) runGCSweep(ctx context.Context) error {
	// Choose the configured collection interval or disable volume collection.
	interval, err := c.config.ParseGCIntervalDur()
	if err != nil {
		c.le.WithError(err).Warn("invalid gc_interval_dur, using default")
		interval = defaultGCInterval
	}
	if interval == 0 || c.config.GCDisabled() {
		c.le.Debug("gc disabled")
		return nil
	}

	// Wait for the volume, and leave collection to the controller of the
	// storage a view reads, and to volumes that collect.
	vol, err := c.GetVolume(ctx)
	if err != nil {
		return err
	}
	if _, ok := vol.(gcDelegator); ok {
		c.le.Debug("volume delegates gc, sweep disabled")
		return nil
	}
	collector, ok := vol.(volume.Collector)
	if !ok {
		c.le.Debug("volume does not collect, sweep disabled")
		return nil
	}

	// Keep collecting until the volume closes, so a background writer waits
	// for the sweep the passes end. The collector is background work: its
	// commits wait for a checkpoint the volume's writes outpaced, and its
	// scans leave the index cache.
	defer collector.KeepCollecting()()
	ctx = block.WithBackground(ctx)
	timer := time.NewTimer(interval)
	defer timer.Stop()
	hw, _ := vol.(volume.HealthWatcher)
	reserve := &reserveWatch{hw: hw}

	// Sum the passes between reports, and track what holds the flip.
	var report passReport
	var hold holdReport
	for {
		// Pull the pass in when the volume entered the reserve.
		entered, healthCh := reserve.entered()
		if entered {
			c.le.Warn("volume below its disk reserve, collecting now")
			timer.Reset(0)
		}

		// Wait for the next collection deadline, a health change or volume
		// cancellation.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-healthCh:
			continue
		case <-timer.C:
		}

		// Collect, retrying a failure at the next deadline.
		res, err := collector.Collect(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			c.le.WithError(err).Warn("gc pass failed")
			timer.Reset(interval)
			continue
		}

		// Report the passes of a run together and what holds the flip, and warn
		// of underflows.
		now := time.Now()
		report.add(&res, now)
		if report.due(now) {
			report.log(c.le)
		}
		if hold.note(&res, now) {
			hold.log(c.le, now)
		}

		// Prove the front online while it holds the flip (or as soon as
		// scanFront observes front entries before the first flip check) and
		// the switch is on. Burst up to frontProveBurst while blocks are being
		// proved, yielding immediately if a foreground writer waits.
		proving := false
		frontActive := hold.hold == block_gc.FlipHoldFront || (hold.hold == block_gc.FlipHoldNone && res.FrontScanned != 0)
		if prover, ok := vol.(volume.FrontProver); ok && frontActive && refscan.FrontProve() {
			burstEnd := time.Now().Add(frontProveBurst)
			for !writersWaiting(vol) {
				proof, err := prover.ProveFront(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					c.le.WithError(err).Warn("gc front proof failed")
					break
				}
				report.addProof(&proof)
				proving = proof.Proved != 0 || proof.Next != nil
				if proof.Proved == 0 || proof.Next == nil || time.Now().After(burstEnd) {
					break
				}
			}
		}
		if res.Underflows != 0 {
			c.le.WithField("underflows", res.Underflows).Warn("gc pass refused count changes below zero")
		}

		// Let the storage reclaim the space of the freed blocks.
		if res.Freed != 0 {
			if m, ok := vol.(storageMaintainer); ok {
				if err := m.Maintenance(ctx); err != nil && ctx.Err() == nil {
					c.le.WithError(err).Warn("storage maintenance failed")
				}
			}
		}
		// Run the next pass promptly while work is left, backing off when
		// foreground writers wait so background GC never starves commits.
		if res.More || proving {
			pause := gcContinuePause
			if writersWaiting(vol) {
				pause = gcYieldPause
			}
			if interval < pause {
				pause = interval
			}
			timer.Reset(pause)
		} else {
			timer.Reset(interval)
		}
	}
}
