// Package volume_collect drives a Volume's collector: the passes that net its
// liveness logs and free the blocks nothing holds, run as background work
// beside the Volume's readers and writers.
package volume_collect

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/sirupsen/logrus"
)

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

// frontProveBurst bounds how long Run bursts ProveFront calls while forward
// progress continues before yielding back to Collect for live netting and
// frees.
const frontProveBurst = 5 * time.Second

// yieldPause is how long Run backs off between passes when a foreground writer
// is waiting on the volume's backing store. Tests shorten it.
var yieldPause = 100 * time.Millisecond

// continuePause is the minimum pause between back-to-back passes when more
// work remains and no foreground writer is waiting, so foreground readers and
// RPCs get CPU and I/O headroom between slices. Tests shorten it.
var continuePause = 10 * time.Millisecond

// writersWaiting reports whether vol has a foreground write transaction waiting.
func writersWaiting(vol volume.Volume) bool {
	w, ok := vol.(writerWaiter)
	return ok && w.WritersWaiting()
}

// Run collects vol until ctx ends: on each interval, at once while a pass
// stops with work left, and at once when the volume enters its disk reserve.
// A volume that does not collect returns at once. Every pass runs as
// background work, so its commits yield to foreground writers, and a failed
// pass retries at the next interval. It returns ctx's error.
func Run(ctx context.Context, le *logrus.Entry, vol volume.Volume, interval time.Duration) error {
	// Leave volumes that do not collect.
	collector, ok := vol.(volume.Collector)
	if !ok {
		le.Debug("volume does not collect, sweep disabled")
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

	// Sum the passes between reports, and track what holds the flip and how
	// long the passes work without one.
	var report passReport
	var hold holdReport
	var stall stallReport
	var absent absentReport
	var proofPending bool
	for {
		// Pull the pass in when the volume entered the reserve.
		entered, healthCh := reserve.entered()
		if entered {
			le.Warn("volume below its disk reserve, collecting now")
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
			le.WithError(err).Warn("gc pass failed")
			timer.Reset(interval)
			continue
		}

		// Report the passes of a run together and what holds the flip, and warn
		// of underflows.
		now := time.Now()
		report.add(&res, now)
		if report.due(now) {
			report.log(le)
		}
		if hold.note(&res, now) {
			hold.log(le, now)
		}
		if stall.note(&res, now) {
			stall.log(le, &res, now)
		}

		// Resume an unfinished proof even if the last slice drained the
		// front and this collection flipped. ProveFront then releases the
		// walk and its deferred wake. Keep Next across writer yields and
		// report resets, independently of the current burst's progress.
		proving := false
		frontActive := hold.hold == block_gc.FlipHoldFront || (hold.hold == block_gc.FlipHoldNone && res.FrontScanned != 0)
		if prover, ok := vol.(volume.FrontProver); ok && (frontActive || proofPending) && refscan.FrontProve() {
			burstEnd := time.Now().Add(frontProveBurst)
			for !writersWaiting(vol) {
				proof, err := prover.ProveFront(ctx)
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					le.WithError(err).Warn("gc front proof failed")
					break
				}
				report.addProof(&proof)
				if absent.note(proof.Missing, time.Now()) {
					absent.log(le, proof.Missing)
				}
				proofPending = proof.Next != nil
				proving = proof.Proved != 0 || proofPending
				if proof.Proved == 0 || proof.Next == nil || time.Now().After(burstEnd) {
					break
				}
			}
		}
		if res.Underflows != 0 {
			le.WithField("underflows", res.Underflows).Warn("gc pass refused count changes below zero")
		}

		// Let the storage reclaim the space of the deleted blocks, whether the
		// free queue or a settled generation's sweep deleted them.
		if res.Freed != 0 || res.Swept != 0 {
			if m, ok := vol.(storageMaintainer); ok {
				if err := m.Maintenance(ctx); err != nil && ctx.Err() == nil {
					le.WithError(err).Warn("storage maintenance failed")
				}
			}
		}

		// Run the next pass promptly while work is left, backing off when
		// foreground writers wait so background GC never starves commits.
		if res.More || proving {
			pause := continuePause
			if writersWaiting(vol) {
				pause = yieldPause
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
