package packahead

import (
	"time"

	"github.com/sirupsen/logrus"
)

// OpenStats describes how Open built a Log.
type OpenStats struct {
	// Packs counts the packs it found, unfinalized ones included.
	Packs int
	// Entries counts the values the table located once it was full.
	Entries int
	// Load is how long the finalized packs took to open, and to load unless
	// Adopted is set.
	Load time.Duration
	// Recover is how long the unfinalized packs took to recover.
	Recover time.Duration
	// Adopted is set when Open took the table an earlier Log closed.
	Adopted bool
	// Filled is why Open filled a new table instead, or nil without an
	// Options.TableFile.
	Filled error
}

// GetOpenStats returns how Open built the Log.
func (l *Log) GetOpenStats() OpenStats {
	return l.opened
}

// Log reports the stats under msg.
func (s OpenStats) Log(le *logrus.Entry, msg string) {
	if s.Filled != nil {
		le = le.WithField("filled", s.Filled.Error())
	}
	le.WithField("packs", s.Packs).WithField("entries", s.Entries).WithField("adopted", s.Adopted).
		WithField("load", s.Load.Round(time.Millisecond).String()).
		WithField("recover", s.Recover.Round(time.Millisecond).String()).
		Info(msg)
}
