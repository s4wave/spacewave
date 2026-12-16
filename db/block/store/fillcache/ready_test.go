package block_store_fillcache

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/packfile/packcache"
	"github.com/sirupsen/logrus"
)

// TestCacheReady checks that Ready returns nil once a reopened cache's packs
// load, after which View serves an earlier fill, that it returns a failed
// load's error, and that it returns ErrUnavailable after Close.
func TestCacheReady(t *testing.T) {
	le := logrus.NewEntry(logrus.New())

	// Fill one block, then reopen and wait for the packs.
	dir := t.TempDir()
	c := openTest(t, dir, 1<<30)
	src, refs := testBlocks(t, 1)
	fillRead(t, c, src, refs[0])
	c.Close()
	c, err := Open(t.Context(), le, dir, Options{LimitBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Ready(t.Context()); err != nil {
		t.Fatalf("Ready = %v, want nil", err)
	}
	stored, err := c.View().GetStoredBlock(t.Context(), refs[0])
	if err != nil || stored == nil {
		t.Fatalf("read after Ready = %v, %v, want the block", stored, err)
	}
	c.Close()
	if err := c.Ready(t.Context()); !errors.Is(err, packcache.ErrUnavailable) {
		t.Fatalf("Ready after Close = %v, want ErrUnavailable", err)
	}

	// A file where the packs directory belongs fails the load.
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, packsDir), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Open(t.Context(), le, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Ready(t.Context()); err == nil || errors.Is(err, packcache.ErrUnavailable) {
		t.Fatalf("Ready on a failed load = %v, want the load's failure", err)
	}
}
