package bloom

import (
	"math"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block/bitset"
)

// TestBloom tests the bloom block end to end.
func TestBloom(t *testing.T) {
	// Define the bloom filter capacity and expected hash count.
	n := uint(512)
	fpRate := float64(0.1)
	k := uint(4)

	// Populate the bloom filter with deterministic message keys.
	bl := NewFilter(n, fpRate)
	var datas [][]byte
	for i := range 1000 {
		msgData := append([]byte("hello world #"), strconv.Itoa(i)...)
		bl.Add(msgData)
		datas = append(
			datas,
			msgData,
		)
	}

	// Verify the bloom filter shape and every inserted message key.
	checkFilter := func(b *Filter) {
		if blk := b.K(); blk != k {
			t.Fatalf("expected k %v but got %v", k, blk)
		}
		for i, data := range datas {
			if !b.Test(data) {
				t.Fatalf("index %d: Test returned false", i)
			}
		}
	}
	checkFilter(bl)

	// Encode the populated bloom filter as a block.
	dataBlk := NewBloom(bl)
	md, err := dataBlk.MarshalVT()
	if err != nil {
		t.Fatal(err.Error())
	}
	t.Logf("bloom filter size %v encoded to %v bytes", n, len(md))

	// Decode the serialized bloom block into a fresh object.
	outBlk := NewBloomBlock().(*BloomFilter)
	err = outBlk.UnmarshalVT(md)
	if err != nil {
		t.Fatal(err.Error())
	}

	// Verify the decoded filter retains the inserted message keys.
	bf := outBlk.ToBloomFilter()
	checkFilter(bf)
}

// TestBloomConsistent is a set of checks to ensure that optimalM and
// optimalK calculations are the same between releases.
func TestBloomConsistent(t *testing.T) {
	// Check bloom filter sizing against the established capacity vectors.
	check := func(n uint, fpRate float64, expectedK, expectedM uint) {
		// Calculate and report the bloom filter size for the input capacity.
		f := NewFilter(n, fpRate)
		m, k := f.Cap(), f.K()
		t.Logf(
			"OptimalM(n = %v, fpRate = %v) => %v (%v bytes)\n",
			n,
			fpRate,
			m,
			uint(float32(m)/8),
		)

		// Verify the calculated bloom filter shape matches the vector.
		t.Logf("OptimalK(%v) => %v", fpRate, k)
		if k != expectedK {
			t.Fatalf("expected k %v but got %v", expectedK, k)
		}
		if m != expectedM {
			t.Fatalf("expected m %v but got %v", expectedM, m)
		}
	}

	// n=64, 10%, k=4, 38 bytes
	check(64, 0.1, 4, 307)

	// n=128, 10%, k=4, 76 bytes
	check(128, 0.1, 4, 614)

	// n=256, 10%, k=4, 153 bytes
	check(256, 0.1, 4, 1227)

	// n=512, 10%, k=4, 306 bytes
	check(512, 0.1, 4, 2454)

	// n=2048, 10%, k=4, 1227 bytes
	check(2048, 0.1, 4, 9816)

	// n=4096, 10%, k=4, 2453 bytes
	check(4096, 0.1, 4, 19631)

	// n=100,000, 10%, k=4, 59,906 bytes
	check(100000, 0.1, 4, 479253)

	// n=1,000,000, 40%, k=4, 238392 bytes
	check(1000000, 0.4, 2, 1907140)
}

// TestFromInconsistent checks that From refuses words holding fewer bits than
// the filter's size, which a lookup would index past.
func TestFromInconsistent(t *testing.T) {
	if f, err := From(make([]uint64, 2), 129, 3); err != ErrInconsistentBloom || f != nil {
		t.Fatalf("From(2 words, m=129) = %v, %v", f, err)
	}
	if f, err := From(make([]uint64, 2), 128, 3); err != nil || f == nil {
		t.Fatalf("From(2 words, m=128) = %v, %v", f, err)
	}
	b := &BloomFilter{K: 3, M: 64 * 1024, BitSet: &bitset.BitSet{Set: []uint64{1}}}
	if f := b.ToBloomFilter(); f != nil {
		t.Fatal("ToBloomFilter returned an inconsistent filter")
	}
}

// TestBloomMarshalUnwrittenWords checks that a filter of any size encodes and
// decodes. Keys leave some words of its bit set unwritten, and the zero of such
// a word has to be a 64-bit integer under GoScript too.
func TestBloomMarshalUnwrittenWords(t *testing.T) {
	for n := range 600 {
		// Fill a filter with one key per expected entry.
		bf := NewFilter(uint(n), 0.008)
		for i := range n {
			bf.Add([]byte("key-" + strconv.Itoa(i)))
		}

		// Encode it, and decode the same bits.
		data, err := NewBloom(bf).MarshalVT()
		if err != nil {
			t.Fatalf("marshal a filter of %d keys: %v", n, err)
		}
		var decoded BloomFilter
		if err := decoded.UnmarshalVT(data); err != nil {
			t.Fatalf("unmarshal a filter of %d keys: %v", n, err)
		}
		if !decoded.EqualVT(NewBloom(bf)) {
			t.Fatalf("a filter of %d keys changed when it was decoded", n)
		}
	}
}

// TestFromTooManyHashes checks that a stored filter cannot make one lookup run
// billions of hash functions, and reads as no filter.
func TestFromTooManyHashes(t *testing.T) {
	if f, err := From(make([]uint64, 1), 64, maxHashes+1); err != ErrTooManyHashes || f != nil {
		t.Fatalf("From(k=%d) = %v, %v", maxHashes+1, f, err)
	}
	if f, err := From(make([]uint64, 1), 64, maxHashes); err != nil || f == nil {
		t.Fatalf("From(k=%d) = %v, %v", maxHashes, f, err)
	}
	b := &BloomFilter{K: math.MaxUint32, M: 64, BitSet: &bitset.BitSet{Set: []uint64{math.MaxUint64}}}
	if f := b.ToBloomFilter(); f != nil {
		t.Fatal("ToBloomFilter returned a filter of 2^32-1 hash functions")
	}
}

// TestNewFilterSizeSurvivesEncoding checks that a filter never outgrows the
// sizes its block can hold, since a lookup at a truncated size misses keys.
func TestNewFilterSizeSurvivesEncoding(t *testing.T) {
	// A very low rate asks for more hash functions than a filter may have.
	low := NewFilter(1, 1e-300)
	if low.K() != maxHashes {
		t.Fatalf("k = %d, want %d", low.K(), maxHashes)
	}
	low.AddString("key")
	if f, err := NewBloom(low).ParseFilter(); err != nil || !f.TestString("key") {
		t.Fatalf("decoded filter = %v, %v; want one that holds the key", f, err)
	}

	// A filter for 2^32 entries would need more than 2^32 bits.
	if testing.Short() {
		t.Skip("allocates a 512 MiB filter")
	}
	big := NewFilter(1<<32, 0.1)
	if big.Cap() != math.MaxUint32 {
		t.Fatalf("m = %d, want %d", big.Cap(), uint(math.MaxUint32))
	}
	if block := NewBloom(big); uint(block.GetM()) != big.Cap() {
		t.Fatalf("encoded m = %d, want %d", block.GetM(), big.Cap())
	}
}
