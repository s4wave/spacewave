package worker_controller

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_control "github.com/s4wave/spacewave/db/world/control"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

const (
	// retireBatchMinAssigned is the untracked assignment backlog size above
	// which the worker controller drains retired objects in batches before
	// spawning individual objectTrackers.
	retireBatchMinAssigned = 16
	// retireBatchLimit caps how many retired objects one write transaction
	// detaches so each commit stays well inside the World writer lease.
	retireBatchLimit = 64
	// retireScanLimit caps how many untracked objects one read snapshot inspects
	// before yielding the snapshot.
	retireScanLimit = 512
)

// ProcessState implements the state reconciliation loop.
//
// changes are the World changes since the previous successful run, or nil when
// unknown (see world_control.WatchLoopChangesHandler). With known changes, the
// run reads again only the linked objects the changes name.
func (c *Controller) ProcessState(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	obj world.ObjectState, // may be nil if not found
	rootRef *bucket.ObjectRef, rev uint64,
	changes *world.ChangeSet,
) (waitForChanges bool, err error) {
	// A missing Worker assigns nothing, so its trackers stop until it exists.
	objKey := c.objKey
	if obj == nil {
		le.Debug("object does not exist, waiting")
		c.assigned.Reset()
		c.syncTrackers(le, nil)
		return true, nil
	}

	// unmarshal Worker state + build read cursor
	var workerState *forge_worker.Worker
	_, err = world.AccessObject(ctx, ws.AccessWorldState, rootRef, func(bcs *block.Cursor) error {
		var berr error
		workerState, berr = forge_worker.UnmarshalWorker(ctx, bcs)
		return berr
	})
	if err != nil {
		return true, err
	}

	// An invalid Worker assigns nothing, so its trackers stop until it is valid.
	if err := workerState.Validate(); err != nil {
		le.WithError(err).Warn("object is invalid, waiting")
		c.assigned.Reset()
		c.syncTrackers(le, nil)
		return true, nil
	}

	// peerID may be empty here
	workerName, peerID := workerState.GetName(), c.peerID

	// lookup all keypair associated with the Worker.
	workerKeypairs, workerKeypairKeys, err := forge_worker.CollectWorkerKeypairs(ctx, ws, objKey)
	if err != nil {
		return true, err
	}

	// parse keypair peer ids
	workerPeerIDs := make([]peer.ID, len(workerKeypairs))
	for i, kp := range workerKeypairs {
		workerPeerIDs[i], err = kp.ParsePeerID()
		if err != nil {
			return true, errors.Wrapf(err, "keypairs[%d]", i)
		}
	}

	// if peer id is set, check that it matches any of the worker keypairs
	var peerIDString string
	if len(peerID) != 0 {
		peerIDString = peerID.String()

		matched := -1
		for i, wPeerID := range workerPeerIDs {
			wPeerIDString := wPeerID.String()
			if peerIDString == wPeerIDString {
				matched = i
				break
			}
		}
		if matched < 0 {
			le.Warnf(
				"worker %q: configured peer id does not match any of %d keypairs: %s",
				workerName,
				len(workerPeerIDs),
				peerIDString,
			)
			c.assigned.Reset()
			c.syncTrackers(le, nil)
			return true, nil
		}

		// Override the list of peer ids with the configured peer id.
		// workerPeerIDs = []peer.ID{peerID}
		// workerKeypairs = []*identity.Keypair{workerKeypairs[matched]}
		workerKeypairKeys = []string{workerKeypairKeys[matched]}
	}

	// Look up the objects assigned to the keypairs, reading again only the
	// objects the changes name when they are known. The read set records the
	// keypair bodies, the assignment edges and the Forge type edges, so this
	// handler runs again only when the Worker, its keypairs or their
	// assignments change.
	assignedObjs, err := c.assigned.Update(ctx, ws, workerKeypairKeys, changes)
	if err != nil {
		return true, err
	}

	// Drain untracked retired/superseded backlogs in bounded batches before
	// spawning individual trackers so thousands of finished attempts do not
	// contend one-by-one on the World writer or wake ListKeypairObjects O(N^2)
	// times. Already-tracked objects reconcile themselves on completion.
	if engine := c.engine.Load(); engine != nil && len(assignedObjs) > retireBatchMinAssigned {
		untracked := make([]string, 0, len(assignedObjs))
		for _, key := range assignedObjs {
			if _, ok := c.objectTrackers.GetKey(key); !ok {
				untracked = append(untracked, key)
			}
		}
		if len(untracked) > retireBatchMinAssigned {
			assignedObjs, err = c.reconcileRetiredBatch(ctx, le, engine, assignedObjs, untracked)
			if err != nil {
				return true, err
			}
		}
	}

	// Run a tracker for each assigned object.
	c.syncTrackers(le, assignedObjs)
	return true, nil
}

// reconcileRetiredBatch scans untracked objects in bounded read snapshots
// (keeping the worker WatchLoop's ReadSet scoped to keypair edges) and detaches
// completed retired/superseded objects in batches of retireBatchLimit per write
// transaction before objectTrackers are spawned.
func (c *Controller) reconcileRetiredBatch(
	ctx context.Context,
	le *logrus.Entry,
	engine world.Engine,
	assignedObjs []string,
	untracked []string,
) ([]string, error) {
	// Walk untracked once in bounded slices so each read snapshot and write
	// transaction stays short and yields the World writer between batches.
	retired := make(map[string]struct{})
	for offset := 0; offset < len(untracked); {
		var batch []string
		nextOffset := offset
		err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
			// Reset slice cursors so transaction retries scan the same window.
			batch = batch[:0]
			nextOffset = offset
			scanned := 0
			for nextOffset < len(untracked) && len(batch) < retireBatchLimit && scanned < retireScanLimit {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				key := untracked[nextOffset]
				nextOffset++
				scanned++
				ready, err := forge_task.ObjectReadyToRetire(ctx, snap, key)
				if err != nil {
					continue
				}
				if ready {
					batch = append(batch, key)
				}
			}
			return nil
		})
		if err != nil {
			return assignedObjs, err
		}
		offset = nextOffset
		if len(batch) == 0 {
			continue
		}

		// Detach the ready batch in a single write transaction.
		var detached []string
		err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
			// Reconcile every ready key in one commit, resetting on retry.
			detached = detached[:0]
			for _, key := range batch {
				done, err := forge_task.ReconcileRetiredObject(ctx, tx, key)
				if err != nil {
					return err
				}
				if done {
					detached = append(detached, key)
				}
			}
			return nil
		})
		if err != nil {
			return assignedObjs, err
		}
		for _, key := range detached {
			retired[key] = struct{}{}
		}
		if len(detached) > 0 {
			le.WithField("retired", len(detached)).
				WithField("total_retired", len(retired)).
				WithField("remaining_scan", len(untracked)-offset).
				Info("worker batch-retired completed assignments")
		}
	}
	if len(retired) == 0 {
		return assignedObjs, nil
	}

	// Filter detached keys out before syncing live trackers.
	remaining := make([]string, 0, len(assignedObjs)-len(retired))
	for _, key := range assignedObjs {
		if _, ok := retired[key]; !ok {
			remaining = append(remaining, key)
		}
	}
	return remaining, nil
}

// syncTrackers runs one object tracker per assigned object key, stopping the
// trackers of keys no longer assigned, and logs what changed. A read error
// does not call it, so a failed read keeps the current trackers.
func (c *Controller) syncTrackers(le *logrus.Entry, assignedObjs []string) {
	added, removed := c.objectTrackers.SyncKeys(assignedObjs, true)
	le = le.WithField("assigned", len(assignedObjs))
	if len(added) == 0 && len(removed) == 0 {
		le.Debug("worker assignments unchanged")
		return
	}
	le.Infof("worker assignments changed: added %v, removed %v", added, removed)
}

// _ is a type assertion
var _ world_control.WatchLoopChangesHandler = (*Controller)(nil).ProcessState
