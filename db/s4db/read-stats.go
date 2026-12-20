package s4db

import "sync/atomic"

// readCounters counts the reads of every DB in the process that leave the
// block cache alone: data blocks read into a background pass's scratch, and
// out-of-line values, which have no cache. Each counter changes once per
// such read, never on a cache hit.
var readCounters struct {
	// bypassReads and bypassBytes count data blocks read into scratch.
	bypassReads, bypassBytes atomic.Uint64
	// valueReads and valueBytes count out-of-line value reads.
	valueReads, valueBytes atomic.Uint64
}

// ReadStats counts the process's s4db reads that leave the block cache alone,
// since the process started.
type ReadStats struct {
	// BypassReads counts data blocks a background pass read around the cache
	// into its scratch buffer.
	BypassReads uint64
	// BypassBytes is the bytes of those reads.
	BypassBytes uint64
	// ValueReads counts out-of-line values read from the file. Each read
	// allocates its bytes, and no cache holds them.
	ValueReads uint64
	// ValueBytes is the bytes of those reads.
	ValueBytes uint64
}

// ProcessReadStats returns the read counters of every DB in the process.
func ProcessReadStats() ReadStats {
	return ReadStats{
		BypassReads: readCounters.bypassReads.Load(),
		BypassBytes: readCounters.bypassBytes.Load(),
		ValueReads:  readCounters.valueReads.Load(),
		ValueBytes:  readCounters.valueBytes.Load(),
	}
}
