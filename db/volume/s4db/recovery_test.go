//go:build !js && !wasip1

package volume_s4db_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/s4db"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// TestOpenLogsTornTail opens a database file whose last commit lost its value
// and checks that the opener logs one info line naming the offset, the bytes
// cut and the records replayed, and calls the caller's own hook.
func TestOpenLogsTornTail(t *testing.T) {
	// Open the source file, which stays open as in a crash.
	ctx := context.Background()
	dir := t.TempDir()
	src := filepath.Join(dir, "src.s4wave")
	db, err := s4db.Open(src, s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Commit small values that recovery must keep.
	for _, k := range []string{"a", "b"} {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, []byte(k), bytes.Repeat([]byte(k), 2048)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Commit a large patterned value, which lives outside the log record.
	pattern := bytes.Repeat([]byte("torn-value-"), 400)
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, []byte("torn"), pattern); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// Copy the file and erase the large value in the copy.
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	at := bytes.Index(b, pattern)
	if at < 0 {
		t.Fatal("large value not found in the file")
	}
	clear(b[at : at+len(pattern)])
	torn := filepath.Join(dir, "torn.s4wave")
	if err := os.WriteFile(torn, b, 0o600); err != nil {
		t.Fatal(err)
	}

	// Open the copy through the volume opener with a log hook and a caller
	// hook.
	logger, hook := logtest.NewNullLogger()
	var got []s4db.TornTailRecovery
	opened, err := volume_s4db.Open(ctx, logrus.NewEntry(logger), torn, s4db.Options{
		OnRecovery: func(r s4db.TornTailRecovery) { got = append(got, r) },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()

	// The caller's hook sees one cut that replayed records.
	if len(got) != 1 || got[0].ReplayedRecords == 0 || got[0].BytesCut == 0 {
		t.Fatalf("caller hook got %+v, want one cut with replayed records", got)
	}

	// The log holds one info entry carrying the same cut. The opener logs the
	// path after resolving symbolic links.
	wantPath, err := filepath.EvalSymlinks(torn)
	if err != nil {
		t.Fatal(err)
	}
	entries := hook.AllEntries()
	if len(entries) != 1 {
		t.Fatalf("logged %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.Level != logrus.InfoLevel {
		t.Fatalf("logged at %v, want info", e.Level)
	}
	for field, want := range map[string]uint64{"offset": got[0].Offset, "bytes-cut": got[0].BytesCut, "replayed-records": got[0].ReplayedRecords} {
		if e.Data[field] != want {
			t.Fatalf("log field %s = %v, want %d", field, e.Data[field], want)
		}
	}
	if e.Data["path"] != wantPath {
		t.Fatalf("log path = %v, want %s", e.Data["path"], wantPath)
	}

	// Reopen cleanly, which logs nothing.
	if err := opened.Close(); err != nil {
		t.Fatal(err)
	}
	logger, hook = logtest.NewNullLogger()
	again, err := volume_s4db.Open(ctx, logrus.NewEntry(logger), torn, s4db.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if n := len(hook.AllEntries()); n != 0 {
		t.Fatalf("clean reopen logged %d entries", n)
	}
}
