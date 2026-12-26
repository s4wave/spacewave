package packahead

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestRewriteFallsBack stores an acknowledged value again after a write to its
// pack failed, and then fails the sync of the new copy once the first pack is
// final. The Log keeps reading the first copy for as long as it holds it.
func TestRewriteFallsBack(t *testing.T) {
	for _, tc := range []struct {
		// name names the case.
		name string
		// copies is Options.Copies.
		copies bool
		// damage corrupts the first copy before recovery reads it.
		damage bool
		// repeat puts the value twice in the batch that stores it again.
		repeat bool
		// during runs once the first pack is final and before the sync fails.
		during func(ctx context.Context, l *Log, key []byte) error
		// found and durable are how the value reads after the sync failed.
		found, durable bool
		// uploaded is whether it still reads once the first pack uploads.
		uploaded bool
	}{
		{name: "kept", found: true, durable: true, uploaded: true},
		{name: "repeated in one batch", repeat: true, found: true, durable: true, uploaded: true},
		{name: "damaged", damage: true},
		{name: "evicted", during: func(ctx context.Context, l *Log, _ []byte) error {
			return l.Evict(ctx, 1)
		}},
		{name: "removed", found: true, during: func(_ context.Context, l *Log, key []byte) error {
			l.Remove(key)
			return nil
		}},
		{name: "removed copy", copies: true, during: func(_ context.Context, l *Log, key []byte) error {
			l.Remove(key)
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Fail every sync outside the first pack once it is final.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			value := testBlock(t, 1, 3000)
			var l *Log
			var armed atomic.Bool
			l, err := Open(ctx, t.TempDir(), Options{Copies: tc.copies, SyncData: func(f *os.File) error {
				// Leave the first pack's syncs alone.
				if !armed.Load() || filepath.Base(f.Name()) == openName(1) {
					return f.Sync()
				}

				// Change the first copy once its pack is final, then fail.
				if err := l.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
					return l.packs[1] != nil && l.packs[1].state == packFinal, nil
				}); err != nil {
					return err
				}
				if tc.during != nil {
					if err := tc.during(ctx, l, value.Key); err != nil {
						return err
					}
				}
				return syscall.EIO
			}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				l.Close()
			}()

			// Acknowledge a value that keeps the first pack, then the value
			// under test, and fail a later write to the pack.
			for _, b := range []Block{testBlock(t, 2, 64), value} {
				if err := l.Append(ctx, []Block{b}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.damage {
				if _, err := l.open.f.WriteAt([]byte{^value.Value[len(value.Value)-1]}, l.open.written-1); err != nil {
					t.Fatal(err)
				}
			}
			if err := FailAppendWrite(t, l, []Block{testBlock(t, 3, 64)}); !errors.Is(err, syscall.EBADF) {
				t.Fatalf("failed write returned %v", err)
			}

			// Store the value again. The append fails with the sync.
			rewrite := []Block{value}
			if tc.repeat {
				rewrite = append(rewrite, value)
			}
			armed.Store(true)
			if err := l.Append(ctx, rewrite); !errors.Is(err, syscall.EIO) {
				t.Fatalf("append on a failed sync returned %v", err)
			}
			armed.Store(false)

			// Read the first copy, when the Log still holds it.
			got, found, err := l.Get(value.Key)
			if err != nil || found != tc.found || (found && !bytes.Equal(got, value.Value)) {
				t.Fatalf("found %v, want %v, err %v", found, tc.found, err)
			}
			if durable := l.HasDurable(value.Key); durable != tc.durable {
				t.Fatalf("durable %v, want %v", durable, tc.durable)
			}
			l.MarkUploaded(1)
			if found, err := l.Has(value.Key); err != nil || found != tc.uploaded {
				t.Fatalf("found %v after the upload, want %v, err %v", found, tc.uploaded, err)
			}

			// The Log still stores the value durably.
			if err := l.Append(ctx, []Block{value}); err != nil {
				t.Fatal(err)
			}
			if !l.HasDurable(value.Key) {
				t.Fatal("value stored again is not durable")
			}
		})
	}
}

// TestRewritePrefersFinalCopy stores a value in three packs. The first recovers
// from a failed write and is finalized, the second syncs the value and is then
// poisoned, and the third never syncs it. The Log falls back past the poisoned
// pack to the final one, whose copy is durable.
func TestRewritePrefersFinalCopy(t *testing.T) {
	// Fail every sync outside the first pack once armed.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var armed atomic.Bool
	l, err := Open(ctx, t.TempDir(), Options{SyncData: func(f *os.File) error {
		if armed.Load() && filepath.Base(f.Name()) != openName(1) {
			return syscall.EIO
		}
		return f.Sync()
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// Acknowledge the value in the first pack, fail a write there, and
	// acknowledge the value again in the second.
	value := testBlock(t, 1, 3000)
	if err := l.Append(ctx, []Block{value}); err != nil {
		t.Fatal(err)
	}
	if err := FailAppendWrite(t, l, []Block{testBlock(t, 2, 64)}); !errors.Is(err, syscall.EBADF) {
		t.Fatalf("failed write returned %v", err)
	}
	if err := l.Append(ctx, []Block{value}); err != nil {
		t.Fatal(err)
	}
	if err := l.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return l.packs[1].state == packFinal, nil
	}); err != nil {
		t.Fatal(err)
	}

	// Poison the second pack with a later batch, then the third with the value.
	armed.Store(true)
	for _, b := range []Block{testBlock(t, 3, 64), value} {
		if err := l.Append(ctx, []Block{b}); !errors.Is(err, syscall.EIO) {
			t.Fatalf("append on a failed sync returned %v", err)
		}
	}
	if st := l.GetStats(); st.Poisoned != 2 {
		t.Fatalf("%d poisoned packs, want 2", st.Poisoned)
	}

	// The durable copy in the first pack serves the value.
	got, found, durable, err := l.GetDurable(value.Key)
	if err != nil || !found || !durable || !bytes.Equal(got, value.Value) {
		t.Fatalf("found %v, durable %v, err %v", found, durable, err)
	}
}
