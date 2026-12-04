// Package deadline implements the net.Conn deadline contract: a deadline set,
// extended or cleared after an operation starts applies to that operation too.
package deadline

import (
	"context"
	"os"
	"sync"
	"time"
)

// Deadline is a settable I/O deadline that pending operations observe.
//
// An epoch is a context derived from the connection context, which the
// deadline cancels with os.ErrDeadlineExceeded when it passes. Operations run
// under the current epoch. Set rearms the timer of the live epoch, so an
// extended or cleared deadline also reaches operations already running under
// it. An epoch is replaced only after it has ended, when a later Set lifts the
// deadline. Deadline.tla models these rules.
type Deadline struct {
	// parent is the connection context each epoch derives from.
	parent context.Context
	// mtx guards timer, epoch and expire.
	mtx sync.Mutex
	// timer expires the epoch; nil when the deadline is zero or has passed.
	timer *time.Timer
	// epoch is the context operations run under.
	epoch context.Context
	// expire cancels epoch with os.ErrDeadlineExceeded.
	expire context.CancelCauseFunc
}

// New returns a Deadline with no time limit whose operations end with parent.
func New(parent context.Context) *Deadline {
	d := &Deadline{parent: parent}
	d.epoch, d.expire = context.WithCancelCause(parent)
	return d
}

// Set moves the deadline to t. A zero t clears it, and a t in the past
// expires it at once.
func (d *Deadline) Set(t time.Time) {
	// Serialize setters with the timer and epoch they replace.
	d.mtx.Lock()
	defer d.mtx.Unlock()

	// A timer that cannot be stopped has fired: wait for its callback to end
	// the epoch so it cannot end a renewed one.
	if d.timer != nil && !d.timer.Stop() {
		<-d.epoch.Done()
	}
	d.timer = nil

	// Expire now when t has passed.
	var wait time.Duration
	if !t.IsZero() {
		wait = time.Until(t)
		if wait <= 0 {
			d.expire(os.ErrDeadlineExceeded)
			return
		}
	}

	// Lift an ended epoch with a fresh one, then arm a future deadline.
	if d.epoch.Err() != nil {
		d.epoch, d.expire = context.WithCancelCause(d.parent)
	}
	if !t.IsZero() {
		expire := d.expire
		d.timer = time.AfterFunc(wait, func() { expire(os.ErrDeadlineExceeded) })
	}
}

// Context returns the context for an operation starting now. It ends when the
// connection context ends or when the deadline passes, as later calls to Set
// move it; context.Cause reports os.ErrDeadlineExceeded in the second case.
// Taking it costs one mutex acquisition and no allocation.
func (d *Deadline) Context() context.Context {
	d.mtx.Lock()
	defer d.mtx.Unlock()
	return d.epoch
}
