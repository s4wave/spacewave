package exec

import (
	"bytes"
	"sync"

	"github.com/sirupsen/logrus"
)

// maxPartialBytes is the most that LogWriter buffers for an unterminated line
// before emitting it in chunks, preventing output without newlines from
// exhausting memory.
const maxPartialBytes = 64 * 1024

// LogWriter logs each line written to it at a fixed level. It logs within
// Write, so a line is in the log once Write returns: exec.Cmd.Wait returns only
// after its copy goroutines finish, so every complete line the child wrote is
// logged by then. Flush logs a trailing line that has no newline.
type LogWriter struct {
	le    *logrus.Entry
	level logrus.Level

	mtx sync.Mutex
	buf []byte
}

// NewLogWriter constructs a LogWriter logging to le at level.
func NewLogWriter(le *logrus.Entry, level logrus.Level) *LogWriter {
	return &LogWriter{le: le, level: level}
}

// logRaw logs one complete line without its trailing carriage return.
func (w *LogWriter) logRaw(raw []byte) {
	if w.le != nil && w.le.Logger != nil && w.le.Logger.IsLevelEnabled(w.level) {
		w.le.Log(w.level, string(bytes.TrimSuffix(raw, []byte{'\r'})))
	}
}

// Write logs each complete line in p and keeps a partial line for later.
func (w *LogWriter) Write(p []byte) (int, error) {
	// Finish the partial line an earlier write left.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	rest := p
	if len(w.buf) != 0 {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			w.hold(line)
			return len(p), nil
		}
		if len(w.buf)+len(line) <= maxPartialBytes {
			w.buf = append(w.buf, line...)
			w.logRaw(w.buf)
			w.buf = w.buf[:0]
		} else {
			w.hold(line)
			if len(w.buf) != 0 {
				w.logRaw(w.buf)
				w.buf = w.buf[:0]
			}
		}
		rest = after
	}

	// Log every complete line now and keep the partial tail for the next write.
	for {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			w.hold(line)
			return len(p), nil
		}
		w.logRaw(line)
		rest = after
	}
}

// hold buffers part of an unterminated line and emits chunks once the buffer
// reaches maxPartialBytes so newline-free output cannot grow unboundedly.
func (w *LogWriter) hold(part []byte) {
	for len(part) != 0 {
		space := maxPartialBytes - len(w.buf)
		if space <= 0 {
			w.logRaw(w.buf)
			w.buf = w.buf[:0]
			space = maxPartialBytes
		}
		take := min(len(part), space)
		w.buf = append(w.buf, part[:take]...)
		part = part[take:]
		if len(w.buf) >= maxPartialBytes {
			w.logRaw(w.buf)
			w.buf = w.buf[:0]
		}
	}
}

// Flush logs a buffered partial line.
func (w *LogWriter) Flush() {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if len(w.buf) != 0 {
		w.logRaw(w.buf)
		w.buf = w.buf[:0]
	}
}
