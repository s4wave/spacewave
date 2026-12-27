package execution_controller

import (
	"context"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/world"
)

// countingEngine counts the write transactions opened on a World.
type countingEngine struct {
	world.Engine
	// waiting counts the writers queued for the World's writer slot.
	waiting atomic.Int64
	// writes counts the write transactions opened.
	writes atomic.Int64
}

// NewTransaction opens a transaction and counts a write.
func (e *countingEngine) NewTransaction(ctx context.Context, write bool) (world.Tx, error) {
	// Leave reads uncounted.
	if !write {
		return e.Engine.NewTransaction(ctx, false)
	}

	// Count the writer while it waits and once it opens.
	e.waiting.Add(1)
	defer e.waiting.Add(-1)
	tx, err := e.Engine.NewTransaction(ctx, true)
	if err == nil {
		e.writes.Add(1)
	}
	return tx, err
}

// _ is a type assertion
var _ world.Engine = (*countingEngine)(nil)
