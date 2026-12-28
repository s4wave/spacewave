//go:build !js

package store_kvtx_sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	"github.com/s4wave/spacewave/db/store/kvtx/sqlite/common"
	store_test "github.com/s4wave/spacewave/db/store/test"
)

func newTempDBPath(t *testing.T, pattern string) string {
	// Create a temporary SQLite file and remove its database sidecars afterward.
	t.Helper()

	// Create a temporary file to use as the SQLite database path.
	file, err := os.CreateTemp("", pattern)
	if err != nil {
		t.Fatal(err.Error())
	}
	name := file.Name()
	if err := file.Close(); err != nil {
		t.Fatal(err.Error())
	}
	t.Cleanup(func() {
		_ = os.Remove(name)
		_ = os.Remove(name + "-wal")
		_ = os.Remove(name + "-shm")
	})
	return name
}

// TestSQLite tests all tests on top of SQLite.
func TestSQLite(t *testing.T) {
	// Set up the context for the SQLite store integration test.
	ctx := context.Background()

	// Construct the key codec used by the kvtx wrapper.
	kvkey, err := store_kvkey.NewKVKey(store_kvkey.DefaultConfig())
	if err != nil {
		t.Fatal(err.Error())
	}

	// Allocate a temporary on-disk database path for this test.
	tp := newTempDBPath(t, "hydra-test-sqlite-*.sqlite")

	// Open the SQLite store and arrange to close its database handle.
	db, err := Open(ctx, tp, "test_table")
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Test basic functionality first
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Discard()

	// Test basic operations
	if err := tx.Set(ctx, []byte("test"), []byte("value")); err != nil {
		t.Fatal(err.Error())
	}

	// Read the value just written through the SQLite transaction.
	val, found, err := tx.Get(ctx, []byte("test"))
	if err != nil {
		t.Fatal(err.Error())
	}
	if !found {
		t.Fatal("Expected to find test key")
	}
	if string(val) != "value" {
		t.Fatalf("Expected 'value', got '%s'", string(val))
	}

	// Find the written key among absent ones, past one batch query's keys.
	batch := make([][]byte, 2000)
	for i := range batch {
		batch[i] = []byte("absent-" + strconv.Itoa(i))
	}
	batch[1500] = []byte("test")
	present, err := kvtx.ExistsBatch(ctx, tx, batch)
	if err != nil {
		t.Fatal(err.Error())
	}
	for i, ok := range present {
		if ok != (i == 1500) {
			t.Fatalf("ExistsBatch found key %d = %v", i, ok)
		}
	}

	// Commit the basic key-value operation to the SQLite store.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Now test with kvtx wrapper

	// Exercise the generic kvtx adapter against the SQLite store.
	ktx := store_kvtx.NewKVTx(kvkey, db, nil).(*store_kvtx.KVTx)
	if err := store_test.TestAll(ctx, ktx); err != nil {
		t.Fatal(err.Error())
	}
}

// TestSQLiteWithMode tests SQLite with file mode specification.
func TestSQLiteWithMode(t *testing.T) {
	// Set up the context for the SQLite file-mode test.
	ctx := context.Background()

	// Allocate a temporary database path for the mode-specific store.
	tp := newTempDBPath(t, "hydra-test-sqlite-mode-*.sqlite")

	// Open the store with the requested file permissions.
	db, err := OpenWithMode(ctx, tp, 0o644, "test_table_mode")
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Test that the database can be created and used.
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Discard()

	// Write a key through the mode-configured SQLite transaction.
	if err := tx.Set(ctx, []byte("mode_test"), []byte("works")); err != nil {
		t.Fatal(err.Error())
	}

	// Commit the mode-specific write to SQLite.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
}

// TestSQLiteIterator tests specific iterator functionality.
func TestSQLiteIterator(t *testing.T) {
	// Set up the context for the SQLite iterator test.
	ctx := context.Background()

	// Allocate a temporary database path for prefix iteration.
	tp := newTempDBPath(t, "hydra-test-sqlite-iter-*.sqlite")

	// Open the SQLite store used by the iterator test.
	db, err := Open(ctx, tp, "test_iter")
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Create transaction and add test data

	// Begin a write transaction for the iterator fixture records.
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Discard()

	// Add test data with known prefix

	// Define records with matching and nonmatching key prefixes.
	testData := map[string]string{
		"prefix:key1": "value1",
		"prefix:key2": "value2",
		"prefix:key3": "value3",
		"other:key1":  "other1",
	}

	// Write every fixture record to the SQLite transaction.
	for k, v := range testData {
		if err := tx.Set(ctx, []byte(k), []byte(v)); err != nil {
			t.Fatal(err.Error())
		}
	}

	// Commit the fixture records before opening the read transaction.
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}

	// Test prefix iteration

	// Open a read transaction for prefix iteration.
	tx, err = db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	defer tx.Discard()

	// Create an iterator for keys under the requested prefix.
	iter := tx.Iterate(ctx, []byte("prefix:"), true, false)
	defer iter.Close()

	// Count and record every key returned by the prefix iterator.
	count := 0
	for iter.Next() {
		key := iter.Key()
		value, err := iter.Value()
		if err != nil {
			t.Fatal(err.Error())
		}
		t.Logf("Found key: %s, value: %s", string(key), string(value))
		count++
	}

	// Require the iterator to return exactly the three matching keys.
	if count != 3 {
		t.Fatalf("Expected 3 keys with prefix, got %d", count)
	}

	// Check whether iteration ended with a storage error.
	if err := iter.Err(); err != nil {
		t.Fatal(err.Error())
	}
}

// TestSQLitePragmas verifies that tunable pragmas supplied via OpenWithPragmas
// are applied to the underlying database connection.
func TestSQLitePragmas(t *testing.T) {
	// Set up the context for checking SQLite pragmas.
	ctx := context.Background()

	// Allocate the database path for the pragma configuration test.
	tp := newTempDBPath(t, "hydra-test-sqlite-pragmas-*.sqlite")

	// Apply a configured cache size when opening the SQLite database.
	const wantCacheSize int32 = -8000
	db, err := OpenWithPragmas(ctx, tp, "test_pragmas", Pragmas{CacheSize: wantCacheSize})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Read the cache-size pragma on two connections held at once, so each is
	// its own connection of the pool.
	for range 2 {
		conn, err := db.GetDB().Conn(ctx)
		if err != nil {
			t.Fatal(err.Error())
		}
		defer conn.Close()
		var got int32
		if err := conn.QueryRowContext(ctx, "PRAGMA cache_size").Scan(&got); err != nil {
			t.Fatal(err.Error())
		}
		if got != wantCacheSize {
			t.Fatalf("expected cache_size=%d, got %d", wantCacheSize, got)
		}
	}
}

// TestSQLiteAutoVacuum checks that a fresh file is made with incremental
// auto_vacuum, so a delete's pages can go back to the disk, and that a file
// made without it opens and keeps its mode.
func TestSQLiteAutoVacuum(t *testing.T) {
	ctx := context.Background()
	autoVacuum := func(db Store) int {
		var got int
		if err := db.GetDB().QueryRowContext(ctx, "PRAGMA auto_vacuum").Scan(&got); err != nil {
			t.Fatal(err.Error())
		}
		return got
	}

	// A fresh file: incremental (2), and incremental_vacuum frees the pages
	// of deleted values.
	tp := newTempDBPath(t, "hydra-test-sqlite-autovacuum-*.sqlite")
	db, err := Open(ctx, tp, "kv")
	if err != nil {
		t.Fatal(err.Error())
	}
	if got := autoVacuum(db); got != 2 {
		t.Fatalf("fresh file auto_vacuum = %d, want 2", got)
	}
	value := make([]byte, 64<<10)
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	for i := range 64 {
		if err := tx.Set(ctx, []byte("k"+strconv.Itoa(i)), value); err != nil {
			t.Fatal(err.Error())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
	tx, err = db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	for i := range 64 {
		if err := tx.Delete(ctx, []byte("k"+strconv.Itoa(i))); err != nil {
			t.Fatal(err.Error())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
	pages := func(pragma string) int {
		var n int
		if err := db.GetDB().QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&n); err != nil {
			t.Fatal(err.Error())
		}
		return n
	}
	free := pages("freelist_count")
	if free < 1000 {
		t.Fatalf("freelist after deletes = %d pages, want the values' pages", free)
	}
	before := pages("page_count")
	// SQLite frees one page per row of the pragma's result, so read them all.
	rows, err := db.GetDB().QueryContext(ctx, "PRAGMA incremental_vacuum")
	if err != nil {
		t.Fatal(err.Error())
	}
	for rows.Next() {
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err.Error())
	}
	if after := pages("page_count"); after > before-free+1 || pages("freelist_count") != 0 {
		t.Fatalf("incremental_vacuum left %d of %d pages, freelist %d", after, before, pages("freelist_count"))
	}
	if err := db.Close(); err != nil {
		t.Fatal(err.Error())
	}

	// A file made with auto_vacuum none keeps its mode.
	tp = newTempDBPath(t, "hydra-test-sqlite-autovacuum-none-*.sqlite")
	db, err = Open(ctx, tp, "kv")
	if err != nil {
		t.Fatal(err.Error())
	}
	if _, err := db.GetDB().ExecContext(ctx, "PRAGMA auto_vacuum=NONE"); err != nil {
		t.Fatal(err.Error())
	}
	if _, err := db.GetDB().ExecContext(ctx, "VACUUM"); err != nil {
		t.Fatal(err.Error())
	}
	db.Close()
	db, err = Open(ctx, tp, "kv")
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()
	if got := autoVacuum(db); got != 0 {
		t.Fatalf("existing file auto_vacuum = %d, want 0 kept", got)
	}
}

// TestSQLiteReclaimFreePages checks that ReclaimFreePages returns at most the
// pages asked per call, returns every free page over repeated calls while the
// kept values read back unchanged, and returns none from a file made without
// incremental auto_vacuum.
func TestSQLiteReclaimFreePages(t *testing.T) {
	ctx := context.Background()
	fill := func(db Store, n int, value []byte) {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err.Error())
		}
		for i := range n {
			if err := tx.Set(ctx, []byte("k"+strconv.Itoa(i)), value); err != nil {
				t.Fatal(err.Error())
			}
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err.Error())
		}
	}
	pageCount := func(db Store) int64 {
		var n int64
		if err := db.GetDB().QueryRowContext(ctx, "PRAGMA page_count").Scan(&n); err != nil {
			t.Fatal(err.Error())
		}
		return n
	}

	// Write values, keep every eighth, and delete the rest.
	tp := newTempDBPath(t, "hydra-test-sqlite-reclaim-*.sqlite")
	db, err := Open(ctx, tp, "kv")
	if err != nil {
		t.Fatal(err.Error())
	}
	value := bytes.Repeat([]byte{7}, 16<<10)
	fill(db, 128, value)
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	for i := range 128 {
		if i%8 != 0 {
			if err := tx.Delete(ctx, []byte("k"+strconv.Itoa(i))); err != nil {
				t.Fatal(err.Error())
			}
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
	before := pageCount(db)

	// Return the free pages 50 at a time until a call returns none.
	var total, free int64
	for {
		n, f, _, err := db.ReclaimFreePages(ctx, 50)
		if err != nil {
			t.Fatal(err.Error())
		}
		if n < 0 || n > 50 || (total == 0 && n != 50) {
			t.Fatalf("reclaim returned %d pages after %d, want 50 first and at most 50 after", n, total)
		}
		total, free = total+n, f
		if n == 0 {
			break
		}
	}
	if free != 0 || total < 400 {
		t.Fatalf("reclaim returned %d pages, %d stay free", total, free)
	}
	if after := pageCount(db); after != before-total {
		t.Fatalf("page count %d after returning %d of %d", after, total, before)
	}

	// The kept values read back.
	rtx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err.Error())
	}
	for i := 0; i < 128; i += 8 {
		got, ok, err := rtx.Get(ctx, []byte("k"+strconv.Itoa(i)))
		if err != nil || !ok || !bytes.Equal(got, value) {
			t.Fatalf("kept k%d: found %v, err %v", i, ok, err)
		}
	}
	rtx.Discard()
	if err := db.Close(); err != nil {
		t.Fatal(err.Error())
	}

	// A file made with auto_vacuum none returns no page and keeps its free
	// pages.
	tp = newTempDBPath(t, "hydra-test-sqlite-reclaim-none-*.sqlite")
	db, err = Open(ctx, tp, "kv")
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()
	for _, q := range []string{"PRAGMA auto_vacuum=NONE", "VACUUM"} {
		if _, err := db.GetDB().ExecContext(ctx, q); err != nil {
			t.Fatal(err.Error())
		}
	}
	fill(db, 32, value)
	tx, err = db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err.Error())
	}
	for i := range 32 {
		if err := tx.Delete(ctx, []byte("k"+strconv.Itoa(i))); err != nil {
			t.Fatal(err.Error())
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err.Error())
	}
	n, f, _, err := db.ReclaimFreePages(ctx, 50)
	if err != nil || n != 0 || f == 0 {
		t.Fatalf("none file: returned %d, free %d, err %v", n, f, err)
	}
}

// TestSQLiteWriterContract walks the commit contract the kvtx Volume relies
// on: ordered commits wait for a flush, full commits are durable, the deadline
// flushes a pending commit, writers queue in arrival order, a read transaction
// keeps one snapshot, and the background checkpoint moves the WAL into the
// database file.
func TestSQLiteWriterContract(t *testing.T) {
	// Open a store and its contract views.
	ctx := t.Context()
	tp := newTempDBPath(t, "hydra-test-sqlite-contract-*.sqlite")
	db, err := Open(ctx, tp, "test_contract")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ordered := db.(kvtx.OrderedCommitStore)
	queue := db.(kvtx.WriterQueueStore)
	if !db.(kvtx.AtomicCommitStore).SupportsAtomicCommit() {
		t.Fatal("local store does not support atomic commit")
	}

	// Probe durability with a done context, which WaitDurable answers at once
	// when nothing is pending.
	done, cancel := context.WithCancel(ctx)
	cancel()
	durable := func() bool {
		return ordered.WaitDurable(done) == nil
	}

	// Write one key, committing it as the caller chooses.
	write := func(key, value string, commit func(kvtx.Tx) error) {
		// Begin the write and set the key.
		t.Helper()
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if err := tx.Set(ctx, []byte(key), []byte(value)); err != nil {
			t.Fatal(err)
		}

		// Commit the transaction.
		if err := commit(tx); err != nil {
			t.Fatal(err)
		}
	}
	commitOrdered := func(tx kvtx.Tx) error { return kvtx.CommitOrdered(ctx, tx) }
	commitFull := func(tx kvtx.Tx) error { return tx.Commit(ctx) }

	// An ordered commit stays pending until Sync. A full commit is durable.
	write("k", "1", commitOrdered)
	if durable() {
		t.Fatal("ordered commit durable before a flush")
	}
	if err := ordered.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if !durable() {
		t.Fatal("ordered commit pending after Sync")
	}
	write("k", "2", commitOrdered)
	write("k", "3", commitFull)
	if !durable() {
		t.Fatal("ordered commit before a full commit still pending")
	}

	// The deadline flushes a pending ordered commit.
	write("k", "4", commitOrdered)
	waitCtx, waitCancel := context.WithTimeout(ctx, 5*common.SyncDeadline)
	defer waitCancel()
	start := time.Now()
	if err := ordered.WaitDurable(waitCtx); err != nil {
		t.Fatal(err)
	}
	t.Logf("deadline flush took %v", time.Since(start))

	// A second writer queues behind the first and runs once the first commits.
	first, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		tx, err := db.NewTransaction(ctx, true)
		if err == nil {
			err = tx.Set(ctx, []byte("k"), []byte("6"))
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		second <- err
	}()
	for !queue.WritersWaiting() {
		time.Sleep(time.Millisecond)
	}

	// The first writer commits, and the second follows it.
	if err := first.Set(ctx, []byte("k"), []byte("5")); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if queue.WritersWaiting() {
		t.Fatal("writer still waiting after both committed")
	}

	// A read transaction keeps its snapshot across a later commit, and ends
	// with Discard.
	read, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}

	// Read the key through a transaction.
	get := func(tx kvtx.Tx) string {
		t.Helper()
		v, _, err := tx.Get(ctx, []byte("k"))
		if err != nil {
			t.Fatal(err)
		}
		return string(v)
	}
	if got := get(read); got != "6" {
		t.Fatalf("read %q, want 6", got)
	}

	// A commit after the first read leaves the snapshot unchanged.
	write("k", "7", commitFull)
	if got := get(read); got != "6" {
		t.Fatalf("snapshot read %q after a commit, want 6", got)
	}

	// Discard ends the read, and a new read sees the commit.
	read.Discard()
	if _, _, err := read.Get(ctx, []byte("k")); err != kvtx.ErrDiscarded {
		t.Fatalf("read after Discard: %v, want ErrDiscarded", err)
	}
	fresh, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := get(fresh); got != "7" {
		t.Fatalf("new read %q, want 7", got)
	}
	fresh.Discard()

	// The background checkpoint copies the WAL into the database file.
	before, err := os.Stat(tp)
	if err != nil {
		t.Fatal(err)
	}
	write("big", strings.Repeat("x", 1<<20), commitFull)
	deadline := time.Now().Add(3 * common.CheckpointInterval)
	for {
		after, err := os.Stat(tp)
		if err != nil {
			t.Fatal(err)
		}
		if after.Size() >= before.Size()+(1<<19) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("database file %d bytes after checkpoint interval, was %d", after.Size(), before.Size())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestSQLiteWALBound writes far past a small write-ahead log bound while a
// reader keeps reading, and checks that the checkpointer brings the log back
// near the bound instead of letting it grow with the writes.
func TestSQLiteWALBound(t *testing.T) {
	// Open a database whose log is bounded at 64 KiB.
	ctx := context.Background()
	tp := newTempDBPath(t, "hydra-test-sqlite-wal-*.sqlite")
	const bound = 64 << 10
	db, err := OpenWithPragmas(ctx, tp, "test_wal", Pragmas{WALCheckpointBytes: bound})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Read constantly while the writes run, as lookups do.
	stop := make(chan struct{})
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if tx, err := db.NewTransaction(ctx, false); err == nil {
				_, _, _ = tx.Get(ctx, []byte("key-0"))
				tx.Discard()
			}
		}
	}()

	// Write 2,000 rows of 1 KiB, each in its own transaction.
	value := make([]byte, 1024)
	for i := range 2000 {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err.Error())
		}
		if err := tx.Set(ctx, []byte("key-"+strconv.Itoa(i)), value); err != nil {
			t.Fatal(err.Error())
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err.Error())
		}
	}
	close(stop)
	<-readDone

	// The log comes back near its bound once a commit lets the checkpointer
	// run with no reader left.
	deadline := time.Now().Add(5 * time.Second)
	for {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err.Error())
		}
		if err := tx.Set(ctx, []byte("tick"), value); err != nil {
			t.Fatal(err.Error())
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err.Error())
		}
		info, err := os.Stat(tp + "-wal")
		if err != nil {
			t.Fatal(err.Error())
		}
		if info.Size() <= 4*bound {
			checkWALBoundStats(t, tp)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("write-ahead log is %d bytes, want at most %d", info.Size(), 4*bound)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestImmutableCapture exercises first-key, empty-key and bounded allocation reads.
func TestImmutableCapture(t *testing.T) {
	// Create a checkpointed capture directly, without live Volume startup.
	ctx := t.Context()
	path := t.TempDir() + "/capture.sqlite"
	driver := "sqlite3"
	for _, name := range sql.Drivers() {
		if name == "sqlite" {
			driver = name
		}
	}
	db, err := sql.Open(driver, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE items (key BLOB PRIMARY KEY, value BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	for _, key := range [][]byte{{}, {'a'}, {'z'}} {
		if _, err := db.Exec("INSERT INTO items VALUES (?,?)", key, []byte("value")); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	// Read the empty first key once, then seek strictly beyond it.
	reader, err := OpenImmutable(ctx, path, "items", 64)
	if err != nil {
		t.Fatal(err)
	}
	var after []byte
	for i, want := range []string{"", "a", "z"} {
		key, value, err := reader.Next(ctx, after)
		if err != nil || key == nil || string(key) != want || string(value) != "value" {
			t.Fatalf("row %d: %q %q %v", i, key, value, err)
		}
		after = key
	}
	key, _, err := reader.Next(ctx, after)
	if err != nil || key != nil {
		t.Fatalf("end: %q %v", key, err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	final, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, current) || !os.SameFile(info, final) || info.Size() != final.Size() || info.Mode() != final.Mode() || !info.ModTime().Equal(final.ModTime()) {
		t.Fatal("immutable read changed capture")
	}

	// Reject an oversized first key before selecting its bytes into the driver.
	db, err = sql.Open(driver, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM items"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO items VALUES (?,?)", bytes.Repeat([]byte{'x'}, 65), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err = OpenImmutable(ctx, path, "items", 64)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if _, _, err := reader.Next(ctx, nil); err == nil {
		t.Fatal("oversized key accepted")
	}
}

// checkWALBoundStats checks the counters of the store at path after
// TestSQLiteWALBound's writes: every write took and held a foreground turn,
// and the checkpointer passed over the log.
func checkWALBoundStats(t *testing.T, path string) {
	t.Helper()
	var found bool
	common.EachStoreStats(func(st common.StoreStats) {
		if filepath.Base(st.File) != filepath.Base(path) {
			return
		}
		found = true
		if st.ForegroundWaits < 2000 || st.BackgroundWaits != 0 {
			t.Fatalf("writer turns: %d foreground, %d background; want at least 2000 foreground", st.ForegroundWaits, st.BackgroundWaits)
		}
		if st.ForegroundHold <= 0 || st.BackgroundHold != 0 {
			t.Fatalf("writer holds: %v foreground, %v background; want some foreground", st.ForegroundHold, st.BackgroundHold)
		}
		if st.Passives == 0 || st.Passive <= 0 {
			t.Fatalf("checkpoints: %+v", st)
		}
	})
	if !found {
		t.Fatalf("no store stats for %s", path)
	}
}

// TestSQLiteWALRestartsUnderSteadyWrites checks that a log past its bound
// restarts while writers follow each other without a gap and readers never
// stop, as on a busy World store. Writers back to back never begin on a fully
// copied log by themselves, so the checkpointer's gap pass must open the gap
// in which the next writer restarts it.
func TestSQLiteWALRestartsUnderSteadyWrites(t *testing.T) {
	// Open a database whose log is bounded at 64 KiB.
	ctx := context.Background()
	tp := newTempDBPath(t, "hydra-test-sqlite-wal-steady-*.sqlite")
	const bound = 64 << 10
	db, err := OpenWithPragmas(ctx, tp, "test_wal", Pragmas{WALCheckpointBytes: bound})
	if err != nil {
		t.Fatal(err.Error())
	}
	defer db.Close()

	// Readers read constantly, a few at a time.
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if tx, err := db.NewTransaction(ctx, false); err == nil {
					_, _, _ = tx.Get(ctx, []byte("key-0"))
					tx.Discard()
				}
			}
		})
	}
	defer func() {
		close(stop)
		readers.Wait()
	}()

	// Writers queue for the turn so each begins as the last commits, and each
	// holds the write lock for many rows. Watch the log after every commit
	// until the log shrinks, a change only a restart causes.
	value := make([]byte, 256)
	writes := make(chan error, 4)
	shrank := make(chan struct{})
	var once sync.Once
	var largest atomic.Int64
	deadline := time.Now().Add(10 * time.Second)
	for range 4 {
		go func() {
			var last int64
			for i := 0; time.Now().Before(deadline); i++ {
				select {
				case <-shrank:
					writes <- nil
					return
				default:
				}
				tx, err := db.NewTransaction(ctx, true)
				if err != nil {
					writes <- err
					return
				}
				for j := range 2000 {
					if err := tx.Set(ctx, []byte("key-"+strconv.Itoa(j)), value); err != nil {
						tx.Discard()
						writes <- err
						return
					}
				}
				if err := tx.Commit(ctx); err != nil {
					writes <- err
					return
				}
				info, err := os.Stat(tp + "-wal")
				if err != nil {
					writes <- err
					return
				}
				size := info.Size()
				if size > largest.Load() {
					largest.Store(size)
				}
				if last > 4*bound && size < last {
					once.Do(func() { close(shrank) })
				}
				last = size
			}
			writes <- nil
		}()
	}
	for range 4 {
		if err := <-writes; err != nil {
			t.Fatal(err.Error())
		}
	}
	select {
	case <-shrank:
	default:
		t.Fatalf("the log grew to %d bytes under steady writes and never restarted; bound %d", largest.Load(), bound)
	}
}

// TestOpenErrorNilStore checks that a failed open returns a nil Store, so a
// caller that closes whatever it opened sees the error rather than a panic.
func TestOpenErrorNilStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "store.db")
	store, err := OpenWithPragmas(t.Context(), path, "kv", Pragmas{})
	if err == nil {
		t.Fatal("open in a missing directory succeeded")
	}
	if store != nil {
		t.Fatalf("failed open returned a non-nil Store %#v", store)
	}
}
