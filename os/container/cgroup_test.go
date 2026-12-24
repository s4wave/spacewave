package os_container

import (
	"math"
	"testing"
)

// TestCPUMax verifies milli-CPU converts to a cpu.max quota and period, and
// never to a quota the kernel refuses, however large the request.
func TestCPUMax(t *testing.T) {
	for milli, want := range map[uint64]string{
		1:     "1000 100000",
		250:   "25000 100000",
		1000:  "100000 100000",
		12000: "1200000 100000",

		math.MaxUint64/100 + 1: "17592186044400 100000",
		math.MaxUint64:         "17592186044400 100000",
	} {
		if got := cpuMax(milli); got != want {
			t.Errorf("cpuMax(%d) = %q, want %q", milli, got, want)
		}
	}
}
