package kvtx

import (
	"bytes"
	"testing"
)

var prefixSuccSink []byte

func TestPrefixSuccessorEdgeCases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in     []byte
		want   []byte
		wantOK bool
	}{
		{in: nil, wantOK: false},
		{in: []byte{}, wantOK: false},
		{in: []byte{0xff, 0xff, 0xff}, wantOK: false},
		{in: []byte("abc"), want: []byte("abd"), wantOK: true},
		{in: []byte{'a', 0xff, 0xff}, want: []byte{'b'}, wantOK: true},
	}
	for _, tc := range cases {
		got, ok := PrefixSuccessor(tc.in)
		if ok != tc.wantOK || !bytes.Equal(got, tc.want) {
			t.Fatalf("PrefixSuccessor(%x) = (%x, %v), want (%x, %v)", tc.in, got, ok, tc.want, tc.wantOK)
		}
	}
}

func BenchmarkPrefixSuccessor(b *testing.B) {
	b.Run("all_ff_no_successor", func(b *testing.B) {
		p := bytes.Repeat([]byte{0xff}, 32)
		b.ReportAllocs()
		for b.Loop() {
			got, _ := PrefixSuccessor(p)
			prefixSuccSink = got
		}
	})
	b.Run("trailing_ff", func(b *testing.B) {
		p := append([]byte("space/bucket/"), bytes.Repeat([]byte{0xff}, 32)...)
		b.ReportAllocs()
		for b.Loop() {
			got, _ := PrefixSuccessor(p)
			prefixSuccSink = got
		}
	})
	b.Run("normal", func(b *testing.B) {
		p := []byte("space/bucket/object-prefix/")
		b.ReportAllocs()
		for b.Loop() {
			got, _ := PrefixSuccessor(p)
			prefixSuccSink = got
		}
	})
}
