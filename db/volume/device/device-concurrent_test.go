//go:build !js

package device

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pkg/errors"
)

const (
	// concBlocks is the number of blocks in the concurrency test file.
	concBlocks = 8
	// concBlockSize is the length of each block.
	concBlockSize = 64
	// concRounds is the number of writes each writer makes.
	concRounds = 100
)

// concDevices returns each device the concurrency test covers, keyed by name,
// each serving the single file "f".
func concDevices(t *testing.T) map[string]func() Device {
	return map[string]func() Device{
		"memory": func() Device { return NewMemory() },
		"dir": func() Device {
			// Open a directory device in a temporary root.
			d, err := OpenDir(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.Close() })
			return d
		},
		"raw-block": func() Device {
			// Preallocate the backing file and open it as the file "f".
			path := filepath.Join(t.TempDir(), "raw")
			if err := os.WriteFile(path, make([]byte, 1<<20), 0o600); err != nil {
				t.Fatal(err)
			}
			d, err := OpenRawBlockDevice(path, "f")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = d.Close() })
			return d
		},
	}
}

// TestDeviceConcurrentReadWrite runs Read, List, Write, Truncate and flushes on
// each device at once under the race detector. A writer fills its own block
// with one byte value in one Write, so a reader that ever sees a block that is
// not uniform saw a write torn by a concurrent call.
func TestDeviceConcurrentReadWrite(t *testing.T) {
	for name, open := range concDevices(t) {
		t.Run(name, func(t *testing.T) {
			// Size the file, which a raw block device otherwise reports at its
			// full capacity, then fill it with zero blocks and make them durable.
			ctx := t.Context()
			dev := open()
			size := int64(concBlocks * concBlockSize)
			if err := dev.Truncate(ctx, "f", size); err != nil {
				t.Fatal(err)
			}
			if err := dev.Write(ctx, []Write{{Name: "f", Data: make([]byte, size)}}, true); err != nil {
				t.Fatal(err)
			}

			// Write each block with a growing value from its own goroutine.
			var wg sync.WaitGroup
			for b := range concBlocks {
				wg.Go(func() {
					// Overwrite the block with one byte value per round.
					for r := 1; r <= concRounds; r++ {
						data := bytes.Repeat([]byte{byte(r)}, concBlockSize)
						if err := dev.Write(ctx, []Write{{Name: "f", Offset: int64(b * concBlockSize), Data: data}}, r%16 == 0); err != nil {
							t.Error(err)
							return
						}
					}
				})
			}

			// Truncate to the file's own length while the others run.
			wg.Go(func() {
				// Truncate to the length the file already has.
				for range concRounds / 4 {
					if err := dev.Truncate(ctx, "f", size); err != nil {
						t.Error(err)
						return
					}
				}
			})

			// Read the whole file and list the files, checking each block.
			for range 4 {
				wg.Go(func() {
					checkConcurrentReads(ctx, t, dev, size)
				})
			}
			wg.Wait()
		})
	}
}

// checkConcurrentReads reads the file concurrently with writers, requiring
// every block to be uniform and the listed size to stay the file's length.
func checkConcurrentReads(ctx context.Context, t *testing.T, dev Device, size int64) {
	t.Helper()
	buf := make([]byte, size)
	for range concRounds {
		// Read the file in one call.
		if err := dev.Read(ctx, []Read{{Name: "f", Data: buf}}); err != nil {
			t.Error(err)
			return
		}
		for b := range concBlocks {
			block := buf[b*concBlockSize : (b+1)*concBlockSize]
			if !bytes.Equal(block, bytes.Repeat(block[:1], concBlockSize)) {
				t.Errorf("block %d is torn: %v", b, block[:8])
				return
			}
		}

		// List the files and require the one file at its length.
		files, err := dev.List(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		if len(files) != 1 || files[0].Name != "f" || files[0].Size != size {
			t.Errorf("List = %v; want f at %d", files, size)
			return
		}
	}
}

// TestDirConcurrentColdReads reopens a Dir so no file handle is cached, then
// reads two files from many goroutines at once while a third goroutine removes
// and rewrites one of them. Every first read opens its file under the
// exclusive lock while other reads hold the shared lock, so a read that
// mutated the handle table under the shared lock races here.
func TestDirConcurrentColdReads(t *testing.T) {
	// Write two files.
	ctx := t.Context()
	root := t.TempDir()
	first, err := OpenDir(root)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{'x'}, 128)
	writes := []Write{{Name: "a", Data: data}, {Name: "b", Data: data}}
	if err := first.Write(ctx, writes, true); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen the directory with an empty handle cache.
	d, err := OpenDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// Read both files in one call from many goroutines.
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 50 {
				a, b := make([]byte, 128), make([]byte, 128)
				err := d.Read(ctx, []Read{{Name: "a", Data: a}, {Name: "b", Data: b}})
				if errors.Is(err, ErrShortRead) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				if !bytes.Equal(a, data) || !bytes.Equal(b, data) {
					t.Error("a cold read returned wrong bytes")
					return
				}
			}
		})
	}

	// Remove and rewrite b, so a read of it meets a missing and a closed file.
	wg.Go(func() {
		for range 20 {
			if err := d.Remove(ctx, []string{"b"}); err != nil {
				t.Error(err)
				return
			}
			if err := d.Write(ctx, []Write{{Name: "b", Data: data}}, false); err != nil {
				t.Error(err)
				return
			}
		}
	})
	wg.Wait()
}

// TestDirConcurrentFirstReads opens a fresh Dir many times and releases many
// readers of the same two files at once, so each round's first reads meet an
// empty handle cache together. It fails under the race detector if a read
// fills the handle table while holding only the shared lock.
func TestDirConcurrentFirstReads(t *testing.T) {
	// Write two files that every round reads.
	ctx := t.Context()
	root := t.TempDir()
	seed, err := OpenDir(root)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{'y'}, 64)
	if err := seed.Write(ctx, []Write{{Name: "a", Data: data}, {Name: "b", Data: data}}, true); err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}

	// Release the readers of each fresh directory together.
	for range 30 {
		d, err := OpenDir(root)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				<-start
				buf := make([]byte, 64)
				if err := d.Read(ctx, []Read{{Name: "a", Data: buf}, {Name: "b", Data: buf}}); err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		wg.Wait()
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
