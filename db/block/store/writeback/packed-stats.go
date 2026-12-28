package block_store_writeback

// PackedStats counts a PackedStore's writes since it was built.
type PackedStats struct {
	// Diverted counts the values appended to the Log.
	Diverted uint64
	// DivertedBytes is their encoded size.
	DivertedBytes uint64
	// Held counts the diverted values the Log held durably already, so
	// appended nothing.
	Held uint64
	// Fills counts the cache fills sent to the local store while diverting,
	// which the upload markers, not the Log, upload.
	Fills uint64
}
