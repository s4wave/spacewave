package common

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
)

// punchPlan is where PunchFreePages looks for free pages that hold blocks. It
// is read without a lock beside running writers, so it only suggests: each
// slice reads the free list again under the writer turn before it punches.
type punchPlan struct {
	// trunks are the free list's trunk pages with such leaves, in list order,
	// that no slice has taken.
	trunks []punchTrunk
	// data has a bit for each page of the file that held blocks.
	data []uint64
}

// punchTrunk is one trunk page of a punchPlan.
type punchTrunk struct {
	// page is the trunk's page number.
	page uint32
	// leaves counts its leaves that held blocks.
	leaves int
}

// holdsData reports whether page held blocks when the plan was made.
func (p *punchPlan) holdsData(page uint32) bool {
	i := int(page / 64)
	return i < len(p.data) && p.data[i]&(1<<(page%64)) != 0
}

// PunchFreePages hands the disk blocks of about pages of the file's free pages
// back to the file system, leaving the pages free and the file's size as it
// is. It moves no page and writes no log. It returns ErrFreePagesBusy when a
// reader or another checkpoint keeps the log from being copied, and
// errors.ErrUnsupported where the file or platform cannot do it. punched is
// zero once no page of its plan is left; the next call plans again.
//
// SQLite's free list is a chain of trunk pages, each listing leaf pages.
// SQLite never reads a leaf's content, so only leaves are punched. A slice
// punches a page only under the writer turn and SQLite's write lock, which
// keep every commit out from the check to the last punch, and only when:
//
//   - The database file holds the whole log. SQLite marks the log fully copied
//     only after it synced the file, so a crash recovers a state in which the
//     page is free, and only when no reader keeps an older snapshot, so no
//     reader finds the page live. PunchFreePages.tla checks both.
//   - No flush of the file failed since the Store opened it, not even one
//     SQLite forgot, as fileMark.syncDatabase describes.
//   - The file's own free list, read again now, names the page as a leaf.
//   - In a file with a pointer map, the map marks the page free as well.
//
// A mismatch between any of these fails the slice before it punches anything.
//
// Cost per plan, outside the turn: one checkpoint, one read per trunk page and
// one seek pair per extent of the file. A checkpoint that tears the walk costs
// a second one under a turn. Cost per slice: one checkpoint and one flush
// outside the turn, and under it one of each for the few frames landed since,
// a read of each trunk page up to the slice's last, and one fallocate per run
// of adjacent pages. A slice takes whole trunks, at least one, of up to a
// quarter of the page size in leaves.
func (s *Store[T]) PunchFreePages(ctx context.Context, pages int) (punched, free int64, hold time.Duration, err error) {
	// Require a file whose checkpoints sync it and a pool with a connection
	// to spare for the checkpoint under the turn.
	if pages <= 0 {
		return 0, 0, 0, errors.New("sqlite: punch needs a positive page count")
	}
	if s.unsynced || !s.snapshotReads || s.readOnly || s.hold == nil {
		return 0, 0, 0, fmt.Errorf("sqlite: punch free pages: %w", errors.ErrUnsupported)
	}
	s.punchMtx.Lock()
	defer s.punchMtx.Unlock()
	f, err := s.punchFD()
	if err != nil {
		return 0, 0, 0, err
	}

	// Plan on the first call and after a finished plan. Copy the log first,
	// since the plan reads only the file.
	if s.punch == nil {
		if err := s.copyLog(ctx); err != nil {
			return 0, 0, 0, err
		}
		if s.punch, hold, err = s.planPunch(ctx, f); err != nil {
			return 0, 0, hold, err
		}
	}

	// Punch the next batch that still holds a page to punch. A batch whose
	// trunks were all allocated since the plan punches none.
	for len(s.punch.trunks) != 0 {
		batch, count := 0, 0
		for batch < len(s.punch.trunks) && count < pages {
			count += s.punch.trunks[batch].leaves
			batch++
		}
		var held time.Duration
		punched, free, held, err = s.punchBatch(ctx, f, batch)
		hold += held
		if errors.Is(err, kvtx.ErrFreePagesBusy) {
			return 0, 0, hold, err
		}
		if err != nil {
			s.punch = nil
			return punched, free, hold, err
		}
		s.punch.trunks = s.punch.trunks[batch:]
		if punched != 0 {
			return punched, free, hold, nil
		}
	}

	// Report the free pages the finished plan leaves.
	s.punch = nil
	err = s.db.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free)
	return 0, free, hold, err
}

// punchBatch punches the leaves of the plan's first batch trunks in one writer
// turn and reports how long it held it.
func (s *Store[T]) punchBatch(ctx context.Context, f *os.File, batch int) (punched, free int64, hold time.Duration, err error) {
	hold, err = s.withSettledFile(ctx, f, func(h *fileHeader) error {
		free = int64(h.free)
		punched, err = s.punchTrunks(ctx, f, h, batch)
		return err
	})
	return punched, free, hold, err
}

// withSettledFile calls fn with the file's header in one writer turn, in which
// the file holds, synced, the whole log and no commit changes it. It reports
// how long it held the turn.
func (s *Store[T]) withSettledFile(ctx context.Context, f *os.File, fn func(h *fileHeader) error) (hold time.Duration, err error) {
	// Copy and flush most of the log before taking the turn.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	if err := s.copyWholeLog(ctx, conn); err != nil && !errors.Is(err, kvtx.ErrFreePagesBusy) {
		return 0, err
	}
	if err := s.hold.mark.syncDatabase(); err != nil {
		return 0, fmt.Errorf("sqlite: punch free pages: a flush of the file failed: %w", err)
	}

	// Settle the file and call fn under the turn, which Discard ends.
	ktx, err := s.NewTransaction(ctx, true)
	if err != nil {
		return 0, err
	}
	turn := time.Now()
	tx := ktx.(*Tx)
	h, err := s.settleFile(ctx, tx, conn, f)
	if err == nil {
		err = fn(h)
	}
	tx.Discard()
	return time.Since(turn), err
}

// settleFile copies the rest of the log on conn while tx holds the write lock
// and returns the file's header, which it requires to match the database.
func (s *Store[T]) settleFile(ctx context.Context, tx *Tx, conn *sql.Conn, f *os.File) (*fileHeader, error) {
	// Copy the rest of the log, which no commit extends now.
	copyCtx, cancel := context.WithTimeout(ctx, walGapHold)
	err := s.copyWholeLog(copyCtx, conn)
	cut := copyCtx.Err() != nil && ctx.Err() == nil
	cancel()
	if err != nil {
		if cut {
			err = kvtx.ErrFreePagesBusy
		}
		return nil, err
	}

	// Require that no flush lost a page the log no longer has to hold.
	if err := s.hold.mark.syncDatabase(); err != nil {
		return nil, fmt.Errorf("sqlite: punch free pages: a flush of the file failed: %w", err)
	}

	// Read the transaction's page and free counts.
	txConn, err := tx.execer()
	if err != nil {
		return nil, err
	}
	var count, free int64
	if err := txConn.QueryRowContext(ctx, "PRAGMA page_count").Scan(&count); err != nil {
		return nil, err
	}
	if err := txConn.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&free); err != nil {
		return nil, err
	}

	// Require the file's header to have the same.
	h, err := readFileHeader(f)
	if err != nil {
		return nil, err
	}
	if int64(h.pages) != count || int64(h.free) != free {
		return nil, fmt.Errorf("sqlite: punch free pages: file header has %d pages, %d free; the database has %d, %d free", h.pages, h.free, count, free)
	}
	return h, nil
}

// punchTrunks punches the leaves of the plan's first batch trunks in a file
// withSettledFile settled.
func (s *Store[T]) punchTrunks(ctx context.Context, f *os.File, h *fileHeader, batch int) (punched int64, err error) {
	// Read the leaves of the batch's trunks still in the free list that held
	// blocks. A trunk allocated since the plan is not found and drops out.
	want := make(map[uint32]struct{}, batch)
	for _, t := range s.punch.trunks[:batch] {
		want[t.page] = struct{}{}
	}
	var leaves []uint32
	err = h.walkTrunks(ctx, f, func(page uint32) bool {
		_, ok := want[page]
		return ok
	}, func(page uint32, listed []uint32) bool {
		delete(want, page)
		for _, leaf := range listed {
			if s.punch.holdsData(leaf) {
				leaves = append(leaves, leaf)
			}
		}
		return len(want) != 0
	})
	if err != nil {
		return 0, err
	}

	// Require the pointer map to agree on every leaf before the first punch.
	slices.Sort(leaves)
	if err := h.checkFree(f, leaves); err != nil {
		return 0, err
	}

	// Punch each run of adjacent leaves.
	for i := 0; i < len(leaves); {
		n := 1
		for i+n < len(leaves) && leaves[i+n] == leaves[i]+uint32(n) {
			n++
		}
		if err := punchFile(f, h.offset(leaves[i]), int64(n)*h.pageSize); err != nil {
			return punched, fmt.Errorf("sqlite: punch %d free pages at %d: %w", n, leaves[i], err)
		}
		punched += int64(n)
		i += n
	}
	return punched, nil
}

// punchFD returns the descriptor of the Store's file that its hold keeps open,
// so using it drops no lock. It refuses a file put at the path since the Store
// opened its own, which the Store's write lock does not cover.
func (s *Store[T]) punchFD() (*os.File, error) {
	// Take the descriptor writeBack uses.
	file, err := s.dbFile()
	if err != nil {
		return nil, err
	}
	s.hold.table.mtx.Lock()
	defer s.hold.table.mtx.Unlock()
	f, mark := s.hold.file.writeFD(file), s.hold.mark
	if file == "" || f == nil || mark == nil {
		return nil, fmt.Errorf("sqlite: punch free pages: no file: %w", errors.ErrUnsupported)
	}
	if info := s.hold.file.fdInfo; info == nil || !os.SameFile(info, mark.info) {
		return nil, errors.New("sqlite: punch free pages: the file at the path is not the one the store opened")
	}
	return f, nil
}

// copyLog runs copyWholeLog on a connection of its own.
func (s *Store[T]) copyLog(ctx context.Context) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return s.copyWholeLog(ctx, conn)
}

// copyWholeLog runs one passive checkpoint on conn and returns ErrFreePagesBusy
// unless the database file then holds, synced, every frame of the log.
func (s *Store[T]) copyWholeLog(ctx context.Context, conn *sql.Conn) error {
	// Checkpoint unless a flush of the file failed. A checkpoint that finds
	// another one running reports busy and no log size.
	var busy bool
	var logged, copied int
	err := s.flusher.Admit(func() error {
		return conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &logged, &copied)
	})
	switch {
	case err != nil:
		return err
	case busy:
		return kvtx.ErrFreePagesBusy
	case logged < 0:
		return fmt.Errorf("sqlite: punch free pages: no write-ahead log: %w", errors.ErrUnsupported)
	case copied != logged:
		return kvtx.ErrFreePagesBusy
	}
	return nil
}

// planPunch finds the free list's leaves that hold blocks, and reports how
// long it held the writer turn if it needed one.
func (s *Store[T]) planPunch(ctx context.Context, f *os.File) (p *punchPlan, hold time.Duration, err error) {
	// Map the pages that hold blocks.
	h, err := readFileHeader(f)
	if err != nil {
		return nil, 0, err
	}
	p = &punchPlan{data: make([]uint64, h.pages/64+1)}
	size := int64(h.pages) * h.pageSize
	for off := int64(0); off < size; {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		start, end, ok, err := nextData(f, off)
		if err != nil {
			return nil, 0, fmt.Errorf("sqlite: map the file's blocks: %w", err)
		}
		if !ok {
			break
		}
		for page := start/h.pageSize + 1; page <= (min(end, size)+h.pageSize-1)/h.pageSize; page++ {
			p.data[page/64] |= 1 << (page % 64)
		}
		off = max(end, off+1)
	}

	// List the trunks. A commit checkpointed beside the walk can tear the
	// list, so walk a torn one again in a turn, where it is whole or damaged.
	err = p.listTrunks(ctx, f, h)
	if errors.Is(err, errFreeList) {
		hold, err = s.withSettledFile(ctx, f, func(h *fileHeader) error {
			return p.listTrunks(ctx, f, h)
		})
	}
	if err != nil {
		return nil, hold, err
	}
	return p, hold, nil
}

// listTrunks sets the plan's trunks to those of h's free list with leaves that
// held blocks.
func (p *punchPlan) listTrunks(ctx context.Context, f *os.File, h *fileHeader) error {
	p.trunks = nil
	return h.walkTrunks(ctx, f, func(uint32) bool { return true }, func(page uint32, listed []uint32) bool {
		n := 0
		for _, leaf := range listed {
			if p.holdsData(leaf) {
				n++
			}
		}
		if n != 0 {
			p.trunks = append(p.trunks, punchTrunk{page: page, leaves: n})
		}
		return true
	})
}

// errFreeList reports a free list that is not one of a consistent file.
var errFreeList = errors.New("sqlite: inconsistent free list")

// fileHeader is the part of a database file's header that locates its free
// pages.
type fileHeader struct {
	// pageSize is the size of a page, and usable the part SQLite fills.
	pageSize, usable int64
	// pages counts the file's pages.
	pages uint32
	// trunk is the free list's first trunk page, zero for none, and free
	// counts the list's pages.
	trunk, free uint32
	// pointerMap is set when the file keeps a pointer map.
	pointerMap bool
}

// readFileHeader reads the header of the database file f.
func readFileHeader(f *os.File) (*fileHeader, error) {
	// Read the 100 byte header at the start of page 1.
	var b [100]byte
	if _, err := f.ReadAt(b[:], 0); err != nil {
		return nil, err
	}
	if string(b[:16]) != "SQLite format 3\x00" {
		return nil, errors.New("sqlite: not a database file")
	}

	// A stored page size of 1 means 65536.
	size := int64(binary.BigEndian.Uint16(b[16:]))
	if size == 1 {
		size = 65536
	}
	if size < 512 || size&(size-1) != 0 {
		return nil, fmt.Errorf("sqlite: page size %d", size)
	}
	return &fileHeader{
		pageSize:   size,
		usable:     size - int64(b[20]),
		pages:      binary.BigEndian.Uint32(b[28:]),
		trunk:      binary.BigEndian.Uint32(b[32:]),
		free:       binary.BigEndian.Uint32(b[36:]),
		pointerMap: binary.BigEndian.Uint32(b[52:]) != 0,
	}, nil
}

// offset returns where page starts in the file.
func (h *fileHeader) offset(page uint32) int64 {
	return int64(page-1) * h.pageSize
}

// walkTrunks follows the free list from its first trunk page and calls visit
// with each trunk want accepts and its leaves, until visit returns false. It
// reads 8 bytes of a trunk want refuses. It returns errFreeList for a list
// that leaves the file or outruns the header's free count.
func (h *fileHeader) walkTrunks(ctx context.Context, f *os.File, want func(page uint32) bool, visit func(page uint32, leaves []uint32) bool) error {
	// Count each trunk and its leaves against the header's count, which also
	// ends a cycle.
	buf := make([]byte, h.pageSize)
	leaves := make([]uint32, 0, h.usable/4)
	seen := int64(0)
	for page := h.trunk; page != 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		if page < 2 || page > h.pages {
			return fmt.Errorf("%w: trunk %d of %d pages", errFreeList, page, h.pages)
		}
		b, wanted := buf[:8], want(page)
		if wanted {
			b = buf
		}
		if _, err := f.ReadAt(b, h.offset(page)); err != nil {
			return err
		}
		next, n := binary.BigEndian.Uint32(b), int64(binary.BigEndian.Uint32(b[4:]))
		seen += 1 + n
		if n > h.usable/4-2 || seen > int64(h.free) {
			return fmt.Errorf("%w: trunk %d lists %d leaves, %d of %d free pages seen", errFreeList, page, n, seen, h.free)
		}

		// Hand over the leaves of a wanted trunk.
		if wanted {
			leaves = leaves[:0]
			for i := range n {
				leaf := binary.BigEndian.Uint32(b[8+4*i:])
				if leaf < 2 || leaf > h.pages {
					return fmt.Errorf("%w: trunk %d lists page %d of %d", errFreeList, page, leaf, h.pages)
				}
				leaves = append(leaves, leaf)
			}
			if !visit(page, leaves) {
				return nil
			}
		}
		page = next
	}
	return nil
}

// pointerMapFree is the pointer map's type of a page in the free list.
const pointerMapFree = 2

// checkFree returns errFreeList unless the file's pointer map marks each of
// pages, sorted, free and none is listed twice. A file without a pointer map
// is checked for duplicates only.
//
// A pointer map page holds a 5 byte entry, a type and a parent, for each of
// the pages that follow it. The first is page 2, and the page holding byte
// 1<<30, where SQLite locks, is never one.
func (h *fileHeader) checkFree(f *os.File, pages []uint32) error {
	// Read each map page once, since pages is sorted.
	var held int64
	buf := make([]byte, h.pageSize)
	span, lockPage := h.usable/5+1, (1<<30)/h.pageSize+1
	for i, listed := range pages {
		if i != 0 && pages[i-1] == listed {
			return fmt.Errorf("%w: page %d listed twice", errFreeList, listed)
		}
		if !h.pointerMap {
			continue
		}
		page := int64(listed)
		at := (page-2)/span*span + 2
		if at == lockPage {
			at++
		}
		if page <= at || page == lockPage {
			return fmt.Errorf("%w: page %d can never be free", errFreeList, page)
		}
		if at != held {
			if _, err := f.ReadAt(buf, (at-1)*h.pageSize); err != nil {
				return err
			}
			held = at
		}
		if kind := buf[5*(page-at-1)]; kind != pointerMapFree {
			return fmt.Errorf("%w: page %d has pointer map type %d", errFreeList, page, kind)
		}
	}
	return nil
}
