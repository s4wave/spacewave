package s4db

import "context"

// appendRecord appends r after the published state and publishes the state
// derived from it, returning that state. The caller holds the writer lock.
// r's kind and body are set, and placement fills its header. A link precedes
// it when the record does not fit the chunk.
func (w *writer) appendRecord(ctx context.Context, r *record) (*state, error) {
	// Reserve the producer's chunks on a copy of the state before allocating
	// log or standby space. The reservation record has not yet been applied
	// to the public state.
	db := w.db
	base := db.cur.Load()
	next := base.derive()
	if r.kind == kindReserve {
		next.reserve(r.chunks, db.id)
	}

	// Place, write and publish the record.
	if err := w.append(ctx, base, next, r, nil); err != nil {
		return nil, err
	}
	return next, nil
}

// mark appends a mark record: a commit with no changes, which carries the
// writer's durable mark and keeps the open value chunks. The caller holds the
// writer lock.
func (w *writer) mark(ctx context.Context) error {
	_, err := w.appendRecord(ctx, newCommit(w.db.cur.Load().m))
	return err
}

// locked runs one scheduler slice through the same coordinator as transactions.
// Its hold contributes to the longest foreground wait when demand exists.
func (w *writer) locked(ctx context.Context, fn func() error) error {
	// Take one background grant. Per-caller aging cannot multiply this
	// turn.
	if err := w.take(ctx, true); err != nil {
		return err
	}
	defer w.unlock()

	// Run only the admitted slice while retaining native writer exclusion.
	return fn()
}

// reserve allocates n consecutive free chunks for a job of this handle and
// appends the reserve record listing them, returning them.
func (w *writer) reserve(ctx context.Context, n uint64) ([]uint64, error) {
	chunks := make([]uint64, n)
	err := w.locked(ctx, func() error {
		first := w.db.cur.Load().freeRun(n)
		for i := range chunks {
			chunks[i] = first + uint64(i) // #nosec G115 -- a chunk count.
		}
		_, err := w.appendRecord(ctx, &record{kind: kindReserve, chunks: chunks})
		return err
	})
	return chunks, err
}

// reserveRunAndManifest allocates runNeed (possibly scattered) free chunks for
// run output followed by mneed contiguous free chunks for the manifest, and
// appends one kindReserve record listing them.
func (w *writer) reserveRunAndManifest(ctx context.Context, runNeed, mneed uint64) ([]uint64, error) {
	var chunks []uint64
	err := w.locked(ctx, func() error {
		// Plan and reserve the run and manifest chunks under the writer lock.
		planned, ok := w.db.cur.Load().m.table.planRunAndManifest(runNeed, mneed, 0, 0)
		if !ok {
			return nil
		}
		chunks = planned
		if _, err := w.appendRecord(ctx, &record{kind: kindReserve, chunks: chunks}); err != nil {
			chunks = nil
			return err
		}
		return nil
	})
	return chunks, err
}

// reserveRunAndManifestBelow atomically verifies under the writer lock that
// chunk top still holds wantKind at the end of the file with mneed contiguous
// free chunks and runNeed+mneed+headroom total free chunks strictly below top,
// and reserves runNeed (possibly scattered) run chunks followed by mneed
// contiguous manifest chunks without extending the file.
func (w *writer) reserveRunAndManifestBelow(ctx context.Context, runNeed, mneed, top, headroom uint64, wantKind uint8) ([]uint64, bool, error) {
	var chunks []uint64
	var ok bool
	err := w.locked(ctx, func() error {
		// Confirm the tail chunk, plan below it, and record the reservation.
		cur := w.db.cur.Load()
		if cur.tableEnd() != top+1 || cur.chunk(top).kind != wantKind {
			return nil
		}
		planned, fits := cur.m.table.planRunAndManifest(runNeed, mneed, top, headroom)
		if !fits {
			return nil
		}
		chunks = planned
		if _, err := w.appendRecord(ctx, &record{kind: kindReserve, chunks: chunks}); err != nil {
			chunks = nil
			return err
		}
		ok = true
		return nil
	})
	return chunks, ok, err
}

// reserveBelow atomically verifies under the writer lock that chunk top still
// holds wantKind at the end of the file with n consecutive free chunks and
// headroom additional free chunks strictly below top, and reserves those n
// chunks without extending the file. It returns ok=false when the tail or free
// space no longer qualifies.
func (w *writer) reserveBelow(ctx context.Context, n, top, headroom uint64, wantKind uint8) ([]uint64, bool, error) {
	return w.reserveRunAndManifestBelow(ctx, 0, n, top, headroom, wantKind)
}

// freeBatch bounds each reclaim record to well below the standby chunk.
const freeBatch = 256

// free returns still-unused reservations in bounded writer steps. Retrying a
// partial cleanup cannot free chunks that have since become live run output.
func (w *writer) free(ctx context.Context, chunks []uint64) error {
	for len(chunks) != 0 {
		batch := chunks[:min(len(chunks), freeBatch)]
		if err := w.locked(ctx, func() error {
			// Completed run/manifest output is never disposable reservation cleanup.
			unused := w.db.cur.Load().reservedBy(batch, w.db.id)
			if len(unused) == 0 {
				return nil
			}
			_, err := w.appendRecord(ctx, &record{kind: kindFree, chunks: unused})
			return err
		}); err != nil {
			return err
		}
		chunks = chunks[len(batch):]
	}
	return nil
}
