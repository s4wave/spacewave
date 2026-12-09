package refwalk

import (
	"context"
	"time"

	"golang.org/x/sync/errgroup"
)

// WalkSession holds the resumable depth-first state of one Walk, so an online
// caller can step through the graph in bounded time slices without losing its
// place or holding read transactions open between slices.
//
// Discard the session after Step returns a non-nil error; popped frames remain
// active on error and cannot be safely resumed.
type WalkSession struct {
	wk *walk
}

// NewSession starts a resumable walk below root on w. Call Step repeatedly
// until it returns done == true.
func (w *Walker) NewSession(root Node) *WalkSession {
	return &WalkSession{
		wk: &walk{w: w, stack: []entry{{node: root}}, active: make(map[activeKey]*frame)},
	}
}

// Step advances the walk session by one or more batches until the walk
// completes (done == true) or budget expires (budget > 0). A zero budget runs
// until completion. Discard the session if Step returns a non-nil error.
func (s *WalkSession) Step(ctx context.Context, budget time.Duration, visit func(ctx context.Context, batch []Visit) error) (bool, error) {
	// Set the optional time deadline for this slice.
	var deadline time.Time
	if budget > 0 {
		deadline = time.Now().Add(budget)
	}
	w := s.wk.w
	steps := 0
	for len(s.wk.stack) != 0 {
		// Enforce budget after at least one take, even across already-finished leaves.
		if steps > 0 && !deadline.IsZero() && time.Now().After(deadline) {
			return false, nil
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}

		// Take the next batch of blocks neither finished nor in progress.
		batch, frames, err := s.wk.take(ctx)
		if err != nil {
			return false, err
		}
		steps++
		if len(batch) == 0 {
			continue
		}

		// Prefetch leaf existence and stored block bytes in batched snapshots
		// when supported, then decode and extract refs concurrently.
		prefetched, err := w.prefetchBatch(ctx, batch)
		if err != nil {
			return false, err
		}
		reads := make([]Visit, len(batch))
		eg, egCtx := errgroup.WithContext(ctx)
		eg.SetLimit(readers)
		for i, n := range batch {
			pf := prefetched[i]
			eg.Go(func() (err error) {
				reads[i], err = w.readPrefetched(egCtx, n, pf)
				return err
			})
		}
		if err := eg.Wait(); err != nil {
			return false, err
		}
		if err := visit(ctx, reads); err != nil {
			return false, err
		}

		// Queue each block's children below it, then drop its own visit from
		// what it waits on.
		for i := range reads {
			children, err := w.queue(ctx, &reads[i])
			if err != nil {
				return false, err
			}
			f := frames[i]
			for _, child := range children {
				s.wk.stack = append(s.wk.stack, entry{node: child, parent: f})
			}
			f.pending += len(children)
			if err := s.wk.done(ctx, f); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}
