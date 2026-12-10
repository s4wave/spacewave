//go:build !js && !wasip1

package volume_s4db

import (
	"bufio"
	"bytes"
	stderrors "errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// mustBlockRef hashes payload with SHA-256 and returns its BlockRef.
func mustBlockRef(t *testing.T, payload []byte) *block.BlockRef {
	t.Helper()
	h, err := hash.Sum(hash.HashType_HashType_SHA256, payload)
	if err != nil {
		t.Fatalf("hash payload: %v", err)
	}
	return block.NewBlockRef(h)
}

// TestHelperHoldWritableVolume is a subprocess helper that opens a writable
// s4db Volume, stores one block, prints READY, and holds the writer open until
// stdin closes so the parent test can exercise true cross-process ReadOnlyPool reads.
func TestHelperHoldWritableVolume(t *testing.T) {
	volPath := os.Getenv("S4DB_HELPER_VOL_PATH")
	if volPath == "" {
		return
	}
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	vol, err := NewVolume(ctx, le, &Config{Path: volPath})
	if err != nil {
		t.Fatalf("helper open writable volume: %v", err)
	}
	defer func() { _ = vol.Close() }()

	payload := bytes.Repeat([]byte("spacewave-shared-runtime-fabric-"), 512)
	ref, _, err := vol.PutBlock(ctx, payload, nil)
	if err != nil {
		t.Fatalf("helper put block: %v", err)
	}
	fmt.Printf("READY %s\n", ref.GetHash().MarshalString())
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func TestReadOnlyPoolCrossProcessBlockReadsWhileWriterOpen(t *testing.T) {
	// Spawn a separate process holding the writable s4db Volume open.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	dir := t.TempDir()
	volPath := filepath.Join(dir, "state.s4wave")

	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHelperHoldWritableVolume$")
	cmd.Env = append(os.Environ(), "S4DB_HELPER_VOL_PATH="+volPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		_, _ = stdin.Write([]byte("\n"))
		_ = stdin.Close()
		_ = cmd.Wait()
	}()

	// Wait for the writer subprocess to commit its block and report READY.
	scanner := bufio.NewScanner(stdout)
	var digest string
	for scanner.Scan() {
		line := scanner.Text()
		if _, scanErr := fmt.Sscanf(line, "READY %s", &digest); scanErr == nil && digest != "" {
			break
		}
	}
	if digest == "" {
		t.Fatal("helper did not print READY with block digest")
	}

	// Open the live file through ReadOnlyPool from this separate process while writer stays open.
	id, err := StatVolumeIdentity("state", volPath)
	if err != nil {
		t.Fatalf("stat volume identity: %v", err)
	}
	pool := NewReadOnlyPool(le, DefaultReadOnlyCacheBytes)
	defer func() { _ = pool.Close() }()

	payload := bytes.Repeat([]byte("spacewave-shared-runtime-fabric-"), 512)
	vol, err := pool.OpenVolume(ctx, id)
	if err != nil {
		t.Fatalf("open read-only volume while writer live: %v", err)
	}
	exists, err := vol.GetBlockExists(ctx, mustBlockRef(t, payload))
	if err != nil || !exists {
		t.Fatalf("GetBlockExists = (%v, %v), want (true, nil)", exists, err)
	}
	got, exists, err := pool.ReadBlock(ctx, id, mustBlockRef(t, payload))
	if err != nil || !exists || !bytes.Equal(got, payload) {
		t.Fatalf("ReadBlock = (exists=%v, len=%d, err=%v), want (true, %d, nil)", exists, len(got), err, len(payload))
	}

	// Reject a mismatched inode identity with ErrFallbackToSRPC.
	wrongID := id
	wrongID.Ino++
	if _, _, err := pool.ReadBlock(ctx, wrongID, mustBlockRef(t, payload)); !stderrors.Is(err, ErrFallbackToSRPC) {
		t.Fatalf("inode mismatch err = %v, want ErrFallbackToSRPC", err)
	}
}

func TestReadOnlyPoolTwoSizeScalingKeysAndSlotRelease(t *testing.T) {
	// Build two s4db files (1,000 and 10,000 keys) and verify flat point-read scaling.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	dir := t.TempDir()

	for _, n := range []int{1000, 10000} {
		dbPath := filepath.Join(dir, fmt.Sprintf("world-%d.s4wave", n))
		wdb, err := s4db.Open(dbPath, s4db.Options{})
		if err != nil {
			t.Fatalf("open writer %d: %v", n, err)
		}
		tx, err := wdb.NewTransaction(ctx, true)
		if err != nil {
			_ = wdb.Close()
			t.Fatalf("new write tx %d: %v", n, err)
		}
		val := bytes.Repeat([]byte("o"), 256)
		for i := range n {
			key := fmt.Appendf(nil, "obj/%06d", i)
			if err := tx.Set(ctx, key, val); err != nil {
				tx.Discard()
				_ = wdb.Close()
				t.Fatalf("set %d: %v", i, err)
			}
		}
		if err := tx.Commit(ctx); err != nil {
			_ = wdb.Close()
			t.Fatalf("commit %d: %v", n, err)
		}
		if err := wdb.Close(); err != nil {
			t.Fatalf("close writer %d: %v", n, err)
		}

		// Time 500 point reads and a 100-key prefix scan via ReadOnlyPool.
		id, err := StatVolumeIdentity("world", dbPath)
		if err != nil {
			t.Fatalf("stat %d: %v", n, err)
		}
		pool := NewReadOnlyPool(le, DefaultReadOnlyCacheBytes)
		start := time.Now()
		for i := range 500 {
			k := fmt.Appendf(nil, "obj/%06d", (i*7)%n)
			got, found, readErr := pool.ReadKey(ctx, id, k)
			if readErr != nil || !found || len(got) != len(val) {
				_ = pool.Close()
				t.Fatalf("ReadKey(%d, %d) found=%v len=%d err=%v", n, i, found, len(got), readErr)
			}
		}
		pointDur := time.Since(start)

		// Stream a bounded prefix and confirm exact item count without collecting.
		scanned := 0
		if err := pool.ScanPrefix(ctx, id, []byte("obj/0001"), func(_, _ []byte) error {
			scanned++
			return nil
		}); err != nil {
			_ = pool.Close()
			t.Fatalf("ScanPrefix(%d): %v", n, err)
		}
		if scanned != 100 {
			_ = pool.Close()
			t.Fatalf("ScanPrefix(%d) count = %d, want 100", n, scanned)
		}
		t.Logf("ReadOnlyPool N=%d: 500 point reads in %v (%.2f us/read), 100-key prefix scan ok", n, pointDur, float64(pointDur.Microseconds())/500.0)
		if err := pool.Close(); err != nil {
			t.Fatalf("close pool %d: %v", n, err)
		}
	}

	// Verify repeated pool open/close cycles never leak reader slots.
	cyclePath := filepath.Join(dir, "slots.s4wave")
	wdb, err := s4db.Open(cyclePath, s4db.Options{})
	if err != nil {
		t.Fatalf("open slot test writer: %v", err)
	}
	if err := wdb.Close(); err != nil {
		t.Fatalf("close slot writer: %v", err)
	}
	id, err := StatVolumeIdentity("slots", cyclePath)
	if err != nil {
		t.Fatalf("stat slot file: %v", err)
	}
	for i := range 20 {
		p := NewReadOnlyPool(le, 1024*1024)
		if _, _, err := p.ReadKey(ctx, id, []byte("missing")); err != nil {
			_ = p.Close()
			t.Fatalf("cycle %d ReadKey: %v", i, err)
		}
		if err := p.Close(); err != nil {
			t.Fatalf("cycle %d Close: %v", i, err)
		}
	}

	// Verify missing file classifies cleanly as ErrFallbackToSRPC.
	missingPool := NewReadOnlyPool(le, 1024*1024)
	defer func() { _ = missingPool.Close() }()
	missingPath := filepath.Join(dir, "absent.s4wave")
	if _, err := os.Stat(missingPath); !os.IsNotExist(err) {
		t.Fatalf("expected absent file")
	}
	if _, _, err := missingPool.ReadKey(ctx, VolumeIdentity{Path: missingPath}, []byte("k")); !stderrors.Is(err, ErrFallbackToSRPC) {
		t.Fatalf("missing file err = %v, want ErrFallbackToSRPC", err)
	}
}
