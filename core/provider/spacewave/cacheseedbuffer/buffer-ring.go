package cacheseedbuffer

import "github.com/aperturerobotics/util/broadcast"

// Buffer is a goroutine-safe bounded ring buffer recording every tagged HTTP
// call the provider issues. Subscribers receive a snapshot of the current
// buffer plus any future appends until they stop reading.
type Buffer struct {
	// bcast wakes subscribers when an entry is recorded.
	bcast broadcast.Broadcast
	// cap is the maximum number of entries the ring holds.
	cap int
	// entries holds the recorded entries, oldest first.
	entries []record
	// nextSeq is the sequence number of the last recorded entry.
	nextSeq uint64
}
