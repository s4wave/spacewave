//go:build !js && !wasip1

package volume_s4db

// SetSyncDir replaces the directory sync the conversions use and returns a
// function that restores it, so a test can fail a sync at a chosen point.
func SetSyncDir(f func(dir string) error) (restore func()) {
	prev := syncDir
	syncDir = f
	return func() { syncDir = prev }
}

// SyncDirectory is the directory sync the conversions use by default.
var SyncDirectory = syncDirectory
