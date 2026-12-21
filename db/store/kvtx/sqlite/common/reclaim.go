package common

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// ReclaimFreePages returns up to pages of the file's free pages to the disk
// with PRAGMA incremental_vacuum, in one write transaction that waits for the
// writer turn as ctx's class, so a background reclaim lets queued foreground
// writes go first. SQLite moves pages from the end of the file into free
// slots, updates their parents and pointer map, and truncates the file by the
// pages it freed when a checkpoint copies the whole WAL. A file made without
// incremental auto_vacuum returns no pages, and its free pages stay in it.
//
// It commits ordered, without a flush of its own: a crash loses only the
// moves, never a key or value, and the next flush makes them durable. hold is
// the time from the writer turn to the end of COMMIT, the time foreground
// writers queue behind it.
//
// Cost per call: one writer turn holding SQLite's write lock while it moves at
// most pages pages, each a page read and write plus its parent's and pointer
// map's update in the WAL, and two free list reads. The caller sizes pages to
// bound the hold.
func (s *Store[T]) ReclaimFreePages(ctx context.Context, pages int) (reclaimed, free int64, hold time.Duration, err error) {
	// Take the writer turn as ctx's class on the kept write connection.
	if pages <= 0 {
		return 0, 0, 0, errors.New("sqlite: reclaim needs a positive page count")
	}
	ktx, err := s.NewTransaction(ctx, true)
	if err != nil {
		return 0, 0, 0, err
	}
	turn := time.Now()
	tx := ktx.(*Tx)
	defer tx.Discard()
	conn, err := tx.execer()
	if err != nil {
		return 0, 0, 0, err
	}

	// Move up to pages pages, counting the free list before and after.
	// SQLite frees one page per step of the pragma, so read every row.
	var before int64
	if err := conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&before); err != nil {
		return 0, 0, 0, err
	}
	rows, err := conn.QueryContext(ctx, "PRAGMA incremental_vacuum("+strconv.Itoa(pages)+")")
	if err != nil {
		return 0, 0, 0, err
	}
	for rows.Next() {
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, 0, 0, err
	}
	if err := conn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free); err != nil {
		return 0, 0, 0, err
	}

	// Commit the moves ordered; a refused commit rolls them back. The hold
	// ends with COMMIT, before the WAL flow wait that follows it.
	seq, err := tx.commit(ctx)
	hold = time.Since(turn)
	if err != nil {
		return 0, 0, hold, err
	}
	if seq != 0 {
		tx.flow.wait(ctx, seq)
	}
	return before - free, free, hold, nil
}
