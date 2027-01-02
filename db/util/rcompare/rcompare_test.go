package rcompare

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"
)

// TestCompareReadersEqual checks that only the contents decide, however each
// reader splits them between reads.
func TestCompareReadersEqual(t *testing.T) {
	// Span several comparison blocks, ending inside one.
	data := bytes.Repeat([]byte("0123456789abcde"), 5000)
	changed := bytes.Clone(data)
	changed[len(changed)-1]++

	// Compare the contents with an equal, a changed and a shorter reader.
	for _, tc := range []struct {
		name  string
		other io.Reader
		equal bool
	}{
		{"same reads", bytes.NewReader(data), true},
		{"half reads", iotest.HalfReader(bytes.NewReader(data)), true},
		{"byte reads", iotest.OneByteReader(bytes.NewReader(data)), true},
		{"end with data", iotest.DataErrReader(bytes.NewReader(data)), true},
		{"changed end", iotest.HalfReader(bytes.NewReader(changed)), false},
		{"shorter", bytes.NewReader(data[:len(data)-1]), false},
		{"empty", bytes.NewReader(nil), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			equal, err := CompareReadersEqual(bytes.NewReader(data), tc.other)
			if err != nil || equal != tc.equal {
				t.Fatalf("equal = %v, %v, want %v", equal, err, tc.equal)
			}
		})
	}
}

// TestCompareReadersEqualReportsCutReader checks that a reader that breaks off
// is an error, even where its contents so far match.
func TestCompareReadersEqualReportsCutReader(t *testing.T) {
	for _, cut := range []error{io.ErrUnexpectedEOF, errors.New("read failed")} {
		broken := io.MultiReader(bytes.NewReader([]byte("abc")), iotest.ErrReader(cut))
		if equal, err := CompareReadersEqual(bytes.NewReader([]byte("abc")), broken); equal || !errors.Is(err, cut) {
			t.Fatalf("equal = %v, %v, want %v", equal, err, cut)
		}
	}
}
