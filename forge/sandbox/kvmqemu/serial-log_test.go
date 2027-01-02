package sandbox_kvmqemu

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writeSerialFile writes a serial log of size bytes that ends with tail.
func writeSerialFile(tb testing.TB, size int64, tail string) string {
	// Leave the start of the file sparse.
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "vm", "serial.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		tb.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte(tail), size-int64(len(tail))); err != nil {
		tb.Fatal(err)
	}
	return path
}

// TestCrashLogReadsTail checks that a guest which fills its console cannot make
// the daemon return the whole file, and that the end of it survives.
func TestCrashLogReadsTail(t *testing.T) {
	// Leave 8 MiB behind for a VM the Runtime no longer tracks.
	const tail = "Kernel panic"
	path := writeSerialFile(t, 8<<20, tail)
	r := &Runtime{baseDir: filepath.Dir(filepath.Dir(path))}

	// Read it in both ways.
	crash, err := r.CrashLog("vm")
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range [][]byte{crash, NewSerialLog(path, 0).Snapshot()} {
		if len(got) > 256<<10 || !bytes.HasSuffix(got, []byte(tail)) {
			t.Fatalf("read %d bytes ending %q", len(got), got[len(got)-len(tail):])
		}
	}
}

// BenchmarkSerialLogSnapshot reads the end of ever longer logs.
func BenchmarkSerialLogSnapshot(b *testing.B) {
	for _, size := range []int64{4 << 20, 40 << 20} {
		b.Run(strconv.FormatInt(size>>20, 10)+"MiB", func(b *testing.B) {
			log := NewSerialLog(writeSerialFile(b, size, "end"), 0)
			b.ReportAllocs()
			for b.Loop() {
				_ = log.Snapshot()
			}
		})
	}
}
