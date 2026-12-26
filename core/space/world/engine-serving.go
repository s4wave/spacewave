package space_world

import (
	"context"

	"github.com/sirupsen/logrus"
)

// AcquireEngine holds the serving engine open until release. Release after
// WaitEngineReplaced and write through another reference: a write on a reloading
// adapter waits for all holds, including the caller's own hold.
func (a *Adapter) AcquireEngine(ctx context.Context) (*Engine, func(), error) {
	// Hold the engine once one serves.
	var engine *Engine
	err := a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		if engine = a.engine; engine != nil {
			a.holders++
		}
		return engine != nil, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return engine, a.releaseEngine, nil
}

// releaseEngine drops one AcquireEngine hold.
func (a *Adapter) releaseEngine() {
	a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.holders--
		broadcast()
	})
}

// WaitEngineReplaced waits until engine no longer serves.
func (a *Adapter) WaitEngineReplaced(ctx context.Context, engine *Engine) error {
	return a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return a.engine != engine, nil
	})
}

// serveEngines serves an engine at the installed head until ctx ends. When a
// checkpoint replaces the World with one below the head (see
// noteReplacementLocked), or an operation changes its transforms, it retires
// the engine and serves a new one at the installed head, so every structure the
// engine keys by seqno starts over.
func (a *Adapter) serveEngines(ctx context.Context) error {
	for {
		// Build and publish the engine.
		engine, err := a.serve(ctx)
		if err != nil {
			return err
		}

		// Replace the engine when another World replaces its own. A lookup
		// withdraws it before releasing its hold, so retire closes an engine
		// no lookup publishes, and its open transactions end with
		// world.ErrEngineRetired, which their callers run again on the next.
		if a.waitReplaced(ctx) {
			a.retire()
			if err := engine.retire(); err != nil {
				a.le.WithError(err).Warn("unable to retire the engine of a replaced World")
			}
			continue
		}

		// Retire the engine and supersede its open transactions when the run ends.
		a.endAdmissions()
		a.retire()
		err = engine.retire()
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			a.readers = nil
		})
		return err
	}
}

// waitReplaced waits until another World replaced the one the serving engine
// was built at (see worldGen), returning true, or until ctx ends, returning
// false.
func (a *Adapter) waitReplaced(ctx context.Context) bool {
	err := a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return a.worldGen != a.engineGen, nil
	})
	return err == nil
}

// retire stops serving the engine and waits for every hold on it.
func (a *Adapter) retire() {
	_ = a.bcast.Wait(context.Background(), func(broadcast func(), _ func() <-chan struct{}) (bool, error) {
		if a.engine != nil {
			a.engine = nil
			broadcast()
		}
		return a.holders == 0, nil
	})
}

// noteReplacementLocked notes a World replacement when a checkpoint install
// leaves the replay head at seqno below the published head, as when the
// checkpoint's World differs from the replay's and the install drops the
// replay positions. Seqnos at and below the published head then name other
// states, so nothing an engine keys by seqno, such as its durable seqno, its
// change watch or a WaitSeqno waiter, can follow the head down. installHead
// counts the replacement when it publishes the replay head, and the serving
// loop then retires the engine and serves a new one. Counting it here instead
// would let the loop build an engine at the old head with the new count, which
// would never be replaced. A replay check that is on has already reported the
// divergence. The caller holds bcast.
func (a *Adapter) noteReplacementLocked(next *InnerState, seqno uint64) {
	if a.head.Root.GetEmpty() || seqno >= a.head.Seqno {
		return
	}
	a.le.WithFields(logrus.Fields{
		"head-seqno":       a.head.Seqno,
		"head-root":        a.head.Root.MarshalString(),
		"checkpoint-seqno": seqno,
		"checkpoint-root":  next.GetHeadRef().GetRootRef().MarshalString(),
	}).Warn("checkpoint replaces the World below its head, serving it from a new engine")
	a.replacing = true
}
