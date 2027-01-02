package forge_lib_docker

import (
	"strconv"
	"strings"
)

// maxLogTail is the most bytes of one container output stream retained on the
// Execution. A log entry is stored in one block, so an unbounded stream would
// fail the Execution after its container succeeded.
const maxLogTail = 1 << 20

// logTail is a writer that keeps the last maxLogTail bytes written to it.
type logTail struct {
	// buf holds at least the last maxLogTail bytes and at most twice as many.
	buf []byte
	// total counts the bytes written.
	total int64
}

// Write appends p, dropping the oldest bytes.
func (l *logTail) Write(p []byte) (int, error) {
	// Keep only the end of a write longer than the tail.
	n := len(p)
	l.total += int64(n)
	p = p[max(0, n-maxLogTail):]

	// Move the tail to the front once the buffer is full, so each byte moves
	// at most once on average.
	if len(l.buf)+len(p) > 2*maxLogTail {
		keep := copy(l.buf, l.buf[len(l.buf)+len(p)-maxLogTail:])
		l.buf = l.buf[:keep]
	}
	l.buf = append(l.buf, p...)
	return n, nil
}

// String returns the retained output as valid UTF-8, after a line that counts
// the bytes dropped before it, if any.
func (l *logTail) String() string {
	tail := l.buf[max(0, len(l.buf)-maxLogTail):]
	text := strings.ToValidUTF8(string(tail), "")
	if dropped := l.total - int64(len(tail)); dropped != 0 {
		return "[" + strconv.FormatInt(dropped, 10) + " earlier bytes dropped]\n" + text
	}
	return text
}
