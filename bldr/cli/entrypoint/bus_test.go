//go:build !js

package cli_entrypoint

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	entrypoint_state "github.com/s4wave/spacewave/bldr/entrypoint/state"
	"github.com/s4wave/spacewave/db/s4db"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// TestReleaseClosesStorage checks that caller cleanup runs after storage closes.
func TestReleaseClosesStorage(t *testing.T) {
	for _, cancelParent := range []bool{false, true} {
		name := "active parent"
		if cancelParent {
			name = "canceled parent"
		}
		t.Run(name, func(t *testing.T) {
			// Build the CLI bus and resolve its s4db database.
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b, err := BuildCliBus(ctx, logrus.NewEntry(logrus.New()), "test", t.TempDir(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Release()
			db := volume_s4db.GetDB(b.GetVolume())
			if db == nil {
				t.Fatal("CLI storage did not provide an s4db database")
			}

			// Verify on release that caller cleanup runs after storage closes.
			b.AddRelease(func() {
				if b.ctx.Err() == nil {
					t.Error("caller cleanup ran before bus cancellation")
				}
				tx, err := db.NewTransaction(context.Background(), false)
				if tx != nil {
					tx.Discard()
				}
				if !errors.Is(err, s4db.ErrClosed) {
					t.Errorf("caller cleanup ran before database close: %v", err)
				}
			})
			if cancelParent {
				cancel()
			}
			b.Release()
		})
	}
}

// TestBuildCliBusFailsOnUnopenableState checks that a state volume that cannot
// be opened ends the start with its cause, holds nothing open afterwards and
// lets the next start succeed once the file is good.
func TestBuildCliBusFailsOnUnopenableState(t *testing.T) {
	for name, block := range map[string]func(path string) error{
		"directory": func(path string) error { return os.Mkdir(path, 0o700) },
		"garbage":   func(path string) error { return os.WriteFile(path, []byte(strings.Repeat("garbage", 5000)), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			// Put something else at the path of the state volume.
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			root := t.TempDir()
			path := filepath.Join(root, entrypoint_state.Filename)
			if err := block(path); err != nil {
				t.Fatal(err)
			}

			// The start fails by itself, naming the reason.
			b, err := BuildCliBus(ctx, logrus.NewEntry(logrus.New()), "test", root, nil)
			if err == nil {
				b.Release()
				t.Fatal("start succeeded without a state volume")
			}
			if ctx.Err() != nil || errors.Is(err, context.Canceled) {
				t.Fatalf("start error = %v, want the reason the volume does not open", err)
			}

			// The next start opens the root right away.
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			b, err = BuildCliBus(ctx, logrus.NewEntry(logrus.New()), "test", root, nil)
			if err != nil {
				t.Fatalf("start after the file was removed: %v", err)
			}
			b.Release()
		})
	}
}
