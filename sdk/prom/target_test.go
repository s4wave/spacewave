package s4wave_prom_test

import (
	"math"
	"testing"
	"time"

	s4wave_prom "github.com/s4wave/spacewave/sdk/prom"
)

// TestRetentionStaysPositive checks that a retention longer than a Duration
// holds keeps samples for the longest Duration rather than a wrapped one.
func TestRetentionStaysPositive(t *testing.T) {
	const longest = uint64(math.MaxInt64 / time.Millisecond)
	for _, ms := range []uint64{1, longest, longest + 1, math.MaxUint64} {
		got := (&s4wave_prom.TargetMeta{RetentionMs: ms}).Retention()
		if want := min(ms, longest); got <= 0 || uint64(got/time.Millisecond) != want {
			t.Errorf("retention of %d ms is %v, want %d ms", ms, got, want)
		}
	}
}
