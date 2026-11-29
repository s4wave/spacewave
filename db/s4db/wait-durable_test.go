//go:build darwin || linux || windows

package s4db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
)

// TestWaitDurableAfterBackgroundRecord makes an ordered commit durable, then
// appends a background record that arms no flush, as a release or cleaner
// step does on a quiet file. WaitDurable waits for the ordered commits only,
// so it returns instead of waiting for a commit that may never come.
func TestWaitDurableAfterBackgroundRecord(t *testing.T) {
	// Open a file and make one ordered commit durable.
	ctx := context.Background()
	db := openTest(t, filepath.Join(t.TempDir(), "wait.s4wave"), Options{CacheBytes: 4 << 20})
	defer db.Close()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Set(ctx, []byte("k"), []byte("v")); err != nil {
		t.Fatal(err)
	}
	if err := tx.(*Tx).CommitOrdered(ctx); err != nil {
		t.Fatal(err)
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := db.WaitDurable(wctx); err != nil {
		t.Fatalf("ordered commit: %v", err)
	}

	// Publish a background record past the durable mark.
	durable, _ := db.flush.marks()
	err = db.w.locked(ctx, func() error {
		return db.w.mark(ctx)
	})
	if err != nil {
		t.Fatal(err)
	}
	if seq := db.cur.Load().seq; seq <= durable {
		t.Fatalf("background record seq %d is not past the durable mark %d", seq, durable)
	}

	// The wait ends well before any later commit would arm a flush.
	wctx, cancel = context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := db.WaitDurable(wctx); err != nil {
		t.Fatalf("wait after a background record: %v", err)
	}
}

// TestCommitReceiptPinsDurability rejects advertisement before a real ordered
// commit is durable, then proves a later ordered write cannot enlarge its wait.
func TestCommitReceiptPinsDurability(t *testing.T) {
	// Hold automatic flushing at a known deadline; this test flushes explicitly.
	ctx := t.Context()
	db := openTest(t, filepath.Join(t.TempDir(), "receipt.s4wave"), Options{CacheBytes: 4 << 20})
	defer db.Close()
	db.flush.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) { db.flush.deadline = time.NewTimer(time.Hour) })
	commit := func(ctx context.Context, value string) {
		t.Helper()
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		if err := tx.Set(ctx, []byte("state"), []byte(value)); err != nil {
			t.Fatal(err)
		}
		if err := kvtx.CommitOrdered(ctx, tx); err != nil {
			t.Fatal(err)
		}
	}

	// The receipt must actually cover the commit and refuse early advertisement.
	receipted, receipt := kvtx.WithDurabilityReceipt(ctx)
	commit(receipted, "pinned")
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := receipt.Position().Wait(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("undurable receipt = %v", err)
	}
	if err := db.Sync(ctx); err != nil {
		t.Fatal(err)
	}

	// A newer unflushed account write stays outside the accepted receipt.
	commit(ctx, "later account write")
	bounded, done := context.WithTimeout(ctx, 2*time.Second)
	defer done()
	if err := receipt.Position().Wait(bounded); err != nil {
		t.Fatalf("later write enlarged pinned receipt: %v", err)
	}
	if err := db.WaitDurable(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("later write unexpectedly durable: %v", err)
	}
}
