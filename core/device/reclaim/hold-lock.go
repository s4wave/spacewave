package device_reclaim

import (
	"os"
	"path/filepath"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/coord/filelock"
)

const (
	// holdLockTimeout bounds the wait for another process to finish its change
	// of the hold, which takes a few milliseconds.
	holdLockTimeout = 5 * time.Second
	// holdLockRetry is the time between two tries for the lock.
	holdLockRetry = 5 * time.Millisecond
)

// ErrHoldBusy is returned when another process keeps the hold locked.
var ErrHoldBusy = errors.New("another process is changing the host reclaim hold")

// lockHold excludes every other Reclaim and Release of the hold at path, in
// this process and others, until the caller calls release. The lock file stays
// beside the hold, since removing it would let two processes lock two files.
func lockHold(path string) (release func(), err error) {
	// Create the directory of the lock file.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, errors.Wrap(err, "create host reclaim directory")
	}

	// Try until the holder is done, and give up on one that is stuck.
	deadline := time.Now().Add(holdLockTimeout)
	for {
		release, err := filelock.TryOpen(path + ".lock")
		if err != nil {
			return nil, errors.Wrap(err, "lock host reclaim hold")
		}
		if release != nil {
			return release, nil
		}
		if time.Now().After(deadline) {
			return nil, ErrHoldBusy
		}
		//gostyle:timer backoff
		<-time.After(holdLockRetry)
	}
}
