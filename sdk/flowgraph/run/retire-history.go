package flowgraph_run

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_task "github.com/s4wave/spacewave/forge/task"
)

const (
	// retireHistoryScanLimit caps how many historical Tasks one read snapshot
	// inspects before yielding.
	retireHistoryScanLimit = 256
	// retireHistoryBatchLimit caps how many historical Tasks one write
	// transaction retires so each commit stays brief.
	retireHistoryBatchLimit = 32
)

// retireCompletedHistory drains worker keypair demand for already-complete
// activation Tasks left over from earlier runs before route retired them. It
// runs in bounded read and write batches in the background so startup never
// waits on history size.
func (c *Controller) retireCompletedHistory(ctx context.Context) {
	// Snapshot the run's Job Tasks and currently running activation keys.
	started := time.Now()
	runKey := c.conf.GetObjectKey()
	var taskKeys []string
	active := make(map[string]struct{})
	err := world.ExecTransaction(ctx, c.engine, false, func(ctx context.Context, snap world.WorldState) error {
		// Reset active keys on each replay attempt before skipping missing runs.
		clear(active)
		obj, run, _, err := readRun(ctx, snap, runKey)
		world.ReleaseObjectState(obj)
		if errors.Is(err, world.ErrObjectNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, act := range run.GetActivations() {
			if !act.GetDone() && act.GetTaskKey() != "" {
				active[act.GetTaskKey()] = struct{}{}
			}
		}
		taskKeys, err = forge_job.ListJobTasks(ctx, snap, JobKey(runKey))
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			c.le.WithError(err).Warn("flowgraph history retirement list failed")
		}
		return
	}
	if len(taskKeys) == 0 {
		return
	}

	// Scan historical Tasks in bounded read snapshots and retire ready batches
	// in short write transactions.
	var scannedTotal, retiredTotal int
	for offset := 0; offset < len(taskKeys); {
		var batch []string
		nextOffset := offset
		err := world.ExecTransaction(ctx, c.engine, false, func(ctx context.Context, snap world.WorldState) error {
			// Reset cursors on retry so each attempt scans the same window.
			batch = batch[:0]
			nextOffset = offset
			scanned := 0
			for nextOffset < len(taskKeys) && len(batch) < retireHistoryBatchLimit && scanned < retireHistoryScanLimit {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				key := taskKeys[nextOffset]
				nextOffset++
				scanned++
				if _, isActive := active[key]; isActive {
					continue
				}
				need, err := needsHistoryRetirement(ctx, snap, key)
				if err != nil || !need {
					continue
				}
				batch = append(batch, key)
			}
			return nil
		})
		if err != nil {
			if ctx.Err() == nil {
				c.le.WithError(err).Warn("flowgraph history retirement scan failed")
			}
			return
		}
		scannedTotal += nextOffset - offset
		offset = nextOffset
		if len(batch) == 0 {
			continue
		}

		// Retire the ready batch in one short write transaction.
		err = world.ExecTransaction(ctx, c.engine, true, func(ctx context.Context, tx world.WorldState) error {
			for _, key := range batch {
				need, err := needsHistoryRetirement(ctx, tx, key)
				if err != nil {
					return err
				}
				if !need {
					continue
				}
				if err := forge_task.RetireTask(ctx, tx, key, ""); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			if ctx.Err() == nil {
				c.le.WithError(err).Warn("flowgraph history retirement batch failed")
			}
			return
		}
		retiredTotal += len(batch)
	}

	// Report the backfill work once any historical Tasks were retired.
	if retiredTotal > 0 {
		c.le.WithField("scanned", scannedTotal).
			WithField("retired", retiredTotal).
			WithField("elapsed", time.Since(started)).
			Info("retired historical completed flowgraph tasks")
	}
}

// needsHistoryRetirement reports whether taskKey is a complete Task that does
// not yet carry its retirement marker.
func needsHistoryRetirement(ctx context.Context, ws world.WorldState, taskKey string) (bool, error) {
	// Skip Tasks that already carry the retirement self edge.
	quad := world.NewGraphQuadWithKeys(taskKey, forge_task.PredObjectRetired.String(), taskKey, "")
	links, err := ws.LookupGraphQuads(ctx, quad, 1)
	if err != nil || len(links) != 0 {
		return false, err
	}

	// Only complete Tasks are eligible for historical retirement.
	task, err := forge_task.LookupTaskBody(ctx, ws, taskKey)
	if err != nil {
		return false, err
	}
	return task.IsComplete(), nil
}
