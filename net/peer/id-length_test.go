package peer

import (
	"strconv"
	"strings"
	"testing"
)

// TestIDB58DecodeRejectsLongInput checks that an oversized peer ID is refused
// even if it is well formed, since base58 decoding takes time quadratic in its
// length.
func TestIDB58DecodeRejectsLongInput(t *testing.T) {
	long := IDB58Encode(ID(encodeMultihash(mhIdentity, make([]byte, 200))))
	if _, err := IDB58Decode(long); err == nil {
		t.Fatalf("a %d character peer ID was accepted", len(long))
	}
}

// BenchmarkIDB58DecodeLong measures refusing an oversized peer ID.
func BenchmarkIDB58DecodeLong(b *testing.B) {
	for _, n := range []int{2_000, 20_000} {
		b.Run("len="+strconv.Itoa(n), func(b *testing.B) {
			s := strings.Repeat("z", n)
			for b.Loop() {
				if _, err := IDB58Decode(s); err == nil {
					b.Fatal("decoded an oversized peer ID")
				}
			}
		})
	}
}
