//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"context"
	"time"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

const (
	// defaultAttachTimeout bounds how long an attach waits for a guest to boot.
	defaultAttachTimeout = 30 * time.Second
	// defaultAttachInterval is the backoff between attach attempts.
	defaultAttachInterval = 250 * time.Millisecond
)

// guestAttacher opens attachments to a runtime instance that may still be
// booting its GuestBridge.
type guestAttacher struct {
	// rt is the runtime that owns the instance.
	rt forge_sandbox.SandboxRuntime
	// runtimeID identifies the instance inside rt.
	runtimeID string
	// timeout bounds the wait for the guest; zero uses defaultAttachTimeout.
	timeout time.Duration
	// interval is the backoff between attempts; zero uses defaultAttachInterval.
	interval time.Duration
	// isLive reports whether the target sandbox instance is still live and
	// locally tracked; nil treats the instance as live.
	isLive func() bool
}

// attach opens one attachment. It retries failed attempts, which the runtime
// cannot tell apart from a booting guest, until the timeout. It returns at once
// without dialing when the sandbox is no longer live, and stops retrying when
// the instance exits or cannot attach.
func (a *guestAttacher) attach(ctx context.Context, attachment *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	// Refuse to dial a dead, stopped, or untracked sandbox runtime.
	if a.isLive != nil && !a.isLive() {
		return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "sandbox runtime %q is not live", a.runtimeID)
	}

	// Bound the whole wait.
	timeout, interval := a.timeout, a.interval
	if timeout <= 0 {
		timeout = defaultAttachTimeout
	}
	if interval <= 0 {
		interval = defaultAttachInterval
	}
	attachCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Attach, backing off between attempts while the sandbox stays live.
	for {
		if a.isLive != nil && !a.isLive() {
			return nil, errors.Wrapf(forge_sandbox.ErrRuntimeNotFound, "sandbox runtime %q is not live", a.runtimeID)
		}
		sess, err := a.rt.Attach(attachCtx, a.runtimeID, attachment)
		if err == nil {
			return sess, nil
		}
		if attachCtx.Err() != nil ||
			(a.isLive != nil && !a.isLive()) ||
			errors.Is(err, forge_sandbox.ErrUnsupportedOperation) ||
			errors.Is(err, forge_sandbox.ErrRuntimeNotFound) {
			return nil, err
		}
		timer := time.NewTimer(interval) //gostyle:timer backoff
		select {
		case <-attachCtx.Done():
			timer.Stop()
			return nil, err
		case <-timer.C:
		}
	}
}
