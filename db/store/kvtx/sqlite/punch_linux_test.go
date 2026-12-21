//go:build linux && !js

package store_kvtx_sqlite

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
)

// punchValue is the value of key i's write number gen, spanning pages.
func punchValue(i, gen int) []byte {
	return bytes.Repeat(fmt.Appendf(nil, "%08d/%012d;", i, gen), 700)
}

// punchKey is key i.
func punchKey(i int) []byte { return []byte("k" + strconv.Itoa(i)) }

// punchUpdate commits one write transaction of update.
func punchUpdate(t testing.TB, db Store, update func(tx kvtx.Tx) error) {
	// Commit the update or fail the test.
	t.Helper()
	tx, err := db.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	if err := update(tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// punchFill writes keys 0 to n and deletes all but every eighth.
func punchFill(t testing.TB, db Store, n int) {
	t.Helper()
	punchUpdate(t, db, func(tx kvtx.Tx) (err error) {
		for i := range n {
			err = errors.Join(err, tx.Set(t.Context(), punchKey(i), punchValue(i, 0)))
		}
		return err
	})
	punchUpdate(t, db, func(tx kvtx.Tx) (err error) {
		for i := range n {
			if i%8 != 0 {
				err = errors.Join(err, tx.Delete(t.Context(), punchKey(i)))
			}
		}
		return err
	})
}

// punchAll punches until no page is left and returns the pages punched,
// retrying a busy slice for up to 10 seconds.
func punchAll(t testing.TB, db Store, pages int) int64 {
	t.Helper()
	var total int64
	for deadline := time.Now().Add(10 * time.Second); ; {
		n, _, _, err := db.PunchFreePages(t.Context(), pages)
		if errors.Is(err, kvtx.ErrFreePagesBusy) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if total += n; n == 0 {
			return total
		}
	}
}

// punchCheck requires integrity and key i to hold want(i), nil for absent.
func punchCheck(t testing.TB, db Store, n int, want func(i int) []byte) {
	// Check SQLite's own structures.
	t.Helper()
	var ok string
	if err := db.GetDB().QueryRowContext(t.Context(), "PRAGMA integrity_check").Scan(&ok); err != nil || ok != "ok" {
		t.Fatalf("integrity %q, err %v", ok, err)
	}

	// Compare every key.
	tx, err := db.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i := range n {
		got, found, err := tx.Get(t.Context(), punchKey(i))
		if w := want(i); err != nil || found != (w != nil) || !bytes.Equal(got, w) {
			t.Fatalf("key %d: found %v, %d bytes, err %v", i, found, len(got), err)
		}
	}
}

// punchKept is the value punchFill leaves at key i.
func punchKept(i int) []byte {
	if i%8 != 0 {
		return nil
	}
	return punchValue(i, 0)
}

// diskBytes returns the bytes the file at path takes on disk, and its size.
func diskBytes(t testing.TB, path string) (disk, size int64) {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Blocks * 512, st.Size
}

// TestSQLitePunchFreePages checks that punching returns the free pages' blocks
// and keeps the file's size, free count and values, that a second run finds
// nothing, that the pages take new values, and that a vacuum still works.
func TestSQLitePunchFreePages(t *testing.T) {
	// Free most of a file and punch it.
	path := filepath.Join(t.TempDir(), "punch.db")
	db, err := Open(t.Context(), path, "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	punchFill(t, db, 512)
	punched := punchAll(t, db, 256)
	disk, size := diskBytes(t, path)
	if punched == 0 || disk > size/3 {
		t.Fatalf("punched %d pages; %d of %d bytes on disk", punched, disk, size)
	}
	punchCheck(t, db, 512, punchKept)
	if n := punchAll(t, db, 256); n != 0 {
		t.Fatalf("a second run punched %d pages", n)
	}

	// Fill the holes again, then punch and vacuum what a delete frees.
	punchFill(t, db, 512)
	if n := punchAll(t, db, 256); n == 0 {
		t.Fatal("no page punched after a refill")
	}
	for {
		n, _, _, err := db.ReclaimFreePages(t.Context(), 512)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	punchCheck(t, db, 512, punchKept)
}

// TestSQLitePunchWaitsForReader checks that no page is punched while a
// snapshot from before the delete that freed it is open.
func TestSQLitePunchWaitsForReader(t *testing.T) {
	// Open a snapshot of values the database file holds, then delete them.
	db, err := Open(t.Context(), filepath.Join(t.TempDir(), "punch.db"), "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	punchUpdate(t, db, func(tx kvtx.Tx) (err error) {
		for i := range 256 {
			err = errors.Join(err, tx.Set(t.Context(), punchKey(i), punchValue(i, 0)))
		}
		return err
	})
	punchAll(t, db, 32)
	old, err := db.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Discard()
	if _, _, err := old.Get(t.Context(), punchKey(0)); err != nil {
		t.Fatal(err)
	}
	punchUpdate(t, db, func(tx kvtx.Tx) (err error) {
		for i := range 256 {
			err = errors.Join(err, tx.Delete(t.Context(), punchKey(i)))
		}
		return err
	})

	// Every slice is refused or finds nothing, and the snapshot reads all.
	for range 20 {
		if n, _, _, err := db.PunchFreePages(t.Context(), 1024); n != 0 || err != nil && !errors.Is(err, kvtx.ErrFreePagesBusy) {
			t.Fatalf("punched %d pages under a reader, err %v", n, err)
		}
	}
	for i := range 256 {
		if got, _, err := old.Get(t.Context(), punchKey(i)); err != nil || !bytes.Equal(got, punchValue(i, 0)) {
			t.Fatalf("snapshot key %d: %d bytes, err %v", i, len(got), err)
		}
	}
	old.Discard()

	// The first run may use up a plan made before the delete was copied.
	if n := punchAll(t, db, 1024) + punchAll(t, db, 1024); n == 0 {
		t.Fatal("nothing punched after the reader ended")
	}
}

// TestSQLitePunchRefusesLivePage checks that a free list naming a live page
// fails the punch before any page is touched.
func TestSQLitePunchRefusesLivePage(t *testing.T) {
	// Free pages and close, which leaves the whole file checkpointed.
	path := filepath.Join(t.TempDir(), "punch.db")
	db, err := Open(t.Context(), path, "kv")
	if err != nil {
		t.Fatal(err)
	}
	punchFill(t, db, 64)
	var root int64
	if err := db.GetDB().QueryRowContext(t.Context(), "SELECT rootpage FROM sqlite_master WHERE name='kv'").Scan(&root); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Name the table's root page as the first trunk's first leaf.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var trunk [4]byte
	if _, err := f.ReadAt(trunk[:], 32); err != nil {
		t.Fatal(err)
	}
	at := int64(binary.BigEndian.Uint32(trunk[:])-1) * 4096
	if _, err := f.WriteAt(binary.BigEndian.AppendUint32(nil, uint32(root)), at+8); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// The punch fails and the file keeps every block.
	before, _ := diskBytes(t, path)
	db, err = Open(t.Context(), path, "kv")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	n, _, _, err := db.PunchFreePages(t.Context(), 1<<20)
	if n != 0 || err == nil || errors.Is(err, kvtx.ErrFreePagesBusy) {
		t.Fatalf("punched %d pages of a corrupt list, err %v", n, err)
	}
	if after, _ := diskBytes(t, path); after < before {
		t.Fatalf("disk bytes fell from %d to %d", before, after)
	}
}

// punchChildEnv names the database a TestSQLitePunchKilled child works on.
const punchChildEnv = "SPACEWAVE_PUNCH_CHILD"

// punchKilledKeys is how many keys the child rewrites.
const punchKilledKeys = 400

// punchChildFail reports err and ends the child.
func punchChildFail(err error) {
	fmt.Println("FAIL", err)
	os.Exit(3)
}

// punchChildRead reads random keys in one snapshot and requires each value to
// be whole.
func punchChildRead(db Store) error {
	// Read 20 keys in one transaction.
	tx, err := db.NewTransaction(context.Background(), false)
	if err != nil {
		return err
	}
	defer tx.Discard()
	for range 20 {
		k := rand.IntN(punchKilledKeys)
		got, ok, err := tx.Get(context.Background(), punchKey(k))
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		var key, gen int
		if _, err := fmt.Sscanf(string(got[:min(22, len(got))]), "%d/%d;", &key, &gen); err != nil || !bytes.Equal(got, punchValue(k, gen)) {
			return fmt.Errorf("key %d reads %d wrong bytes: %w", k, len(got), err)
		}
	}
	return nil
}

// punchChild rewrites, deletes, reads and punches until it is killed. It
// prints each write before it starts and after its commit is durable, as the
// key and its generation, negative for a delete.
func punchChild(t *testing.T, path string) {
	// Punch and read beside the writer.
	db, err := Open(t.Context(), path, "kv")
	if err != nil {
		punchChildFail(err)
	}
	var punched atomic.Int64
	go func() {
		for {
			n, _, _, err := db.PunchFreePages(context.Background(), 128)
			if err != nil && !errors.Is(err, kvtx.ErrFreePagesBusy) {
				punchChildFail(err)
			}
			punched.Add(n)
		}
	}()
	for range 3 {
		go func() {
			for {
				if err := punchChildRead(db); err != nil {
					punchChildFail(err)
				}
			}
		}()
	}

	// Write until killed.
	for gen := int(time.Now().UnixMicro() % 1e12); ; gen++ {
		i, value := rand.IntN(punchKilledKeys), gen
		if rand.IntN(2) == 0 {
			value = -gen
		}
		fmt.Println("TRY", i, value, 0)
		punchUpdate(t, db, func(tx kvtx.Tx) error {
			if value < 0 {
				return tx.Delete(t.Context(), punchKey(i))
			}
			return tx.Set(t.Context(), punchKey(i), punchValue(i, gen))
		})
		fmt.Println("OK", i, value, punched.Load())
	}
}

// TestSQLitePunchKilled kills a process that writes, reads and punches, over
// and over on one file, and checks after each kill that every reported commit
// reads back and the file is intact.
func TestSQLitePunchKilled(t *testing.T) {
	// Run as the child when asked.
	if path := os.Getenv(punchChildEnv); path != "" {
		punchChild(t, path)
		return
	}

	// Kill a child at a random moment each round.
	path := filepath.Join(t.TempDir(), "punch.db")
	state := map[int]int{}
	var punched int64
	for round := range 12 {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSQLitePunchKilled$")
		cmd.Env = append(os.Environ(), punchChildEnv+"="+path)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(time.Duration(300+rand.IntN(900))*time.Millisecond, func() { _ = cmd.Process.Kill() })

		// Follow its commits. The last write tried may have landed or not.
		tryKey, tryGen := -1, 0
		var got int64
		for lines := bufio.NewScanner(out); lines.Scan(); {
			var word string
			var i, gen int
			var n int64
			if strings.HasPrefix(lines.Text(), "FAIL") {
				t.Fatalf("round %d: %s", round, lines.Text())
			}
			if _, err := fmt.Sscan(lines.Text(), &word, &i, &gen, &n); err != nil {
				continue
			}
			switch word {
			case "TRY":
				tryKey, tryGen = i, gen
			case "OK":
				state[i], tryKey, got = gen, -1, n
			}
		}
		_ = cmd.Wait()
		punched += got

		// Settle that write by what the file holds, then check every key.
		db, err := Open(t.Context(), path, "kv")
		if err != nil {
			t.Fatal(err)
		}
		if tryKey >= 0 {
			tx, err := db.NewTransaction(t.Context(), false)
			if err != nil {
				t.Fatal(err)
			}
			value, found, err := tx.Get(t.Context(), punchKey(tryKey))
			tx.Discard()
			if err != nil {
				t.Fatal(err)
			}
			if tryGen < 0 && !found || tryGen > 0 && bytes.Equal(value, punchValue(tryKey, tryGen)) {
				state[tryKey] = tryGen
			}
		}
		punchCheck(t, db, punchKilledKeys, func(i int) []byte {
			if state[i] <= 0 {
				return nil
			}
			return punchValue(i, state[i])
		})
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if punched == 0 {
		t.Fatal("no child punched a page")
	}
	t.Logf("punched %d pages over the kills", punched)
}
