// Package logline provides an io.Writer that logs each line a child process
// writes at the logrus level the line specifies.
package logline

import (
	"bytes"
	"strings"
	"sync"

	"github.com/sirupsen/logrus"
)

// Writer logs each complete line written to it through an entry. A line in
// logrus text format, starting with level=NAME, logs at that level with the
// level field removed. Any other line logs at the fallback level. A trailing
// partial line waits for its newline.
type Writer struct {
	le       *logrus.Entry
	fallback logrus.Level
	mu       sync.Mutex
	buf      []byte
}

// New constructs a Writer logging through le, with lines that specify no level
// logged at fallback.
func New(le *logrus.Entry, fallback logrus.Level) *Writer {
	return &Writer{le: le, fallback: fallback}
}

// maxPartialBytes caps an unterminated line buffered by Writer so newline-free
// output cannot grow memory without bound.
const maxPartialBytes = 64 * 1024

// Write logs every complete line in p and keeps the rest for the next write.
func (w *Writer) Write(p []byte) (int, error) {
	// Finish any buffered partial line before scanning complete lines in p.
	w.mu.Lock()
	defer w.mu.Unlock()
	rest := p
	if len(w.buf) != 0 {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			w.hold(line)
			return len(p), nil
		}
		if len(w.buf)+len(line) <= maxPartialBytes {
			w.buf = append(w.buf, line...)
			w.logLine(string(bytes.TrimRight(w.buf, "\r")))
			w.buf = w.buf[:0]
		} else {
			w.hold(line)
			if len(w.buf) != 0 {
				w.logLine(string(bytes.TrimRight(w.buf, "\r")))
				w.buf = w.buf[:0]
			}
		}
		rest = after
	}

	// Log every complete line in rest and buffer any unterminated tail.
	for len(rest) != 0 {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			w.hold(line)
			return len(p), nil
		}
		w.logLine(string(bytes.TrimRight(line, "\r")))
		rest = after
	}
	return len(p), nil
}

// hold buffers an unterminated fragment and logs chunks once full.
func (w *Writer) hold(part []byte) {
	for len(part) != 0 {
		space := maxPartialBytes - len(w.buf)
		if space <= 0 {
			w.logLine(string(bytes.TrimRight(w.buf, "\r")))
			w.buf = w.buf[:0]
			space = maxPartialBytes
		}
		take := min(len(part), space)
		w.buf = append(w.buf, part[:take]...)
		part = part[take:]
		if len(w.buf) >= maxPartialBytes {
			w.logLine(string(bytes.TrimRight(w.buf, "\r")))
			w.buf = w.buf[:0]
		}
	}
}

// logLine logs one line at the level the line specifies, or at the fallback
// level.
func (w *Writer) logLine(line string) {
	if line == "" || w.le == nil || w.le.Logger == nil {
		return
	}
	level, rest := w.fallback, line
	if name, after, ok := strings.Cut(line, " "); ok && strings.HasPrefix(name, "level=") {
		if parsed, err := logrus.ParseLevel(strings.TrimPrefix(name, "level=")); err == nil {
			level, rest = parsed, after
		}
	}
	w.le.Log(level, rest)
}
