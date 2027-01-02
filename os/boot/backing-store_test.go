//go:build linux

package boot

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReadSysMBRPartitionBounds verifies that readSysMBRPartition accepts
// primary MBR partition numbers 1..4 and rejects absent, zero, extended, and
// overflowing values before narrowing to int32.
func TestReadSysMBRPartitionBounds(t *testing.T) {
	// Treat a missing sysfs partition file as absent without error.
	dir := t.TempDir()
	got, ok, err := readSysMBRPartition(filepath.Join(dir, "missing"))
	if err != nil || ok || got != 0 {
		t.Fatalf("missing: got (%d, %v, %v), want (0, false, nil)", got, ok, err)
	}

	// Accept valid primary MBR partition numbers 1..4.
	validCases := []struct {
		raw  string
		want int32
	}{
		{raw: "1\n", want: 1},
		{raw: "2\n", want: 2},
		{raw: "3\n", want: 3},
		{raw: "4\n", want: 4},
	}
	for _, tc := range validCases {
		p := filepath.Join(dir, "valid-"+tc.raw[:1])
		if err := os.WriteFile(p, []byte(tc.raw), 0o600); err != nil {
			t.Fatal(err)
		}
		got, ok, err := readSysMBRPartition(p)
		if err != nil || !ok || got != tc.want {
			t.Fatalf("raw %q: got (%d, %v, %v), want (%d, true, nil)", tc.raw, got, ok, err, tc.want)
		}
	}

	// Reject out-of-range partition numbers, including values that wrap to 1..4 in 32-bit int.
	outOfRange := []string{"0\n", "5\n", "2147483648\n", "4294967298\n", "18446744073709551615\n"}
	for i, raw := range outOfRange {
		p := filepath.Join(dir, "oor-"+string(rune('a'+i)))
		if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		got, ok, err := readSysMBRPartition(p)
		if err != nil || ok || got != 0 {
			t.Fatalf("raw %q: got (%d, %v, %v), want (0, false, nil)", raw, got, ok, err)
		}
	}

	// Surface parse errors for non-numeric sysfs content.
	badPath := filepath.Join(dir, "bad")
	if err := os.WriteFile(badPath, []byte("not-a-number\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readSysMBRPartition(badPath); err == nil {
		t.Fatal("expected parse error for non-numeric partition file")
	}
}
