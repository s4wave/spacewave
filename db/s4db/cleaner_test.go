//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// TestCleaner fills a file with large values, deletes many and rewrites some,
// then waits for the cleaner to bring the slack under its bound and the file
// end down, with every value intact and the flows unchanged by moves.
func TestCleaner(t *testing.T) {
	// Fill with 2,000 values of 2 to 30 KiB.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "clean.s4wave")
	opts := Options{CacheBytes: 8 << 20, memtable: 256 << 10}
	db := openTest(t, path, opts)
	r := rand.New(rand.NewPCG(7, 8))
	m := make(model)
	for i := range 2000 {
		if i%50 == 0 {
			tx, err := db.NewTransaction(ctx, true)
			if err != nil {
				t.Fatal(err)
			}
			for j := i; j < i+50; j++ {
				k := fmt.Sprintf("v/%05d", j)
				v := randomBytes(r, 2048+r.IntN(28<<10))
				m[k] = v
				if err := tx.Set(ctx, []byte(k), v); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	before, _ := db.Stats(ctx)

	// Delete 40% in random order and rewrite a fifth.
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	for i, k := range keys[:len(keys)*3/5] {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if i < len(keys)*2/5 {
			delete(m, k)
			err = tx.Delete(ctx, []byte(k))
		} else {
			v := randomBytes(r, 2048+r.IntN(8<<10))
			m[k] = v
			err = tx.Set(ctx, []byte(k), v)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	flowsBefore, _ := db.Stats(ctx)

	// Wait for the cleaner to bring the slack within an eighth of live and
	// the file end below its length before the deletes. The chunks a move
	// frees stay pending until a quiet spell's mark, so the end falls after
	// the slack does.
	deadline := time.Now().Add(60 * time.Second)
	var s Stats
	for {
		var err error
		if s, err = db.Stats(ctx); err != nil {
			t.Fatal(err)
		}
		if s.DeadBytes+s.FreeBytes <= s.LiveBytes/cleanSlackDiv+chunkSize && s.FileBytes < before.FileBytes {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slack stayed at dead %d free %d pending %d for live %d (file %d, before %d)", s.DeadBytes, s.FreeBytes, s.PendingBytes, s.LiveBytes, s.FileBytes, before.FileBytes)
		}
		time.Sleep(10 * time.Millisecond)
	}
	m.check(t, db)
	if s.Families[0] != flowsBefore.Families[0] {
		t.Fatalf("moves changed the flows: %+v, before %+v", s.Families[0], flowsBefore.Families[0])
	}

	// Reopen and check again: replay restores the open chunks the cleaner
	// left, each a value chunk. The replay is read on a read-only handle,
	// whose scheduler does not run: a writer's cleaner may move values, and
	// open a new cold chunk, before the test reads its state.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	closed := db.cur.Load().m
	ro := opts
	ro.ReadOnly = true
	rdb := openTest(t, path, ro)
	opened := rdb.cur.Load().m
	if opened.hot != closed.hot || opened.cold != closed.cold {
		t.Fatalf("replay opened hot %d cold %d, closed with hot %d cold %d", opened.hot, opened.cold, closed.hot, closed.cold)
	}
	for _, c := range []uint64{opened.hot, opened.cold} {
		if c != 0 && opened.table.get(c).kind != chunkValue {
			t.Fatalf("open chunk %d is %v, not a value chunk", c, opened.table.get(c).kind)
		}
	}
	if err := rdb.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	m.check(t, db)
}

// moveValue returns the value of key i in TestCleanerOwnsMoves: past
// inlineMax, so it lives in a value chunk, and following from i.
func moveValue(i int) []byte {
	b := make([]byte, inlineMax+88+i%300)
	for j := range b {
		b[j] = byte(i*13 + j)
	}
	return b
}

// checkMoves reads every live key of TestCleanerOwnsMoves, each fourth of n,
// by Get and by a scan, and fails on a missing, extra or wrong value.
func checkMoves(t *testing.T, db *DB, n int) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for i := 0; i < n; i += 4 {
		v, ok, err := tx.Get(ctx, fmt.Appendf(nil, "m/%06d", i))
		if err != nil || !ok || !bytes.Equal(v, moveValue(i)) {
			t.Fatalf("key %d: found %v err %v, value intact %v", i, ok, err, bytes.Equal(v, moveValue(i)))
		}
	}
	seen := 0
	err = tx.ScanPrefix(ctx, []byte("m/"), func(k, v []byte) error {
		var i int
		if _, err := fmt.Sscanf(string(k), "m/%06d", &i); err != nil || i%4 != 0 || !bytes.Equal(v, moveValue(i)) {
			return fmt.Errorf("scan found key %q with a wrong value", k)
		}
		seen++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != (n+3)/4 {
		t.Fatalf("scan saw %d keys, want %d", seen, (n+3)/4)
	}
}

// TestCleanerVictimAge checks that cost-benefit weighs a chunk's age by the
// records since a commit last wrote it: a half live chunk written long ago is
// a better victim than an emptier one written just now, which a policy blind
// to age would take.
func TestCleanerVictimAge(t *testing.T) {
	// Value chunks with their live fraction and the commit that wrote them,
	// then a run at the top, so no top step is due.
	m := newManifest()
	chunks := []struct {
		live float64
		seq  uint64
	}{{0.3, 990}, {0.5, 10}, {0.9, 500}, {0.9, 500}}
	for i, ch := range chunks {
		c := uint64(firstChunk + i) // #nosec G115 -- a small index.
		m.table.set(c, chunkEntry{kind: chunkValue, live: uint32(ch.live * chunkSize), used: chunkSize, seq: ch.seq})
	}
	top := uint64(firstChunk + len(chunks)) // #nosec G115 -- a small index.
	m.table.set(top, chunkEntry{kind: chunkRun, owner: 1})

	// At record 1,000 the old chunk wins.
	c := &cleaner{}
	if got, ok := c.victim(m, 1000); !ok || got != firstChunk+1 {
		t.Fatalf("victim at seq 1000 = %d, %v; want the old chunk %d", got, ok, firstChunk+1)
	}
}

// TestCleanerPassesBlocked checks that the cleaner chooses no chunk of a long
// value that has no free run below it, at the top of the file or by dead bytes,
// and that it takes the chunk once a run appears or the value is deleted. A
// blocked chunk it still chose would keep the scheduler's loop busy for good.
func TestCleanerPassesBlocked(t *testing.T) {
	// A two chunk value at the top, above chunks that are free by turns.
	const first = uint64(firstChunk + 8)
	table := func(live uint32) *manifest {
		m := newManifest()
		for c := uint64(firstChunk); c < first; c += 2 {
			m.table.set(c, chunkEntry{kind: chunkValue, live: chunkSize, used: chunkSize, seq: 1})
		}
		for c := first; c < first+2; c++ {
			m.table.set(c, chunkEntry{kind: chunkValue, live: live, used: chunkSize, seq: 7})
		}
		return m
	}
	c := &cleaner{}
	for ch := first; ch < first+2; ch++ {
		c.blockLong(ch, longBlock{seq: 7, first: first, chunks: 2})
	}

	// It is no victim at the top, even when dead bytes make a step due.
	for _, live := range []uint32{chunkSize, 4096} {
		m := table(live)
		if live != chunkSize && !m.deadDue() {
			t.Fatal("dead bytes are not over their bound")
		}
		if got, ok := c.victim(m, 100); ok {
			t.Fatalf("victim %d chosen with %d live bytes and no run to hold it", got, live)
		}
	}

	// A free run below it makes it one.
	m := table(chunkSize)
	m.table.set(firstChunk+2, chunkEntry{kind: chunkFree})
	if got, ok := c.victim(m, 100); !ok || got != first+1 {
		t.Fatalf("victim with a free run = %d, %v; want %d", got, ok, first+1)
	}

	// So does its deletion, for a blocked chunk and for a stuck one.
	if got, ok := c.victim(table(0), 100); !ok || got != first+1 {
		t.Fatalf("victim after deletion = %d, %v; want %d", got, ok, first+1)
	}
	c = &cleaner{}
	c.remember(first+1, 7)
	if got, ok := c.victim(table(0), 100); !ok || got != first+1 {
		t.Fatalf("stuck victim after deletion = %d, %v; want %d", got, ok, first+1)
	}
}

// TestCleanerDueIgnoresFree checks that free chunks alone do not make a
// cost-benefit step due: moving a victim turns its dead bytes into a free
// chunk, so free chunks over the bound would keep the cleaner moving live
// values it cannot reclaim anything from.
func TestCleanerDueIgnoresFree(t *testing.T) {
	// Full value chunks with a few dead bytes, free chunks past the slack
	// bound above them, and a run at the top, so no top step is due.
	m := newManifest()
	for c := uint64(firstChunk); c < firstChunk+8; c++ {
		m.table.set(c, chunkEntry{kind: chunkValue, live: chunkSize, used: chunkSize, seq: c})
	}
	m.table.set(firstChunk, chunkEntry{kind: chunkValue, live: chunkSize - 4096, used: chunkSize, seq: 1})
	m.table.set(firstChunk+12, chunkEntry{kind: chunkRun, owner: 1})

	// Nothing is due, and no victim is chosen.
	c := &cleaner{}
	if _, ok := c.due(m); ok {
		t.Fatal("cleaner due on free chunks alone")
	}
	if got, ok := c.victim(m, 100); ok {
		t.Fatalf("victim %d chosen on free chunks alone", got)
	}
}

// TestCleanerOwnsMoves fills about 48 value chunks with small out-of-line
// values, deletes three in four, and lets the cleaner move the rest with no
// flush between, so every moved key stays in the memtable. It fails if a moved
// key or value refers into the chunk the cleaner read: the cleaner reads each
// victim into the same buffer, so such a key is overwritten by the next victim
// and its value is lost, and a fresh buffer per victim instead keeps one chunk
// alive for each victim moved, which the heap bound catches.
func TestCleanerOwnsMoves(t *testing.T) {
	// Clean until less than a chunk is dead, so the cleaner stays busy and
	// no quiet spell lets a tail relocation flush the moves.
	prevDiv := cleanSlackDiv
	cleanSlackDiv = 1 << 40
	t.Cleanup(func() { cleanSlackDiv = prevDiv })

	// Fill with keys whose entries pack about 1,500 to a chunk, under a
	// memtable budget no flush reaches.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "moves.s4wave")
	opts := Options{CacheBytes: 8 << 20}
	db := openTest(t, path, opts)
	const n = 72000
	for i := 0; i < n; i += 1000 {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for j := i; j < i+1000; j++ {
			if err := tx.Set(ctx, fmt.Appendf(nil, "m/%06d", j), moveValue(j)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var ms runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms)
	filled := ms.HeapInuse

	// Delete three keys in four, leaving every chunk a victim.
	for i := 0; i < n; i += 1000 {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for j := i; j < i+1000; j++ {
			if j%4 != 0 {
				if err := tx.Delete(ctx, fmt.Appendf(nil, "m/%06d", j)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Wait for the cleaner to move the live values out of the victims: the
	// dead bytes fall under a chunk. The log chunks the commits appended sit
	// above the freed chunks, so the free slack stays.
	// Partway, once a few chunks moved, read the moved values back, so a
	// move that kept a slice of the reused read buffer fails here, naming
	// the key, instead of stalling the cleaner until the deadline.
	deadline := time.Now().Add(60 * time.Second)
	firstDead, checked := int64(-1), false
	for {
		s, err := db.Stats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if firstDead < 0 {
			firstDead = s.DeadBytes
		}
		if !checked && s.DeadBytes+4*chunkSize < firstDead {
			checkMoves(t, db, n)
			checked = true
		}
		if s.DeadBytes < chunkSize {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("dead bytes stayed at %d for live %d", s.DeadBytes, s.LiveBytes)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if runs := len(db.cur.Load().m.runs); runs != 0 {
		t.Fatalf("a flush wrote %d runs; the memtable must keep the moves", runs)
	}

	// The moved values read back, and the heap grew by the memtable's moved
	// and deleted entries and one chunk buffer, not by a chunk per victim.
	checkMoves(t, db, n)
	runtime.GC()
	runtime.ReadMemStats(&ms)
	grew := int64(ms.HeapInuse) - int64(filled) // #nosec G115 -- heap sizes fit.
	t.Logf("heap in use: %d MiB filled, %d MiB after the moves", filled>>20, ms.HeapInuse>>20)
	if grew > 16<<20 {
		t.Fatalf("heap grew %d MiB across the moves", grew>>20)
	}

	// Replay reads the same values.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	checkMoves(t, db, n)
}

// raceKeys is the number of keys each race writer churns.
const raceKeys = 300

// raceValue returns the self-checking value of key i at version: its length
// and bytes follow from the key, and its first four bytes record the version.
func raceValue(i, version int) []byte {
	b := make([]byte, 3000+(i*7919)%5000)
	binary.LittleEndian.PutUint32(b, uint32(version)) // #nosec G115 -- a small test version.
	for j := 4; j < len(b); j++ {
		b[j] = byte(i*31 + version*17 + j)
	}
	return b
}

// raceCheck verifies a value against its key and embedded version.
func raceCheck(k, v []byte) error {
	// The key identifies the entry and the value records its version.
	var who string
	var i int
	if _, err := fmt.Sscanf(string(k), "%1s/%04d", &who, &i); err != nil {
		return err
	}
	if len(v) < 4 || len(v) != 3000+(i*7919)%5000 {
		return fmt.Errorf("key %s: value length %d", k, len(v))
	}
	version := int(binary.LittleEndian.Uint32(v))
	if !bytes.Equal(v, raceValue(i, version)) {
		return fmt.Errorf("key %s: value does not match version %d", k, version)
	}
	return nil
}

// churn rewrites and deletes keys under prefix who with rising versions,
// from seed, until stop closes.
func churn(ctx context.Context, db *DB, who string, seed uint64, stop <-chan time.Time) error {
	r := rand.New(rand.NewPCG(seed, 1))
	for version := 1; ; version++ {
		select {
		case <-stop:
			return nil
		default:
		}
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			return err
		}
		i := r.IntN(raceKeys)
		k := fmt.Appendf(nil, "%s/%04d", who, i)
		if r.IntN(5) == 0 {
			err = tx.Delete(ctx, k)
		} else {
			err = tx.Set(ctx, k, raceValue(i, version))
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			return err
		}
	}
}

// TestCleanerRace runs flushes, merges and the cleaner over a churning file
// under two writers in this process and one in a child process, each
// rewriting keys with self-checking values, and readers holding snapshots
// across many commits, and checks that every value read matches its key and
// version. It is the adversarial test for losing, exposing or inventing a
// value through a background job.
func TestCleanerRace(t *testing.T) {
	// Seed the file with large values.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "race.s4wave")
	opts := Options{CacheBytes: 8 << 20, memtable: 128 << 10}
	db := openTest(t, path, opts)
	defer db.Close()
	for i := range raceKeys {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, who := range []string{"a", "b", "c"} {
			if err := tx.Set(ctx, fmt.Appendf(nil, "%s/%04d", who, i), raceValue(i, 0)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Start a read-only process that checks values while this process churns.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), churnEnv+"="+path)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Writers churn their keys. Readers check every key set they see.
	stop := make(chan time.Time)
	errs := make(chan error, 8)
	for w, who := range []string{"a", "b", "c"} {
		go func() { errs <- churn(ctx, db, who, uint64(w), stop) }() // #nosec G115 -- a small index.
	}
	for range 4 {
		go func() {
			for {
				select {
				case <-stop:
					errs <- nil
					return
				default:
				}
				tx, err := db.NewTransaction(ctx, false)
				if err != nil {
					errs <- err
					return
				}
				for _, who := range []string{"a", "b", "c"} {
					if err == nil {
						err = tx.ScanPrefix(ctx, []byte(who+"/"), raceCheck)
					}
				}
				time.Sleep(2 * time.Millisecond)
				tx.Discard()
				if err != nil {
					errs <- err
					return
				}
			}
		}()
	}

	// Run for a while, then stop everyone and check the final contents.
	time.Sleep(4 * time.Second)
	close(stop)
	for range 7 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child: %v: %s", err, out.String())
	}
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	for _, who := range []string{"a", "b", "c"} {
		if err := tx.ScanPrefix(ctx, []byte(who+"/"), raceCheck); err != nil {
			t.Fatal(err)
		}
	}
}

// randomBytes returns n random bytes from r.
func randomBytes(r *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(r.Uint32())
	}
	return b
}
