//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// commitKey commits one key whose value is val, failing the test on error.
func commitKey(t *testing.T, db *DB, key string, val []byte) {
	t.Helper()

	// Open a write transaction.
	ctx := context.Background()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// Set the key and commit it.
	if err := tx.Set(ctx, []byte(key), val); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// openRecording opens path with a hook that collects the recoveries reported.
func openRecording(t *testing.T, path string) (*DB, *[]TornTailRecovery) {
	t.Helper()

	// Open with a hook that appends each report.
	var got []TornTailRecovery
	db := openTest(t, path, Options{OnRecovery: func(r TornTailRecovery) { got = append(got, r) }})
	return db, &got
}

// readKey returns the value of key in db and whether it exists.
func readKey(t *testing.T, db *DB, key string) ([]byte, bool) {
	t.Helper()

	// Open a read transaction.
	ctx := context.Background()
	tx, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()

	// Read the key.
	v, ok, err := tx.Get(ctx, []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return v, ok
}

// TestRecoveryReportsNothingWhenClean checks that a new file, a clean reopen
// of a file with commits, and a read-only open report no torn tail.
func TestRecoveryReportsNothingWhenClean(t *testing.T) {
	// A new file has no log to recover.
	path := filepath.Join(t.TempDir(), "clean.s4wave")
	db, got := openRecording(t, path)
	if _, ok := db.LastRecovery(); ok || len(*got) != 0 {
		t.Fatalf("fresh open reported a recovery: %v", *got)
	}

	// Commit, then close without a crash.
	for i := range 4 {
		commitKey(t, db, fmt.Sprintf("k%d", i), bytes.Repeat([]byte{byte(i)}, 2048))
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// A clean reopen replays nothing torn and reports nothing.
	db, got = openRecording(t, path)
	if _, ok := db.LastRecovery(); ok || len(*got) != 0 {
		t.Fatalf("clean reopen reported a recovery: %v", *got)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// A read-only open of the same file reports nothing either.
	ro, err := Open(path, Options{ReadOnly: true, OnRecovery: func(r TornTailRecovery) { t.Errorf("read-only open reported %+v", r) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ro.LastRecovery(); ok {
		t.Fatal("read-only open reported a recovery")
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRecoveryReportsTornTail copies a file whose last commit's value then
// loses its bytes, as a crash before the value reached the drive leaves it,
// and checks that the open reports the cut's offset, the bytes cut and the
// records replayed, keeps every earlier commit, and reports nothing on the
// next open.
func TestRecoveryReportsTornTail(t *testing.T) {
	// Commit three keys and then one large value, which lives outside the
	// log record, while the handle stays open as in a crash.
	dir := t.TempDir()
	src := filepath.Join(dir, "src.s4wave")
	db := openTest(t, src, Options{})
	defer db.Close()
	for i := range 3 {
		commitKey(t, db, fmt.Sprintf("k%d", i), bytes.Repeat([]byte{byte(i + 1)}, 2048))
	}

	// Note where the intact log ends and what the torn commit adds to it.
	before := db.cur.Load()
	commitKey(t, db, "torn", bytes.Repeat([]byte{0xee}, 4096))
	after := db.cur.Load()
	e, ok := after.unflushed([]byte("torn"))
	if !ok || !e.val.isRef() {
		t.Fatalf("torn key is not an out-of-log value: %+v", e)
	}
	want := TornTailRecovery{
		Offset:          before.pos,
		BytesCut:        after.pos - before.pos,
		ReplayedRecords: before.seq - db.super.seq,
	}

	// Copy the file and erase the torn commit's value in the copy.
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	for i := range e.val.ref.n {
		b[e.val.ref.off+uint64(i)] = 0
	}
	torn := filepath.Join(dir, "torn.s4wave")
	if err := os.WriteFile(torn, b, 0o600); err != nil {
		t.Fatal(err)
	}

	// Open the copy: recovery reports the one cut and keeps the earlier keys.
	rec, got := openRecording(t, torn)
	if len(*got) != 1 || (*got)[0] != want {
		t.Fatalf("recovery reported %+v, want exactly %+v", *got, want)
	}
	if last, ok := rec.LastRecovery(); !ok || last != want {
		t.Fatalf("LastRecovery = %+v, %v, want %+v", last, ok, want)
	}
	if want.ReplayedRecords == 0 || want.BytesCut == 0 {
		t.Fatalf("test did not exercise a cut: %+v", want)
	}
	for i := range 3 {
		v, ok := readKey(t, rec, fmt.Sprintf("k%d", i))
		if !ok || !bytes.Equal(v, bytes.Repeat([]byte{byte(i + 1)}, 2048)) {
			t.Fatalf("committed key k%d lost by recovery", i)
		}
	}
	if _, ok := readKey(t, rec, "torn"); ok {
		t.Fatal("torn commit survived recovery")
	}
	if err := rec.Close(); err != nil {
		t.Fatal(err)
	}

	// The cut is durable, so the next open is clean and reports nothing.
	again, got := openRecording(t, torn)
	defer again.Close()
	if len(*got) != 0 {
		t.Fatalf("reopen after recovery reported %+v", *got)
	}
	if _, ok := readKey(t, again, "k2"); !ok {
		t.Fatal("committed key lost after the reopen")
	}
}
