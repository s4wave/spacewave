package packahead

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/pkg/errors"
)

// TestScanRecordsBounds checks ScanRecords reads whole records, stops before a
// torn tail without an error, and fails on a whole record past maxBytes
// instead of reporting it as unread tail bytes.
func TestScanRecordsBounds(t *testing.T) {
	// Write a batch of one small block, then a batch of forty, whose record
	// is far longer than its values.
	ctx := t.Context()
	dir := t.TempDir()
	l, err := Open(ctx, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	first := []Block{testBlock(t, 0, 64)}
	var second []Block
	for i := range 40 {
		second = append(second, testBlock(t, i+1, 64))
	}
	for _, batch := range [][]Block{first, second} {
		if err := l.Append(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()

	// Find where the first batch ends.
	data, err := os.ReadFile(filepath.Join(dir, openName(1)))
	if err != nil {
		t.Fatal(err)
	}
	_, firstEnd, err := decodeBatch(data, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Measure the second batch's record, which excludes its values.
	recLen := int64(recordHeaderLen) + int64(binary.LittleEndian.Uint32(data[firstEnd+4:])) + recordTrailerLen
	secondLen := int64(len(data)) - firstEnd

	// Scan the pack as written: every value is read and the scan ends at the end.
	scan := func(data []byte, maxBytes int64) (int, int64, error) {
		var values int
		end, err := ScanRecords(ctx, bytes.NewReader(data), int64(len(data)), maxBytes, func(_, _ []byte) error {
			values++
			return nil
		})
		return values, end, err
	}
	if values, end, err := scan(data, 1<<20); err != nil || values != 41 || end != int64(len(data)) {
		t.Fatalf("whole pack = %d values to %d, %v; want 41 to %d", values, end, err, len(data))
	}

	// A record cut short is a torn tail: the scan stops before it, no error.
	torn := data[:firstEnd+secondLen/2]
	if values, end, err := scan(torn, 1<<20); err != nil || values != 1 || end != firstEnd {
		t.Fatalf("torn tail = %d values to %d, %v; want 1 to %d", values, end, err, firstEnd)
	}

	// A whole record larger than maxBytes is an error, not a torn tail, and
	// the records before it are still passed to fn.
	values, end, err := scan(data, recLen-1)
	if !errors.Is(err, ErrRecordTooLarge) {
		t.Fatalf("oversized record error = %v; want ErrRecordTooLarge", err)
	}
	if values != 1 || end != firstEnd {
		t.Fatalf("oversized record = %d values to %d; want 1 to %d", values, end, firstEnd)
	}

	// A record exactly maxBytes long is read.
	if values, end, err := scan(data, recLen); err != nil || values != 41 || end != int64(len(data)) {
		t.Fatalf("record at the bound = %d values to %d, %v", values, end, err)
	}
}

// TestScanRecordsFullReadWithEOF checks that the last value of a pack log is
// read from a reader that reports the end of the file with it. A recovery scan
// that took the io.EOF for damage would leave the last batch behind.
func TestScanRecordsFullReadWithEOF(t *testing.T) {
	// Write a pack log of one batch, whose last value ends the file.
	ctx := t.Context()
	dir := t.TempDir()
	l, err := Open(ctx, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(ctx, []Block{testBlock(t, 0, 64), testBlock(t, 1, 64)}); err != nil {
		t.Fatal(err)
	}
	l.Close()
	data, err := os.ReadFile(filepath.Join(dir, openName(1)))
	if err != nil {
		t.Fatal(err)
	}

	// Both values are read, to the end of the file.
	var values int
	end, err := ScanRecords(ctx, eofReaderAt(data), int64(len(data)), 1<<20, func(_, _ []byte) error {
		values++
		return nil
	})
	if err != nil || values != 2 || end != int64(len(data)) {
		t.Fatalf("scan = %d values to %d, %v; want 2 to %d", values, end, err, len(data))
	}
}
