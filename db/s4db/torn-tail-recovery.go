package s4db

// TornTailRecovery reports a torn log tail that a writable open cut.
type TornTailRecovery struct {
	// Offset is the file offset of the first record cut, where the log now
	// ends.
	Offset uint64
	// BytesCut is the encoded length of the log records cut: the torn record
	// and any later records that no longer chain from the log's end.
	BytesCut uint64
	// ReplayedRecords is the number of log records the open replayed after
	// the superblock before reaching the torn record.
	ReplayedRecords uint64
}

// LastRecovery returns the torn log tail the open of db cut, or false when
// the open found a clean log. A read-only handle cuts nothing and reports
// false.
func (db *DB) LastRecovery() (TornTailRecovery, bool) {
	if db.recovery == nil {
		return TornTailRecovery{}, false
	}
	return *db.recovery, true
}
