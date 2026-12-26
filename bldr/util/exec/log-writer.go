package exec

import (
	"bytes"
	"sync"

	"github.com/sirupsen/logrus"
)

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
		w.buf = append(w.buf, line...)
		if !found {
			return len(p), nil
		}
		w.logRaw(w.buf)
		w.buf, rest = w.buf[:0], after
	}

	// Log every complete line now and keep the partial tail for the next write.
	for {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			w.buf = append(w.buf, line...)
			return len(p), nil
		}
		w.logRaw(line)
		rest = after
	}
}

// Flush logs a buffered partial line.
func (w *LogWriter) Flush() {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	if len(w.buf) != 0 {
		w.le.Log(w.level, string(w.buf))
		w.buf = w.buf[:0]
	}
}
