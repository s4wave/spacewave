package repofs

import (
	"context"

	hydra_git "github.com/s4wave/spacewave/db/git"
	"github.com/s4wave/spacewave/db/world"
)

// Engine builds repo transactions against one world object.
type Engine struct {
	// objectWatch reports changes to the repo object.
	*objectWatch
	// ws is the source world state.
	ws world.WorldState
}

// NewEngine constructs a repo filesystem engine. The caller keeps ownership of
// obj and releases it after Close.
func NewEngine(ctx context.Context, ws world.WorldState, obj world.ObjectState) *Engine {
	return &Engine{objectWatch: newObjectWatch(ctx, ws, obj), ws: ws}
}

// NewTransaction opens a repo transaction. A change callback registered after
// it also reports a change made between the two calls.
func (e *Engine) NewTransaction(ctx context.Context, write bool) (hydra_git.Tx, error) {
	// Return a nil interface if opening the transaction fails.
	tx, err := newProjectionTx(ctx, e.ws, e.obj, write)
	if err != nil {
		return nil, err
	}
	e.setBase(tx.root, tx.rev)
	return tx, nil
}

// Close releases the repo filesystem engine lifecycle.
func (e *Engine) Close() {
	e.close()
}

// _ is a type assertion
var _ hydra_git.Engine = (*Engine)(nil)
