//go:build darwin || linux || windows

package s4db

import (
	"errors"
	"os"
	"testing"
)

// TestPointBlockReuse checks the lifetime of verified background reads.
func TestPointBlockReuse(t *testing.T) {
	// Put two different blocks at adjacent offsets.
	f, err := os.CreateTemp(t.TempDir(), "points")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("goodoops"); err != nil {
		t.Fatal(err)
	}
	rc := &readCounter{storage: &osFile{File: f}}
	rr := &runReader{src: &runs{s: rc, cache: newBlockCache(1 << 20)}}
	at := ref{n: 4, crc: checksum([]byte("good"))}
	sc := borrowScratch()
	defer returnScratch(sc)

	// Repeated lookups read once. A different reader must read again.
	check := func(reader *runReader, reads int64) {
		t.Helper()
		b, err := reader.pointBlock(at, sc)
		if err != nil || string(b) != "good" || rc.reads.Load() != reads {
			t.Fatalf("got %q, %v after %d reads, want good after %d", b, err, rc.reads.Load(), reads)
		}
	}
	check(rr, 1)
	check(rr, 1)
	other := *rr
	check(&other, 2)

	// A checksum failure overwrites scratch. Retry the previous reference.
	bad := at
	bad.off = 4
	if _, err := other.pointBlock(bad, sc); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("bad checksum returned %v", err)
	}
	check(&other, 4)

	// A shared hit must not lend its bytes to the next failed file read.
	shared := []byte("good")
	rr.src.cache.put(cacheKey{}, shared)
	check(rr, 4)
	if _, err := rr.pointBlock(bad, sc); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("bad checksum after shared hit returned %v", err)
	}
	if string(shared) != "good" {
		t.Fatalf("overwrote cached block with %q", shared)
	}
}

// BenchmarkDataBlockFind measures point lookups inside a 16 KiB prefix-compressed
// data block with realistic 64-byte keys sharing a common prefix.
func BenchmarkDataBlockFind(b *testing.B) {
	// Build a full data block with 256 sorted keys.
	var bb blockBuilder
	keys := make([][]byte, 256)
	for i := range keys {
		k := make([]byte, 64)
		copy(k, "space/0123456789abcdef0123456789abcdef/objects/item-")
		k[52] = byte('0' + (i/100)%10)
		k[53] = byte('0' + (i/10)%10)
		k[54] = byte('0' + i%10)
		keys[i] = k
		bb.add(k, value{kind: valueInline, inline: []byte("value-payload-0123456789")})
	}
	blk, err := decodeBlock(bb.finish())
	if err != nil {
		b.Fatal(err)
	}

	// Benchmark point lookups across all keys in the block.
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		if _, ok := blk.find(keys[i&(len(keys)-1)]); !ok {
			b.Fatal("key not found")
		}
		i++
	}
}
