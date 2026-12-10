//go:build !js

package proxy

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
)

// WatchResumeFunc runs one revision-resumable watch stream over rpc starting
// strictly after afterSeqno, calling emit(seqno) for every applied revision.
// Returning nil ends the resumable watch cleanly; returning a non-nil error
// while ctx is live triggers automatic reconnect and delta resume from the
// highest seqno delivered to emit.
type WatchResumeFunc func(
	ctx context.Context,
	rpc srpc.Client,
	afterSeqno uint64,
	emit func(seqno uint64) error,
) error

// WatchCursor tracks the highest monotonically applied revision across daemon
// restarts and exposes reconnect count telemetry for diagnostics and tests.
type WatchCursor struct {
	// lastSeqno is the highest revision successfully delivered by the watch.
	lastSeqno atomic.Uint64
	// reconnects counts how many daemon restarts the watch resumed across.
	reconnects atomic.Uint64
}

// NewWatchCursor initializes a WatchCursor at initialSeqno.
func NewWatchCursor(initialSeqno uint64) *WatchCursor {
	cur := &WatchCursor{}
	cur.lastSeqno.Store(initialSeqno)
	return cur
}

// LastSeqno returns the highest revision successfully applied so far.
func (w *WatchCursor) LastSeqno() uint64 {
	return w.lastSeqno.Load()
}

// Reconnects returns the number of transparent daemon reconnects completed.
func (w *WatchCursor) Reconnects() uint64 {
	return w.reconnects.Load()
}

// recordReconnect increments the transparent reconnect counter.
func (w *WatchCursor) recordReconnect() {
	w.reconnects.Add(1)
}

// Advance records a monotonically increasing delivered revision.
func (w *WatchCursor) Advance(seqno uint64) {
	// Atomically advance lastSeqno only when seqno is strictly newer.
	for {
		cur := w.lastSeqno.Load()
		if seqno <= cur {
			return
		}
		if w.lastSeqno.CompareAndSwap(cur, seqno) {
			return
		}
	}
}

// RunResumableWatch keeps a revision-resumable watch synchronized across live
// daemon restarts or rolling upgrades. When watch terminates with an error while
// ctx is still active, RunResumableWatch waits on fsnotify via WaitReconnectUnix
// (zero sleep polling) and re-invokes watch with cursor.LastSeqno() so no events
// are dropped and no full snapshot resend is required.
func RunResumableWatch(
	ctx context.Context,
	client *Client,
	target RuntimeTarget,
	cursor *WatchCursor,
	watch WatchResumeFunc,
) error {
	// Validate required inputs and ensure a cursor exists.
	if client == nil || watch == nil {
		return errors.New("resumable watch requires non-nil client and watch function")
	}
	if cursor == nil {
		cursor = NewWatchCursor(0)
	}
	emit := func(seqno uint64) error {
		cursor.Advance(seqno)
		return nil
	}

	// Ensure the client is attached before entering the watch/reconnect loop.
	if client.RPC() == nil {
		if err := client.Attach(ctx, target); err != nil {
			return err
		}
	}

	// Run watch and transparently reconnect + resume from cursor.LastSeqno() on drop.
	// Apply bounded backoff when consecutive attempts fail without advancing seqno.
	const (
		minRetryBackoff = 50 * time.Millisecond
		maxRetryBackoff = time.Second
	)
	retryBackoff := minRetryBackoff
	for {
		beforeSeq := cursor.LastSeqno()
		if rpc := client.RPC(); rpc != nil {
			err := watch(ctx, rpc, beforeSeq, emit)
			if err == nil || ctx.Err() != nil {
				return err
			}
		}
		if cursor.LastSeqno() > beforeSeq {
			retryBackoff = minRetryBackoff
		} else {
			timer := time.NewTimer(retryBackoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			retryBackoff = min(retryBackoff*2, maxRetryBackoff)
		}
		var recErr error
		if target.Scheme == TargetSchemeUnix {
			recErr = client.WaitReconnectUnix(ctx, target)
		} else {
			recErr = client.reconnectRemote(ctx, target)
		}
		if recErr != nil {
			return recErr
		}
		cursor.recordReconnect()
	}
}
