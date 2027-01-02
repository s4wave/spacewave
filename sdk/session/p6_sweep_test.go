package s4wave_session

import (
	"bytes"
	"testing"

	b58 "github.com/mr-tron/base58/base58"
)

func TestDecodeLocalPairingRejectsDecompressionBomb(t *testing.T) {
	// Compress 1 MiB of zeros into a tiny base58 DEFLATE bomb.
	raw := bytes.Repeat([]byte("A"), 1<<20)
	compressed, err := compressLocalPairingPayload(raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded := b58.Encode(compressed)

	decoded, err := decompressLocalPairingPayload(compressed)
	if err == nil {
		t.Fatalf("decompressLocalPairingPayload expanded %d bytes without bound", len(decoded))
	}
	if _, err := DecodeLocalPairingOffer(encoded); err == nil {
		t.Fatal("DecodeLocalPairingOffer accepted oversized compressed payload")
	}
}
