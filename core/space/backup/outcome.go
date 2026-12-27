package space_backup

import account_settings "github.com/s4wave/spacewave/core/account/settings"

// Outcome is the result of a pass.
type Outcome struct {
	// Published is the newest index, set when the pass ended up to date.
	Published *Published
	// Unchanged is set when the newest index already covered the roots, so
	// the pass made no call to the destination.
	Unchanged bool
	// Progress is the copy's counts, nil when nothing was copied.
	Progress *account_settings.SpaceBackupProgress
	// Incomplete is set when the copy left holes and nothing was published.
	Incomplete *account_settings.SpaceBackupIncomplete
}
