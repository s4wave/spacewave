// Package tailwriter provides an io.Writer that forwards all writes to an
// inner writer while keeping the last N complete lines in a ring buffer.
package tailwriter

import (
	"bytes"
	"io"
	"strings"
	"sync"
)

// maxPartialBytes caps an unterminated line held in TailWriter's partial buffer
// so output without newlines cannot grow without bound.
const maxPartialBytes = 64 * 1024

// TailWriter wraps a writer, forwarding all writes and keeping the last
// N complete lines in a ring buffer for later retrieval.
type TailWriter struct {
	inner io.Writer
	mu    sync.Mutex
	lines []string
	head  int
	count int
	max   int
	buf   []byte
}

// New creates a TailWriter that keeps the last maxLines lines.
func New(inner io.Writer, maxLines int) *TailWriter {
	if maxLines < 0 {
		maxLines = 0
	}
	return &TailWriter{
		inner: inner,
		max:   maxLines,
	}
}

// pushLine appends one non-empty line into the bounded ring buffer.
func (t *TailWriter) pushLine(line string) {
	// Ignore empty lines or a zero-capacity ring.
	if t.max <= 0 || line == "" {
		return
	}

	// Fill the ring until it reaches max capacity, then overwrite the oldest slot.
	if len(t.lines) < t.max {
		t.lines = append(t.lines, line)
		t.count = len(t.lines)
		return
	}
	t.lines[t.head] = line
	t.head = (t.head + 1) % t.max
	t.count = t.max
}

// holdPartial appends an unterminated line fragment while keeping t.buf bounded.
func (t *TailWriter) holdPartial(part []byte) {
	for len(part) != 0 {
		space := maxPartialBytes - len(t.buf)
		if space <= 0 {
			t.pushLine(strings.TrimRight(string(t.buf), "\r"))
			t.buf = t.buf[:0]
			space = maxPartialBytes
		}
		take := min(len(part), space)
		t.buf = append(t.buf, part[:take]...)
		part = part[take:]
		if len(t.buf) >= maxPartialBytes {
			t.pushLine(strings.TrimRight(string(t.buf), "\r"))
			t.buf = t.buf[:0]
		}
	}
}

// Write forwards to the inner writer and captures lines.
func (t *TailWriter) Write(p []byte) (int, error) {
	// Forward the chunk before retaining the bytes the inner writer accepted.
	n, err := t.inner.Write(p)
	if n == 0 || t.max <= 0 {
		return n, err
	}

	// Update TailWriter's bounded line buffer with the accepted bytes.
	t.mu.Lock()
	rest := p[:n]
	if len(t.buf) != 0 {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			t.holdPartial(line)
			t.mu.Unlock()
			return n, err
		}
		if len(t.buf)+len(line) <= maxPartialBytes {
			t.buf = append(t.buf, line...)
			t.pushLine(strings.TrimRight(string(t.buf), "\r"))
			t.buf = t.buf[:0]
		} else {
			t.holdPartial(line)
			if len(t.buf) != 0 {
				t.pushLine(strings.TrimRight(string(t.buf), "\r"))
				t.buf = t.buf[:0]
			}
		}
		rest = after
	}

	// Scan remaining lines directly on the byte slice without allocating per line.
	for len(rest) != 0 {
		line, after, found := bytes.Cut(rest, []byte{'\n'})
		if !found {
			t.holdPartial(line)
			break
		}
		t.pushLine(strings.TrimRight(string(line), "\r"))
		rest = after
	}
	t.mu.Unlock()

	return n, err
}

// Lines returns the captured tail lines.
func (t *TailWriter) Lines() []string {
	// Lock TailWriter while it flushes pending data and snapshots the tail.
	t.mu.Lock()
	defer t.mu.Unlock()

	// Move TailWriter's remaining bytes into the bounded line tail.
	if len(t.buf) > 0 {
		t.pushLine(strings.TrimRight(string(t.buf), "\r\n"))
		t.buf = nil
	}

	// Return an independent copy of TailWriter's captured lines in order.
	out := make([]string, t.count)
	if t.count == 0 {
		return out
	}
	first := copy(out, t.lines[t.head:t.count])
	if t.head > 0 {
		copy(out[first:], t.lines[:t.head])
	}
	return out
}
