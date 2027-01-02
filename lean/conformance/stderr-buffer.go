package conformance

import (
	"bytes"
	"sync"
)

// stderrBuffer collects the oracle's diagnostics. The process writes them from
// a goroutine of its own until it exits, while a failed call reads them.
type stderrBuffer struct {
	// mtx guards buf.
	mtx sync.Mutex
	// buf holds the diagnostics written so far.
	buf bytes.Buffer
}

// Write appends diagnostic output.
func (b *stderrBuffer) Write(p []byte) (int, error) {
	b.mtx.Lock()
	defer b.mtx.Unlock()
	return b.buf.Write(p)
}

// String returns the diagnostics written so far.
func (b *stderrBuffer) String() string {
	b.mtx.Lock()
	defer b.mtx.Unlock()
	return b.buf.String()
}
