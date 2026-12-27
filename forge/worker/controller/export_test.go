package worker_controller

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
)

// ProcessObject runs one tracker reconciliation for objKey against ws and
// returns the object type the tracker would execute.
func (c *Controller) ProcessObject(ctx context.Context, ws world.WorldState, objKey string) (string, error) {
	_, tr := c.newObjectTracker(objKey)
	if _, err := tr.processState(ctx, c.le, ws, nil, nil, 0); err != nil {
		return "", err
	}
	return tr.desiredObjType, nil
}

// ProcessAssignedObject runs one assigned-object reconciliation for objKey
// against ws, releasing it if it needs no worker. It returns the object type
// the tracker would execute and whether the tracker keeps watching.
func (c *Controller) ProcessAssignedObject(ctx context.Context, ws world.WorldState, objKey string) (string, bool, error) {
	_, tr := c.newObjectTracker(objKey)
	watching, err := tr.processAssignedState(ctx, c.le, ws, nil, nil, 0)
	return tr.desiredObjType, watching, err
}

// SyncTrackers starts the object trackers under ctx and reconciles them with
// objKeys, as one run of the Worker's watch loop does.
func (c *Controller) SyncTrackers(ctx context.Context, objKeys []string) {
	c.objectTrackers.SetContext(ctx, true)
	c.syncTrackers(c.le, objKeys)
}
