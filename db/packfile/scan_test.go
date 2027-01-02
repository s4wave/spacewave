package packfile

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"

	"github.com/aperturerobotics/go-kvfile"
	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/pkg/errors"
)

// buildPack returns a packfile of values followed by an index of entries in the
// order given, which a writer would sort and check, and the length of its tail.
func buildPack(t testing.TB, values []byte, entries ...*kvfile.IndexEntry) ([]byte, int) {
	// Append each entry with the varint of its length, as go-kvfile does.
	t.Helper()
	pack := bytes.Clone(values)
	positions := make([]uint64, 0, len(entries))
	for _, entry := range entries {
		data, err := entry.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		pack = append(pack, data...)
		positions = append(positions, uint64(len(pack)))
		pack = protobuf_go_lite.AppendVarint(pack, uint64(len(data)))
	}

	// Append the position of each varint, then the entry count.
	for _, pos := range append(positions, uint64(len(entries))) {
		for i := range 8 {
			pack = append(pack, byte(pos>>(8*i)))
		}
	}
	return pack, len(pack) - len(values)
}

// packEntry returns an index entry of size bytes at off.
func packEntry(key string, off, size uint64) *kvfile.IndexEntry {
	return &kvfile.IndexEntry{Key: []byte(key), Offset: off, Size: size}
}

// scanCounted scans pack and returns the keys and the value bytes passed on.
func scanCounted(ctx context.Context, ra io.ReaderAt, size uint64) (keys []string, read uint64, err error) {
	err = ScanPack(ctx, ra, size, size, func(key, value []byte) error {
		keys = append(keys, string(key))
		read += uint64(len(value))
		return nil
	})
	return keys, read, err
}

// TestScanPackRefusesDamagedIndex checks that a scan refuses each index no
// writer makes, and never reads more value bytes than the packfile holds.
func TestScanPackRefusesDamagedIndex(t *testing.T) {
	// Name the same value under many keys, so a small pack names many bytes.
	values := bytes.Repeat([]byte("v"), 4096)
	var amplified []*kvfile.IndexEntry
	for i := range 64 {
		amplified = append(amplified, packEntry(fmt.Sprintf("key-%02d", i), 0, 4096))
	}

	// Scan each damaged pack.
	for _, tc := range []struct {
		name    string
		entries []*kvfile.IndexEntry
		want    string
	}{
		{"same value named often", amplified, "overlap"},
		{"partial overlap", []*kvfile.IndexEntry{packEntry("a", 0, 3000), packEntry("b", 1000, 3000)}, "overlap"},
		{"value in index", []*kvfile.IndexEntry{packEntry("a", 4000, 200)}, "exceeds its bounds"},
		{"offset overflow", []*kvfile.IndexEntry{packEntry("a", 10, math.MaxUint64-5)}, "exceeds its bounds"},
		{"keys out of order", []*kvfile.IndexEntry{packEntry("b", 0, 10), packEntry("a", 10, 10)}, "out of key order"},
		{"duplicate key", []*kvfile.IndexEntry{packEntry("a", 0, 10), packEntry("a", 10, 10)}, "out of key order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The scan fails for the reason the case names.
			pack, _ := buildPack(t, values, tc.entries...)
			_, read, err := scanCounted(t.Context(), bytes.NewReader(pack), uint64(len(pack)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("scan error = %v, want %q", err, tc.want)
			}
			if read > uint64(len(pack)) {
				t.Fatalf("scan read %d value bytes of a %d byte pack", read, len(pack))
			}

			// Reading the index alone fails too.
			if _, err := ReadIndex(bytes.NewReader(pack), uint64(len(pack))); err == nil {
				t.Fatal("ReadIndex accepted the damaged index")
			}
		})
	}
}

// TestScanPackKeepsValidPacks checks that values in any order, with gaps
// between them or of no bytes, still scan.
func TestScanPackKeepsValidPacks(t *testing.T) {
	// Fill the value region exactly, out of key order, with an empty value.
	values := bytes.Repeat([]byte("v"), 100)
	full, _ := buildPack(t, values, packEntry("a", 60, 40), packEntry("b", 0, 60), packEntry("c", 100, 0))
	keys, read, err := scanCounted(t.Context(), bytes.NewReader(full), uint64(len(full)))
	if err != nil || len(keys) != 3 || read != 100 {
		t.Fatalf("full pack = %v, %d bytes, %v", keys, read, err)
	}

	// Leave gaps, as the batch records of a finalized pack log do.
	gaps, _ := buildPack(t, values, packEntry("a", 10, 20), packEntry("b", 50, 20))
	keys, read, err = scanCounted(t.Context(), bytes.NewReader(gaps), uint64(len(gaps)))
	if err != nil || len(keys) != 2 || read != 40 {
		t.Fatalf("pack with gaps = %v, %d bytes, %v", keys, read, err)
	}

	// A pack of no blocks still has its trailer.
	empty, _ := buildPack(t, nil)
	keys, _, err = scanCounted(t.Context(), bytes.NewReader(empty), uint64(len(empty)))
	if err != nil || len(keys) != 0 {
		t.Fatalf("pack of no blocks = %v, %v", keys, err)
	}
}

// TestNoBytesIsNotAnEmptyPack checks that a packfile of no bytes is refused
// rather than read as one that holds no blocks.
func TestNoBytesIsNotAnEmptyPack(t *testing.T) {
	if _, err := ReadIndex(bytes.NewReader(nil), 0); !errors.Is(err, ErrNoTrailer) {
		t.Fatalf("ReadIndex = %v, want ErrNoTrailer", err)
	}
	if err := ScanIndexTail(nil, 0, nil); !errors.Is(err, ErrNoTrailer) {
		t.Fatalf("ScanIndexTail = %v, want ErrNoTrailer", err)
	}
	if _, _, err := scanCounted(t.Context(), bytes.NewReader(nil), 0); !errors.Is(err, ErrNoTrailer) {
		t.Fatalf("ScanPack = %v, want ErrNoTrailer", err)
	}
}

// TestReadIndexTailBoundsDamagedTrailer checks that a trailer of one entry that
// places the index at the start of a large packfile does not make a reader
// fetch the whole packfile.
func TestReadIndexTailBoundsDamagedTrailer(t *testing.T) {
	// Put the one index entry first and the values after it.
	entry, _ := buildPack(t, nil, packEntry("a", 0, 0))
	head := entry[:len(entry)-16]
	pack := append(bytes.Clone(head), make([]byte, 8<<20)...)
	pack = append(pack, entry[len(entry)-16:]...)

	// Count the bytes one tail read fetches.
	var read int
	_, err := ReadIndexTail(t.Context(), uint64(len(pack)), 4096, func(_ context.Context, off int64, length int) ([]byte, error) {
		read += length
		return pack[off : off+int64(length)], nil
	})
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("error = %v, want a tail too long for its count", err)
	}
	if read > 64<<10 {
		t.Fatalf("read %d bytes before refusing the trailer", read)
	}
}

// eofReaderAt returns io.EOF with a full read that ends at the end of the data,
// which io.ReaderAt allows.
type eofReaderAt struct {
	data []byte
}

// ReadAt reads len(p) bytes at off.
func (r eofReaderAt) ReadAt(p []byte, off int64) (int, error) {
	n := copy(p, r.data[off:])
	if int(off)+n == len(r.data) {
		return n, io.EOF
	}
	return n, nil
}

// shortReaderAt returns one byte less than asked for values, without an error.
type shortReaderAt struct {
	*bytes.Reader
	valuesEnd int64
}

// ReadAt reads at most len(p) bytes at off.
func (r shortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off+int64(len(p)) <= r.valuesEnd {
		return r.Reader.ReadAt(p[:len(p)-1], off)
	}
	return r.Reader.ReadAt(p, off)
}

// TestScanPackReaderAtContract checks the reads io.ReaderAt allows and refuses.
func TestScanPackReaderAtContract(t *testing.T) {
	// A full read with io.EOF is whole.
	values := bytes.Repeat([]byte("v"), 100)
	pack, _ := buildPack(t, values, packEntry("a", 0, 100))
	keys, _, err := scanCounted(t.Context(), eofReaderAt{pack}, uint64(len(pack)))
	if err != nil || len(keys) != 1 {
		t.Fatalf("scan = %v, %v", keys, err)
	}

	// A short read never passes on the bytes it did not read.
	keys, _, err = scanCounted(t.Context(), shortReaderAt{bytes.NewReader(pack), 100}, uint64(len(pack)))
	if !errors.Is(err, io.ErrUnexpectedEOF) || len(keys) != 0 {
		t.Fatalf("short scan = %v, %v; want io.ErrUnexpectedEOF", keys, err)
	}
}

// BenchmarkScanIndexTail measures the scan of an index of n entries.
func BenchmarkScanIndexTail(b *testing.B) {
	for _, n := range []int{10_000, 100_000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			// Build an index of n entries of 32 byte keys.
			entries := make([]*kvfile.IndexEntry, n)
			for i := range entries {
				entries[i] = packEntry(fmt.Sprintf("%032d", i), uint64(i), 1)
			}
			pack, tail := buildPack(b, make([]byte, n), entries...)

			// Scan it.
			b.ReportAllocs()
			for b.Loop() {
				var count int
				err := ScanIndexTail(pack[len(pack)-tail:], uint64(len(pack)), func(*kvfile.IndexEntry) error {
					count++
					return nil
				})
				if err != nil || count != n {
					b.Fatalf("scanned %d entries: %v", count, err)
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N)/float64(n), "ns/entry")
		})
	}
}
