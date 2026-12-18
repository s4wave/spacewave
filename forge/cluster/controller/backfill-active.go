package cluster_controller

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_job "github.com/s4wave/spacewave/forge/job"
)

const (
	// backfillScanLimit caps how many Jobs one read snapshot inspects before
	// yielding.
	backfillScanLimit = 64
	// backfillBatchLimit caps how many Jobs one write transaction activates so
	// each commit stays brief.
	backfillBatchLimit = 32
)

// backfillActiveJobs activates linked Jobs that have work but no active link:
// Jobs from before the link existed, or ones a writer linked a Task to without
// forge_job.LinkTask. It lists the Cluster's Jobs once, scans the inactive ones
// in bounded read snapshots and activates them in short writes that recheck
// HasWork, so a Job completed meanwhile stays inactive. It runs in the
// background at controller start, so trackers for active Jobs never wait on it.
//
// Cost per start: one read of the Cluster's Job and active-Job indexes, then
// per inactive Job one Job body read and Task body reads up to the first
// unfinished Task. Writes happen only for Jobs that need activation.
func (c *Controller) backfillActiveJobs(ctx context.Context, engine world.Engine) {
	// Snapshot the linked Jobs that are not active.
	started := time.Now()
	clusterKey := c.objKey
	var jobKeys []string
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
		// Read the membership and active indexes in one snapshot.
		jobKeys = jobKeys[:0]
		linked, err := forge_cluster.ListClusterJobs(ctx, snap, clusterKey)
		if err != nil {
			return err
		}
		active, err := forge_cluster.ListClusterActiveJobs(ctx, snap, clusterKey)
		if err != nil {
			return err
		}

		// Keep the linked Jobs without an active link.
		activeSet := make(map[string]struct{}, len(active))
		for _, key := range active {
			activeSet[key] = struct{}{}
		}
		for _, key := range linked {
			if _, ok := activeSet[key]; !ok {
				jobKeys = append(jobKeys, key)
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			c.le.WithError(err).Warn("active job backfill list failed")
		}
		return
	}

	// Scan in bounded read snapshots and activate ready batches.
	var activated, skipped int
	for offset := 0; offset < len(jobKeys); {
		var batch []string
		var batchSkipped int
		nextOffset := offset
		err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
			// Reset cursors on retry so each attempt scans the same window.
			batch = batch[:0]
			nextOffset = offset
			batchSkipped = 0
			for scanned := 0; nextOffset < len(jobKeys) && len(batch) < backfillBatchLimit && scanned < backfillScanLimit; scanned++ {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				key := jobKeys[nextOffset]
				nextOffset++
				work, err := forge_job.HasWork(ctx, snap, key)
				if err != nil {
					// A Job that fails to read is left to its writers; its
					// tracker would fail the same way.
					c.le.WithError(err).WithField("job-key", key).Debug("active job backfill skipped job")
					batchSkipped++
					continue
				}
				if work {
					batch = append(batch, key)
				}
			}
			return nil
		})
		if err != nil {
			if ctx.Err() == nil {
				c.le.WithError(err).Warn("active job backfill scan failed")
			}
			return
		}
		offset = nextOffset
		skipped += batchSkipped
		if len(batch) == 0 {
			continue
		}

		// Activate the batch, rechecking each Job in the write.
		err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
			for _, key := range batch {
				work, err := forge_job.HasWork(ctx, tx, key)
				if err != nil {
					return err
				}
				if work {
					if err := forge_job.ActivateJob(ctx, tx, key); err != nil {
						return err
					}
				}
			}
			return nil
		})
		if err != nil {
			if ctx.Err() == nil {
				c.le.WithError(err).Warn("active job backfill batch failed")
			}
			return
		}
		activated += len(batch)
	}

	// Report once when the backfill changed anything.
	if activated > 0 || skipped > 0 {
		c.le.WithField("inactive", len(jobKeys)).
			WithField("activated", activated).
			WithField("skipped", skipped).
			WithField("elapsed", time.Since(started)).
			Info("backfilled active cluster jobs")
	}
}
