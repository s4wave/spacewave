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
	return tr.objTypeCtr.GetValue(), nil
}
