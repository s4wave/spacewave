package packahead

import "time"

// OpenStats describes how Open built a Log.
type OpenStats struct {
	// Packs counts the packs it found, unfinalized ones included.
	Packs int
	// Entries counts the values the table located once it was full.
	Entries int
	// Load is how long the finalized packs took to open and load.
	Load time.Duration
	// Recover is how long the unfinalized packs took to recover.
	Recover time.Duration
}

// GetOpenStats returns how Open built the Log.
func (l *Log) GetOpenStats() OpenStats {
	return l.opened
}
