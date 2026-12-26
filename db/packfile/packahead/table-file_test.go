//go:build linux

package packahead

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// tableLog opens the Log in dir with a table file beside it and small packs.
func tableLog(t testing.TB, dir string) *Log {
	t.Helper()
	l, err := Open(t.Context(), filepath.Join(dir, "packs"), Options{
		MaxPackBlocks: 16, TableFile: filepath.Join(dir, "tables", "table"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// requireBlocks fails unless l returns every block.
func requireBlocks(t testing.TB, l *Log, blocks []Block) {
	t.Helper()
	for i, b := range blocks {
		if value, ok, err := l.Get(b.Key); err != nil || !ok || !bytes.Equal(value, b.Value) {
			t.Fatalf("block %d of %d: held %v, %v", i, len(blocks), ok, err)
		}
	}
}

// TestTableFileAdopted hands a Log over several times, each with values in a
// pack that is not finalized. Every Log takes the table of the one before, and
// serves, writes, evicts and hands over in turn.
func TestTableFileAdopted(t *testing.T) {
	dir := t.TempDir()
	var held []Block
	next := 0
	for round := range 5 {
		// Take the table, except in the first round, and find every value.
		l := tableLog(t, dir)
		if stats := l.GetOpenStats(); stats.Adopted != (round > 0) || stats.Entries != len(held) {
			t.Fatalf("round %d opened as %+v with %d values held", round, stats, len(held))
		}
		requireBlocks(t, l, held)

		// Write 5 packs of values, and one more value that starts a pack.
		for range 5*16 + 1 {
			b := testBlock(t, next, 200)
			next++
			if err := l.Append(t.Context(), []Block{b}); err != nil {
				t.Fatal(err)
			}
			held = append(held, b)
		}
		packs := waitFinalized(t, l, 5)

		// Evict the pack with the oldest values, whose slot a later one reuses.
		if err := l.Evict(t.Context(), packs[0].Seq); err != nil {
			t.Fatal(err)
		}
		held = held[packs[0].Blocks:]
		requireBlocks(t, l, held)
		l.Close()
		if err := l.TableError(); err != nil {
			t.Fatal(err)
		}

		// The table is the next Log's, so this one no longer knows.
		if _, _, err := l.Get(held[0].Key); err != ErrClosed {
			t.Fatalf("a read after Close returned %v, want ErrClosed", err)
		}
		if _, err := l.Has(held[0].Key); err != ErrClosed {
			t.Fatalf("a lookup after Close returned %v, want ErrClosed", err)
		}
	}

	// Check that an adopted pack still carries what its upload sends.
	l := tableLog(t, dir)
	defer l.Close()
	want := make(map[string][]byte)
	for _, b := range held {
		want[string(b.Key)] = b.Value
	}
	packs, _ := l.GetPacks()
	for _, info := range packs {
		checkPackSubset(t, info, want, Options{MaxPackBlocks: 16})
	}
}

// TestTableFileRefused changes the packs behind a closed table, as an older
// build does that knows nothing of its file. The next Log fills a new table.
func TestTableFileRefused(t *testing.T) {
	older := func(t *testing.T, dir string, use func(l *Log)) {
		l, err := Open(t.Context(), filepath.Join(dir, "packs"), Options{MaxPackBlocks: 16})
		if err != nil {
			t.Fatal(err)
		}
		use(l)
		l.Close()
	}
	extra := testBlock(t, 1000, 200)
	for name, change := range map[string]func(t *testing.T, dir string, blocks []Block) []Block{
		"recovered the open pack": func(t *testing.T, dir string, blocks []Block) []Block {
			older(t, dir, func(*Log) {})
			return blocks
		},
		"wrote": func(t *testing.T, dir string, blocks []Block) []Block {
			older(t, dir, func(l *Log) {
				if err := l.Append(t.Context(), []Block{extra}); err != nil {
					t.Fatal(err)
				}
			})
			return append(blocks, extra)
		},
		"evicted": func(t *testing.T, dir string, blocks []Block) []Block {
			older(t, dir, func(l *Log) {
				if err := l.Evict(t.Context(), 1); err != nil {
					t.Fatal(err)
				}
			})
			return blocks[16:]
		},
		"lost a pack": func(t *testing.T, dir string, blocks []Block) []Block {
			packs, err := filepath.Glob(filepath.Join(dir, "packs", "0000000000000001-*"))
			if err != nil || len(packs) != 1 {
				t.Fatalf("pack 1 is %v, %v", packs, err)
			}
			if err := os.Remove(packs[0]); err != nil {
				t.Fatal(err)
			}
			return blocks[16:]
		},
		"kept no table": func(t *testing.T, dir string, blocks []Block) []Block {
			t.Setenv(TableEnv, tableFill)
			l := tableLog(t, dir)
			requireBlocks(t, l, blocks)
			l.Close()
			if left, _ := filepath.Glob(filepath.Join(dir, "tables", "*")); len(left) != 0 {
				t.Fatalf("the switch left %v", left)
			}
			t.Setenv(TableEnv, "")
			return blocks
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Close a Log of two finalized packs and an open one.
			dir := t.TempDir()
			l := tableLog(t, dir)
			var blocks []Block
			for i := range 2*16 + 3 {
				blocks = append(blocks, testBlock(t, i, 200))
				if err := l.Append(t.Context(), blocks[i:]); err != nil {
					t.Fatal(err)
				}
			}
			waitFinalized(t, l, 2)
			l.Close()

			// Fill a table from the changed packs, which the next Open takes.
			blocks = change(t, dir, blocks)
			for _, adopted := range [2]bool{false, true} {
				l = tableLog(t, dir)
				if stats := l.GetOpenStats(); stats.Adopted != adopted || (stats.Filled == nil) != adopted || stats.Entries != len(blocks) {
					t.Fatalf("opened as %+v, want adopted %v with %d values", stats, adopted, len(blocks))
				}
				requireBlocks(t, l, blocks)
				l.Close()
			}
		})
	}
}

// TestTableFileStoredAgain removes a value from a finalized pack, stores it
// again in the open one, and closes the Log. The next Log takes the table and
// finds the value in the pack it recovers.
func TestTableFileStoredAgain(t *testing.T) {
	// Finalize a pack of 16 that holds the value, with one more to end it.
	dir := t.TempDir()
	l := tableLog(t, dir)
	var blocks []Block
	for i := range 16 + 1 {
		blocks = append(blocks, testBlock(t, i, 200))
		if err := l.Append(t.Context(), blocks[i:]); err != nil {
			t.Fatal(err)
		}
	}
	waitFinalized(t, l, 1)

	// Remove it and store it again.
	l.Remove(blocks[0].Key)
	if err := l.Append(t.Context(), blocks[:1]); err != nil {
		t.Fatal(err)
	}
	if !l.HasDurable(blocks[0].Key) {
		t.Fatal("the value stored again is not durable")
	}
	l.Close()
	if err := l.TableError(); err != nil {
		t.Fatal(err)
	}

	// Take the table and find every value.
	l = tableLog(t, dir)
	defer l.Close()
	if stats := l.GetOpenStats(); !stats.Adopted || stats.Entries != len(blocks) {
		t.Fatalf("opened as %+v, want an adopted table of %d values", stats, len(blocks))
	}
	requireBlocks(t, l, blocks)
}

// TestTableFileUnavailable opens a Log whose table file cannot exist. The table
// then stays on the heap, and the Log works.
func TestTableFileUnavailable(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tables"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"", tableFill} {
		t.Setenv(TableEnv, kind)
		l := tableLog(t, dir)
		if stats := l.GetOpenStats(); stats.Adopted || stats.Filled == nil {
			t.Fatalf("opened as %+v, want a reason for the filled table", stats)
		}
		blocks := []Block{testBlock(t, 1, 200)}
		if err := l.Append(t.Context(), blocks); err != nil {
			t.Fatal(err)
		}
		requireBlocks(t, l, blocks)
		l.Close()
		if err := l.TableError(); (err == nil) != (kind == tableFill) {
			t.Fatalf("with the switch at %q, Close reported %v", kind, err)
		}
	}
}

// TestTableFileFailedPack closes a Log in which a write failed. It leaves no
// table, so the next one reads every index and finds what the packs hold.
func TestTableFileFailedPack(t *testing.T) {
	// Fail a write beside an acknowledged value, and write on.
	dir := t.TempDir()
	l := tableLog(t, dir)
	blocks := []Block{testBlock(t, 1, 200), testBlock(t, 3, 200)}
	if err := l.Append(t.Context(), blocks[:1]); err != nil {
		t.Fatal(err)
	}
	if err := FailAppendWrite(t, l, []Block{testBlock(t, 2, 200)}); err == nil {
		t.Fatal("the write did not fail")
	}
	if err := l.Append(t.Context(), blocks[1:]); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if l.TableError() == nil {
		t.Fatal("Close left a table after a failure")
	}

	// Fill a table, which the Log after that adopts again.
	for _, adopted := range [2]bool{false, true} {
		l = tableLog(t, dir)
		if stats := l.GetOpenStats(); stats.Adopted != adopted {
			t.Fatalf("opened as %+v, want adopted %v", stats, adopted)
		}
		requireBlocks(t, l, blocks)
		l.Close()
	}
}

// TestTakeSlots gives recovered packs the slots that adopted ones left, and a
// later pack the higher of two, since its location of a value then stays.
func TestTakeSlots(t *testing.T) {
	names := []packName{{seq: 1, ext: packExt}, {seq: 2, ext: openExt}, {seq: 3, ext: openExt}, {seq: 4, ext: openExt}}
	l := &Log{}
	l.takeSlots(names, []*pack{{slot: 2}, nil, nil, nil})
	for i, want := range []uint32{2, 0, 1, 3} {
		if names[i].slot != want {
			t.Fatalf("pack %d has slot %d, want %d", names[i].seq, names[i].slot, want)
		}
	}
	if len(l.packSlots) != 4 || len(l.freeSlots) != 0 {
		t.Fatalf("%d slots with %d free", len(l.packSlots), len(l.freeSlots))
	}
}

// killChildEnv names the directory in which TestTableFileKill's process works.
const killChildEnv = "PACKAHEAD_KILL_DIR"

// TestTableFileKill kills a process at random moments while it writes, evicts,
// closes and opens a Log. Every later process finds each value that an earlier
// one acknowledged and did not start to evict.
func TestTableFileKill(t *testing.T) {
	if dir := os.Getenv(killChildEnv); dir != "" {
		runKillChild(t, dir)
		return
	}

	// Let each process open one to three Logs, whatever a cycle takes on this
	// disk.
	dir := t.TempDir()
	rng := rand.New(rand.NewPCG(3, 4)) // #nosec G404 -- a repeatable test.
	var opened, adopted int
	for round := range 20 {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTableFileKill$", "-test.v") // #nosec G204 -- this test's own binary.
		cmd.Env = append(os.Environ(), killChildEnv+"="+dir)
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}

		// Kill it at a random moment of the cycle after the last of them.
		left, last := 1+rng.IntN(3), time.Now()
		var failed []string
		lines := bufio.NewScanner(out)
		for lines.Scan() {
			switch line := lines.Text(); {
			case strings.HasPrefix(line, "opened"):
				opened++
				if line == "opened adopted" {
					adopted++
				}
				if left--; left == 0 {
					time.AfterFunc(rand.N(time.Since(last)), func() { _ = cmd.Process.Kill() })
				}
				last = time.Now()
			case strings.Contains(line, "FAIL") || len(failed) != 0 || strings.Contains(line, "_test.go"):
				failed = append(failed, line)
			}
		}
		_ = cmd.Wait()
		if len(failed) != 0 {
			t.Fatalf("round %d: %s", round, strings.Join(failed, "\n"))
		}
	}

	// Require that the rounds took both ways into a Log.
	t.Logf("%d opens, %d of them adopted a table", opened, adopted)
	if adopted == 0 || adopted == opened {
		t.Fatal("the kills never left both a closed and an unclosed table")
	}
}

// runKillChild opens, checks, changes and closes the Log in dir until it is
// killed. The file "acks" in dir lists each value acknowledged and, before the
// eviction that takes them, each value evicted.
func runKillChild(t *testing.T, dir string) {
	// Read what the earlier processes acknowledged and evicted.
	acks, err := os.OpenFile(filepath.Join(dir, "acks"), os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer acks.Close()
	live := make(map[int]bool)
	next := 0
	for lines := bufio.NewScanner(acks); lines.Scan(); {
		var kind string
		var i int
		if _, err := fmt.Sscanf(lines.Text(), "%s %d", &kind, &i); err != nil {
			t.Fatal(err)
		}
		live[i] = kind == "ack"
		next = max(next, i+1)
	}
	next += 100 // Skip the values in flight when the last one was killed.

	rng := rand.New(rand.NewPCG(uint64(next), 5)) //nolint:gosec // #nosec G404 -- a repeatable test.
	for {
		// Find every value that is live, and no wrong one.
		l := tableLog(t, dir)
		for i, want := range live {
			b := testBlock(t, i, 200)
			value, ok, err := l.Get(b.Key)
			if err != nil || (want && !ok) || (ok && !bytes.Equal(value, b.Value)) {
				t.Fatalf("value %d: live %v, held %v, %v; opened as %+v", i, want, ok, err, l.GetOpenStats())
			}
		}
		if l.GetOpenStats().Adopted {
			fmt.Println("opened adopted")
		} else {
			fmt.Println("opened filled")
		}

		// Write from several goroutines and evict the oldest packs.
		var wg sync.WaitGroup
		var mtx sync.Mutex
		for range 3 {
			wg.Go(func() {
				for range 10 + next%40 {
					mtx.Lock()
					i := next
					next++
					mtx.Unlock()
					if err := l.Append(context.Background(), []Block{testBlock(t, i, 200)}); err != nil {
						t.Error(err)
						return
					}
					mtx.Lock()
					fmt.Fprintf(acks, "ack %d\n", i)
					live[i] = true
					mtx.Unlock()
				}
			})
		}
		if packs, _ := l.GetPacks(); len(packs) > 8 {
			for _, info := range packs[:1+rng.IntN(3)] {
				evictLogged(t, l, info, acks, &mtx, live)
			}
		}
		wg.Wait()
		l.Close()
	}
}

// evictLogged lists the values of the pack as evicted, then evicts it.
func evictLogged(t *testing.T, l *Log, info PackInfo, acks *os.File, mtx *sync.Mutex, live map[int]bool) {
	// Find the values the pack may hold.
	mtx.Lock()
	for i, want := range live {
		b := testBlock(t, i, 200)
		if !want {
			continue
		}
		l.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if loc, ok := l.table.Get(tailOf(b.Key)); ok && l.packOf(loc).seq == info.Seq {
				fmt.Fprintf(acks, "evict %d\n", i)
				live[i] = false
			}
		})
	}
	mtx.Unlock()
	if err := l.Evict(context.Background(), info.Seq); err != nil {
		t.Error(err)
	}
}
