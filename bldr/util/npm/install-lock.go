package npm

import (
	"context"
	"os"
	"sync"
	"time"
)

type installLock struct {
	path string
	mu   sync.Mutex
	file *os.File
	held bool
}

func newInstallLock(path string) *installLock {
	return &installLock{path: path}
}

// Lock acquires the npm install lock until ctx cancels.
func (l *installLock) Lock(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	const (
		minDelay = 50 * time.Millisecond
		maxDelay = 200 * time.Millisecond
	)
	delay := minDelay
	for {
		locked, err := l.tryLock()
		if err != nil {
			l.closeFile()
			return err
		}
		if locked {
			return nil
		}
		select {
		case <-ctx.Done():
			l.closeFile()
			return ctx.Err()
		//gostyle:timer external
		case <-time.After(delay):
		}
		delay = min(delay*2, maxDelay)
	}
}

// closeFile closes any unheld lock file descriptor opened during a failed or
// canceled acquisition attempt.
func (l *installLock) closeFile() {
	// Guard the lock descriptor and skip when held or already closed.
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held || l.file == nil {
		return
	}

	// Close and clear the unheld descriptor.
	_ = l.file.Close()
	l.file = nil
}
