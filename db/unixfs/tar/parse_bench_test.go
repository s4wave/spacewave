package unixfs_tar

import (
	"archive/tar"
	"bytes"
	"fmt"
	"testing"
)

func BenchmarkParseTar128(b *testing.B) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	payload := []byte("hello world")
	for i := range 128 {
		name := fmt.Sprintf("pkg/sub%02d/file%03d.txt", i%8, 127-i)
		if err := tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(payload)),
			Typeflag: tar.TypeReg,
		}); err != nil {
			b.Fatal(err)
		}
		if _, err := tw.Write(payload); err != nil {
			b.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		b.Fatal(err)
	}
	raw := buf.Bytes()
	size := int64(len(raw))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		root, err := parseTar(bytes.NewReader(raw), size)
		if err != nil || len(root.children) == 0 {
			b.Fatalf("parseTar: err=%v", err)
		}
	}
}
