package forge_lib_sandbox

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"
)

const (
	// sandboxStreamMaxLineBytes caps one streamed log line so a single runaway
	// compiler invocation cannot produce an oversized LogEntry.
	sandboxStreamMaxLineBytes = 4096
	// sandboxStreamFlushBytes triggers an immediate WriteLog flush once pending
	// streamed output reaches this size.
	sandboxStreamFlushBytes = 8192
	// sandboxStreamFlushInterval bounds latency between compiler output and
	// incremental World log commits while avoiding per-line commit storms.
	sandboxStreamFlushInterval = 400 * time.Millisecond
	// sandboxStreamMaxTotalBytes caps total bytes streamed into Execution.LogEntries
	// per sandbox run so the Execution block stays well under block.MaxBlockSize.
	// The full 1 MiB final tail is still published in the step's .log output file.
	sandboxStreamMaxTotalBytes = 512 * 1024
	// sandboxStreamTruncatedNotice is emitted once when live output exceeds
	// sandboxStreamMaxTotalBytes.
	sandboxStreamTruncatedNotice = "[sandbox] live output capped at 512 KiB; final tail will publish in the step log on exit"
)

// sandboxLogSink writes one bounded log batch to the owning Execution.
type sandboxLogSink func(ctx context.Context, level, msg string) error

// sandboxLogStreamer collects stdout/stderr bytes from a running sandbox,
// splits lines, and flushes bounded batches incrementally via WriteLog before
// the process exits.
type sandboxLogStreamer struct {
	ctx           context.Context
	sink          sandboxLogSink
	flushBytes    int
	flushInterval time.Duration
	maxTotalBytes int

	mu            sync.Mutex
	closed        bool
	streamedBytes int
	truncated     bool
	pending       map[string]*streamChannelState
	flushCh       chan struct{}
	doneCh        chan struct{}
}

// streamChannelState buffers partial and completed lines for one log level.
type streamChannelState struct {
	partial strings.Builder
	lines   []string
	bytes   int
}

// newSandboxLogStreamer starts a background flusher tied to ctx until Close.
func newSandboxLogStreamer(ctx context.Context, sink sandboxLogSink) *sandboxLogStreamer {
	return newSandboxLogStreamerWithLimits(
		ctx,
		sink,
		sandboxStreamFlushBytes,
		sandboxStreamFlushInterval,
		sandboxStreamMaxTotalBytes,
	)
}

// newSandboxLogStreamerWithLimits builds a sandboxLogStreamer with explicit
// batching and byte-cap parameters for deterministic testing.
func newSandboxLogStreamerWithLimits(
	ctx context.Context,
	sink sandboxLogSink,
	flushBytes int,
	flushInterval time.Duration,
	maxTotalBytes int,
) *sandboxLogStreamer {
	// Normalize positive bounds so tests and production share one code path.
	if flushBytes <= 0 {
		flushBytes = sandboxStreamFlushBytes
	}
	if flushInterval <= 0 {
		flushInterval = sandboxStreamFlushInterval
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = sandboxStreamMaxTotalBytes
	}
	s := &sandboxLogStreamer{
		ctx:           ctx,
		sink:          sink,
		flushBytes:    flushBytes,
		flushInterval: flushInterval,
		maxTotalBytes: maxTotalBytes,
		pending:       make(map[string]*streamChannelState, 2),
		flushCh:       make(chan struct{}, 1),
		doneCh:        make(chan struct{}),
	}
	go s.run()
	return s
}

// Writer returns an io.Writer that attributes written bytes to level ("info" or "warn").
func (s *sandboxLogStreamer) Writer(level string) *sandboxLevelWriter {
	return &sandboxLevelWriter{streamer: s, level: level}
}

// StreamedBytes returns the number of bytes forwarded to WriteLog so far.
func (s *sandboxLogStreamer) StreamedBytes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streamedBytes
}

// Close flushes any trailing partial line and stops the background flusher.
func (s *sandboxLogStreamer) Close(ctx context.Context) {
	// Mark closed and wake the flusher loop so it exits cleanly.
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.doneCh
		return
	}
	s.closed = true
	s.mu.Unlock()
	s.signalFlush()
	<-s.doneCh

	// Flush any final partial lines or buffered batches with the caller's context.
	s.flushAll(ctx, true)
}

// writeLevel ingests raw bytes for one log level without blocking on World I/O.
func (s *sandboxLogStreamer) writeLevel(level string, p []byte) (int, error) {
	// Accept writes even after cap or close so subprocess pipes never get EPIPE.
	origLen := len(p)
	if origLen == 0 {
		return 0, nil
	}
	s.mu.Lock()
	if s.closed || s.truncated {
		s.mu.Unlock()
		return len(p), nil
	}
	ch := s.pending[level]
	if ch == nil {
		ch = &streamChannelState{}
		s.pending[level] = ch
	}

	// Split incoming bytes on newline or carriage return in chunks, bounding
	// line length without copying complete lines through ch.partial.
	for len(p) > 0 {
		idx := bytes.IndexAny(p, "\n\r")
		if idx < 0 {
			if avail := sandboxStreamMaxLineBytes - ch.partial.Len(); avail > 0 {
				if len(p) > avail {
					_, _ = ch.partial.Write(p[:avail])
				} else {
					_, _ = ch.partial.Write(p)
				}
			}
			break
		}
		seg := p[:idx]
		p = p[idx+1:]
		if ch.partial.Len() == 0 {
			if len(seg) > 0 {
				if len(seg) > sandboxStreamMaxLineBytes {
					seg = seg[:sandboxStreamMaxLineBytes]
				}
				s.appendLineLocked(ch, string(seg))
			}
			continue
		}
		if avail := sandboxStreamMaxLineBytes - ch.partial.Len(); avail > 0 && len(seg) > 0 {
			if len(seg) > avail {
				seg = seg[:avail]
			}
			_, _ = ch.partial.Write(seg)
		}
		line := ch.partial.String()
		ch.partial.Reset()
		s.appendLineLocked(ch, line)
	}
	s.mu.Unlock()
	s.signalFlush()
	return origLen, nil
}

// appendLineLocked queues one completed line under s.mu, enforcing maxTotalBytes.
func (s *sandboxLogStreamer) appendLineLocked(ch *streamChannelState, line string) {
	// Skip empty noise lines and enforce the per-execution total byte cap.
	if s.truncated {
		return
	}
	projected := s.streamedBytes + ch.bytes + len(line) + 1
	if projected > s.maxTotalBytes {
		s.truncated = true
		ch.lines = append(ch.lines, sandboxStreamTruncatedNotice)
		ch.bytes += len(sandboxStreamTruncatedNotice) + 1
		return
	}
	ch.lines = append(ch.lines, line)
	ch.bytes += len(line) + 1
}

// signalFlush wakes the background flusher without blocking writers.
func (s *sandboxLogStreamer) signalFlush() {
	select {
	case s.flushCh <- struct{}{}:
	default:
	}
}

// run batches pending lines and flushes them on size threshold or flushInterval.
func (s *sandboxLogStreamer) run() {
	// Ensure Close always observes goroutine exit.
	defer close(s.doneCh)
	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerCh = nil
	}
	defer stopTimer()

	// Wait for either new bytes, the batch timer, or cancellation/close.
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.flushCh:
			s.mu.Lock()
			closed := s.closed
			readyImmediate := s.hasImmediateFlushLocked()
			hasPending := s.hasPendingLocked()
			s.mu.Unlock()
			if closed {
				return
			}
			if readyImmediate {
				stopTimer()
				s.flushAll(s.ctx, false)
			} else if hasPending && timer == nil {
				timer = time.NewTimer(s.flushInterval)
				timerCh = timer.C
			}
		case <-timerCh:
			stopTimer()
			s.flushAll(s.ctx, false)
		}
	}
}

// hasImmediateFlushLocked reports whether any channel reached flushBytes or truncation.
func (s *sandboxLogStreamer) hasImmediateFlushLocked() bool {
	if s.truncated {
		return true
	}
	for _, ch := range s.pending {
		if ch.bytes >= s.flushBytes {
			return true
		}
	}
	return false
}

// hasPendingLocked reports whether any channel has queued lines waiting to flush.
func (s *sandboxLogStreamer) hasPendingLocked() bool {
	for _, ch := range s.pending {
		if len(ch.lines) > 0 {
			return true
		}
	}
	return false
}

// flushAll drains queued lines from every level and writes them via s.sink.
func (s *sandboxLogStreamer) flushAll(ctx context.Context, includePartial bool) {
	// Snapshot and clear pending lines under s.mu before calling World WriteLog.
	type batch struct {
		level string
		msg   string
	}
	var batchesBuf [2]batch
	batches := batchesBuf[:0]
	s.mu.Lock()
	for _, level := range [2]string{"info", "warn"} {
		ch := s.pending[level]
		if ch == nil {
			continue
		}
		if includePartial && ch.partial.Len() > 0 && !s.truncated {
			line := ch.partial.String()
			ch.partial.Reset()
			s.appendLineLocked(ch, line)
		}
		if len(ch.lines) == 0 {
			continue
		}
		joined := strings.Join(ch.lines, "\n")
		s.streamedBytes += len(joined)
		clear(ch.lines)
		ch.lines = ch.lines[:0]
		ch.bytes = 0
		batches = append(batches, batch{level: level, msg: joined})
	}
	s.mu.Unlock()

	// Emit each batch outside s.mu so sandbox stdout never stalls on World commits.
	if s.sink == nil {
		return
	}
	for _, b := range batches {
		if ctx.Err() != nil {
			return
		}
		_ = s.sink(ctx, b.level, b.msg)
	}
}

// sandboxLevelWriter implements io.Writer for one log severity on sandboxLogStreamer.
type sandboxLevelWriter struct {
	streamer *sandboxLogStreamer
	level    string
}

// Write forwards p to the owning sandboxLogStreamer.
func (w *sandboxLevelWriter) Write(p []byte) (int, error) {
	return w.streamer.writeLevel(w.level, p)
}
