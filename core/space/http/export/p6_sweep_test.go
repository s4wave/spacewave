package space_http_export

import (
	"bytes"
	"compress/zlib"
	"testing"
)

func TestReadCompressedRejectsDecompressionBomb(t *testing.T) {
	// Compress 2 MiB of zeros into a small zlib stream.
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	chunk := make([]byte, 64*1024)
	for range 32 {
		if _, err := zw.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	// readCompressed must bound decompressed size instead of reading unbounded bytes.
	data, err := readCompressed(zlib.NewReader(bytes.NewReader(compressed.Bytes())))
	if err == nil {
		t.Fatalf("expected error for oversized compressed payload, got %d bytes", len(data))
	}
}
