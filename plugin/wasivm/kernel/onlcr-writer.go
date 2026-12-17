package kernel

import (
	"bytes"
	"context"
	"io"
	"os"
	"sync"
	"time"
)

// onlcrWriter writes the console's output to a host stream after the
// console's output processing. One goroutine makes the host writes, so a
// guest write that the stream stalls waits for it without the kernel lock,
// and a kill or a caught signal ends the wait while the stream is blocked. The goroutine writes each
// write whole and in the order it took them, so a guest write is atomic on the
// stream, as Linux write is.
type onlcrWriter struct {
	// term is the console.
	term *tty
	// inner is the host stream.
	inner io.Writer
	// reqs hands a write to the goroutine, which receives only while idle.
	reqs chan *hostWrite
	// quit ends the goroutine and fails later writes.
	quit chan struct{}
	// start starts the goroutine at the first write, and stop closes quit.
	start, stop sync.Once
}

// hostWrite is one write the goroutine makes: the processed bytes, then its
// result, which is set when done closes.
type hostWrite struct {
	out  []byte
	n    int
	err  error
	done chan struct{}
}

// consoleWriteGrace is how long a console write waits for the host stream
// holding the kernel lock before it waits without it. A terminal or pipe
// that keeps up finishes well within it.
var consoleWriteGrace = 20 * time.Millisecond

// newOnlcrWriter creates the writer of the host stream inner for console
// term.
func newOnlcrWriter(term *tty, inner io.Writer) *onlcrWriter {
	return &onlcrWriter{term: term, inner: inner, reqs: make(chan *hostWrite), quit: make(chan struct{})}
}

// Write processes p and writes it to the host stream, waiting for the write,
// and reports the bytes of p written. It is the write of a host caller, which
// no signal interrupts.
func (w *onlcrWriter) Write(p []byte) (int, error) {
	return w.writeContext(context.Background(), p)
}

// writeContext processes p and hands it to the goroutine, then waits for the
// write until ctx ends. A wait past consoleWriteGrace, or for a busy
// goroutine, releases the kernel lock for a process in ctx.
// It reports the bytes of p written: all of them once the goroutine took the
// write and ctx ended before it finished, since the goroutine still writes
// them whole, or none, with ctx's cause, when ctx ended first. A ctx that has
// already ended, as for a nonblocking file, hands the write over only to an
// idle goroutine.
func (w *onlcrWriter) writeContext(ctx context.Context, p []byte) (int, error) {
	// Fail a write after close, which the goroutine might still take.
	select {
	case <-w.quit:
		return 0, os.ErrClosed
	default:
	}

	// Process the output under the caller's lock, which guards the termios,
	// and copy it, since p may be guest memory the goroutine outlives.
	out := w.term.processOutput(p)
	req := &hostWrite{out: bytes.Clone(out), done: make(chan struct{})}
	w.start.Do(func() { go w.run() })

	// Hand the write to an idle goroutine at once and wait for it in place,
	// keeping the caller's lock and, for a thread, its turn, so a console
	// write does not change the thread schedule. Only a stream that stalls
	// past consoleWriteGrace, or a goroutine that is still busy, makes the
	// caller wait without the lock.
	var taken, closed bool
	select {
	case w.reqs <- req:
		taken = true
		grace := time.NewTimer(consoleWriteGrace)
		select {
		case <-req.done:
		case <-ctx.Done():
		case <-grace.C:
		}
		grace.Stop()
	default:
	}
	select {
	case <-req.done:
	case <-ctx.Done():
	default:
		blocking(ctx, func() {
			if !taken {
				select {
				case w.reqs <- req:
					taken = true
				case <-w.quit:
					closed = true
					return
				case <-ctx.Done():
					return
				}
			}
			select {
			case <-req.done:
			case <-ctx.Done():
			}
		})
	}

	// Report the write, or what ended the wait.
	switch {
	case closed:
		return 0, os.ErrClosed
	case !taken:
		return 0, context.Cause(ctx)
	}
	select {
	case <-req.done:
		return inputBytes(len(p), req.n, len(out)), req.err
	default:
		return len(p), nil
	}
}

// run makes the host writes until close. A write the stream blocks keeps it
// running until the stream returns.
func (w *onlcrWriter) run() {
	for {
		select {
		case req := <-w.reqs:
			req.n, req.err = w.inner.Write(req.out)
			close(req.done)
		case <-w.quit:
			return
		}
	}
}

// close ends the goroutine once its current write returns, and fails the
// writes that follow. It does not wait for the stream.
func (w *onlcrWriter) close() {
	w.stop.Do(func() { close(w.quit) })
}

// _ is a type assertion
var _ io.Writer = (*onlcrWriter)(nil)
