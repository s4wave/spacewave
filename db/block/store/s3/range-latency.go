package block_store_s3

import (
	"slices"
	"sync/atomic"
	"time"
)

// RangeLatencyBuckets are the upper bounds, in seconds, of a RangeLatency's
// buckets.
var RangeLatencyBuckets = [...]float64{0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// RangeLatency is a histogram of bucket range read times.
type RangeLatency struct {
	// Counts counts the reads in each bucket: Counts[i] those slower than
	// the bound before RangeLatencyBuckets[i] and at most it, and the last
	// those slower than every bound.
	Counts [len(RangeLatencyBuckets) + 1]uint64
	// Seconds is the reads' total time.
	Seconds float64
}

// rangeLatency is the running count of a RangeLatency.
type rangeLatency struct {
	counts [len(RangeLatencyBuckets) + 1]atomic.Uint64
	nanos  atomic.Uint64
}

// observe counts one read that started at start.
func (l *rangeLatency) observe(start time.Time) {
	d := time.Since(start)
	i, _ := slices.BinarySearch(RangeLatencyBuckets[:], d.Seconds())
	l.counts[i].Add(1)
	l.nanos.Add(uint64(max(d, 0))) //nolint:gosec // d is not negative.
}

// snapshot returns the histogram's counts so far.
func (l *rangeLatency) snapshot() RangeLatency {
	var out RangeLatency
	for i := range l.counts {
		out.Counts[i] = l.counts[i].Load()
	}
	out.Seconds = time.Duration(l.nanos.Load()).Seconds() //nolint:gosec // the sum stays far below the overflow.
	return out
}
