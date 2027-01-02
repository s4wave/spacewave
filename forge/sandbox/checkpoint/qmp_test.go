package forge_sandbox_checkpoint

import (
	"bytes"
	"context"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// TestQMPStreamEndsWithTrigger checks a capture and a restore end when the
// migration fails or ctx ends while QEMU holds its socket open and idle.
func TestQMPStreamEndsWithTrigger(t *testing.T) {
	// Store a RAM image larger than a socket buffer to restore.
	tb := world_testbed.MustDefault(t, t.Context())
	cursor, err := tb.BuildEmptyCursor(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	store := cursor.GetBlockStore()
	image := bytes.Repeat([]byte("ram image "), 1<<20)
	stats, err := WriteRAMStream(t.Context(), bytes.NewReader(image), store, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	// Connect to the socket as QEMU does and then stall.
	stream := NewQMPSnapshotStream(store, 1<<20)
	errMigrate := errors.New("migration failed")
	for _, canceled := range []bool{false, true} {
		for name, run := range map[string]func(context.Context, string, func(context.Context, string) error) error{
			"capture": func(ctx context.Context, sock string, trigger func(context.Context, string) error) error {
				_, err := stream.Capture(ctx, sock, trigger)
				return err
			},
			"restore": func(ctx context.Context, sock string, trigger func(context.Context, string) error) error {
				_, err := stream.Restore(ctx, stats.Manifest, sock, trigger)
				return err
			},
		} {
			// Fail the migration, or cancel the caller, with the socket open.
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			sock := filepath.Join(t.TempDir(), "qmp.sock")
			go func() {
				done <- run(ctx, sock, func(_ context.Context, uri string) error {
					conn, err := net.Dial("unix", strings.TrimPrefix(uri, "unix:"))
					if err != nil {
						return err
					}
					t.Cleanup(func() { _ = conn.Close() })
					time.Sleep(100 * time.Millisecond)
					if canceled {
						cancel()
						return nil
					}
					return errMigrate
				})
			}()

			// It ends with an error soon after.
			select {
			case err := <-done:
				if err == nil || !canceled && !errors.Is(err, errMigrate) {
					t.Errorf("%s canceled %v: ended with %v", name, canceled, err)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%s canceled %v: still waiting on the idle socket", name, canceled)
			}
			cancel()
		}
	}
}
