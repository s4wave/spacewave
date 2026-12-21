//go:build linux && cgo

package common_test

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/store/kvtx/sqlite/cgo"
	"github.com/s4wave/spacewave/db/store/kvtx/sqlite/common"
)

// openFreed opens a store at path whose file has many free pages.
func openFreed(t *testing.T, path string) kvtx.FreePageStore {
	// Write 64 values of 64 KiB, then delete them.
	t.Helper()
	db, err := cgo.Open(t.Context(), path, "kv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, remove := range []bool{false, true} {
		tx, err := db.NewTransaction(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		for i := range 64 {
			key := fmt.Appendf(nil, "k%d", i)
			if remove {
				err = errors.Join(err, tx.Delete(t.Context(), key))
			} else {
				err = errors.Join(err, tx.Set(t.Context(), key, make([]byte, 64<<10)))
			}
		}
		if err := errors.Join(err, tx.Commit(t.Context())); err != nil {
			t.Fatal(err)
		}
		tx.Discard()
	}
	return db
}

// punchOne punches one slice, waiting out the store's own checkpoints.
func punchOne(t *testing.T, db kvtx.FreePageStore) (int64, error) {
	t.Helper()
	for t.Context().Err() == nil {
		n, _, _, err := db.PunchFreePages(t.Context(), 32)
		if !errors.Is(err, kvtx.ErrFreePagesBusy) {
			return n, err
		}
	}
	return 0, t.Context().Err()
}

// TestPunchStopsAfterFailedFlush checks that one failed flush of the database
// file ends punching for good, though later flushes succeed.
func TestPunchStopsAfterFailedFlush(t *testing.T) {
	// Fail one flush.
	db := openFreed(t, filepath.Join(t.TempDir(), "punch.db"))
	restore := common.SetDatabaseSync(func(*os.File) error { return syscall.EIO })
	n, err := punchOne(t, db)
	restore()
	if n != 0 || !errors.Is(err, syscall.EIO) {
		t.Fatalf("punched %d pages after a failed flush, err %v", n, err)
	}

	// A flush that would succeed does not clear it.
	if n, err := punchOne(t, db); n != 0 || !errors.Is(err, syscall.EIO) {
		t.Fatalf("punched %d pages later, err %v", n, err)
	}
}

// TestPunchRefusesReplacedFile checks that a file renamed over the store's own
// is never punched.
func TestPunchRefusesReplacedFile(t *testing.T) {
	// Punch once, then put a copy at the path.
	path := filepath.Join(t.TempDir(), "punch.db")
	db := openFreed(t, path)
	if n, err := punchOne(t, db); n == 0 || err != nil {
		t.Fatalf("punched %d pages, err %v", n, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(path+".copy", b, 0o600), os.Rename(path+".copy", path)); err != nil {
		t.Fatal(err)
	}

	// The next slice fails and leaves every block of the copy.
	if n, err := punchOne(t, db); n != 0 || err == nil || !strings.Contains(err.Error(), "not the one") {
		t.Fatalf("punched %d pages of a replaced file, err %v", n, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if disk := info.Sys().(*syscall.Stat_t).Blocks * 512; disk < int64(len(b)) {
		t.Fatalf("the copy holds %d of %d bytes", disk, len(b))
	}
}

// TestPunchReportsDamagedFreeList checks that a free list that leaves the file
// fails the punch, rather than passing for one a checkpoint tore.
func TestPunchReportsDamagedFreeList(t *testing.T) {
	// Finish a plan, so the next call makes a new one.
	path := filepath.Join(t.TempDir(), "punch.db")
	db := openFreed(t, path)
	for n := int64(1); n != 0; {
		var err error
		if n, err = punchOne(t, db); err != nil {
			t.Fatal(err)
		}
	}

	// Point the first trunk past the end of the file. Leave f open, since its
	// close would drop the store's locks.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	header := make([]byte, 100)
	if _, err := f.ReadAt(header, 0); err != nil {
		t.Fatal(err)
	}
	trunk := int64(binary.BigEndian.Uint32(header[32:]))
	pageSize := int64(binary.BigEndian.Uint16(header[16:]))
	if _, err := f.WriteAt([]byte{0xff, 0xff, 0xff, 0xf0}, (trunk-1)*pageSize); err != nil {
		t.Fatal(err)
	}
	if n, err := punchOne(t, db); n != 0 || err == nil || !strings.Contains(err.Error(), "inconsistent free list") {
		t.Fatalf("punched %d pages of a damaged list, err %v", n, err)
	}
}
