//go:build js

package opfs

import (
	"context"
	"sync/atomic"
	"syscall/js"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/opfs/jsutil"
)

// WebLockOutcome is the terminal outcome for a browser Web Lock request.
type WebLockOutcome int

const (
	WebLockOutcomeAcquired WebLockOutcome = iota
	WebLockOutcomeUnavailable
	WebLockOutcomeCanceled
	WebLockOutcomeRejected
)

// WebLockResult describes a completed Web Lock acquisition attempt.
type WebLockResult struct {
	// Outcome is the terminal outcome of the request.
	Outcome WebLockOutcome
	// Release asks the browser to release an acquired lock. It returns before
	// the browser frees the lock.
	Release func()
	// Released closes once the browser has freed an acquired lock after
	// Release, so another request for the name can acquire it.
	Released <-chan struct{}
}

// AcquireWebLock requests a Web Lock and waits until it is acquired.
func AcquireWebLock(name string, exclusive bool) (func(), error) {
	return AcquireWebLockContext(context.Background(), name, exclusive)
}

// AcquireWebLockContext requests a Web Lock and waits until it is acquired.
func AcquireWebLockContext(ctx context.Context, name string, exclusive bool) (func(), error) {
	result, err := DefaultDriver.AcquireWebLock(ctx, name, exclusive)
	if err != nil {
		return nil, err
	}
	if result.Outcome != WebLockOutcomeAcquired {
		return nil, errors.Errorf("blocking WebLock request %s ended with outcome %d", name, result.Outcome)
	}
	return result.Release, nil
}

// AcquireWebLockIfAvailable requests a Web Lock without waiting.
func AcquireWebLockIfAvailable(name string, exclusive bool) (release func(), acquired bool, err error) {
	result, err := DefaultDriver.AcquireWebLockIfAvailable(context.Background(), name, exclusive)
	if err != nil {
		return nil, false, err
	}
	if result.Outcome != WebLockOutcomeAcquired {
		return nil, false, nil
	}
	return result.Release, true, nil
}

// AcquireWebLock requests a Web Lock and waits until it is acquired.
func (d BrowserDriver) AcquireWebLock(ctx context.Context, name string, exclusive bool) (*WebLockResult, error) {
	return d.acquireWebLock(ctx, name, exclusive, false)
}

// AcquireWebLockIfAvailable requests a Web Lock without waiting.
func (d BrowserDriver) AcquireWebLockIfAvailable(ctx context.Context, name string, exclusive bool) (*WebLockResult, error) {
	return d.acquireWebLock(ctx, name, exclusive, true)
}

// acquireWebLock requests a Web Lock through navigator.locks.
func (d BrowserDriver) acquireWebLock(ctx context.Context, name string, exclusive, ifAvailable bool) (*WebLockResult, error) {
	// Report an already canceled ctx without a request.
	if err := ctx.Err(); err != nil {
		return &WebLockResult{Outcome: WebLockOutcomeCanceled}, err
	}

	// The lock callback holds the lock until Release resolves its promise.
	acquiredCh := make(chan struct{})
	var resolveFunc js.Value
	acquired := true
	var executorCb js.Func
	lockCb := js.FuncOf(func(this js.Value, args []js.Value) any {
		if ifAvailable && (len(args) == 0 || args[0].IsNull() || args[0].IsUndefined()) {
			acquired = false
			close(acquiredCh)
			return nil
		}
		executorCb = js.FuncOf(func(this js.Value, pArgs []js.Value) any {
			resolveFunc = pArgs[0]
			close(acquiredCh)
			return nil
		})
		return jsutil.NewPromise(executorCb)
	})

	// Build the request options, aborting a blocking request with ctx.
	opts := jsutil.NewObject()
	opts.Set("mode", webLockMode(exclusive))
	if ifAvailable {
		opts.Set("ifAvailable", true)
	}
	abortController := js.Global().Get("AbortController")
	if !ifAvailable && !abortController.IsUndefined() && !abortController.IsNull() {
		ctrl := abortController.New()
		opts.Set("signal", ctrl.Get("signal"))
		stopAbort := context.AfterFunc(ctx, func() { ctrl.Call("abort") })
		defer stopAbort()
	}

	// Request the lock, recording a rejection before acquisition.
	var requestErr error
	promise := jsutil.Call(js.Global().Get("navigator").Get("locks"), "request", name, opts, lockCb)
	catchCb := js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
			requestErr = newJSError(args[0])
		} else {
			requestErr = errors.New("WebLock request rejected")
		}
		select {
		case <-acquiredCh:
		default:
			close(acquiredCh)
		}
		return nil
	})
	defer catchCb.Release()
	jsutil.Call(promise, "catch", catchCb)

	// Wait for the request to acquire, decline, or reject.
	<-acquiredCh
	if requestErr != nil {
		lockCb.Release()
		if ctx.Err() != nil {
			return &WebLockResult{Outcome: WebLockOutcomeCanceled}, ctx.Err()
		}
		return &WebLockResult{Outcome: WebLockOutcomeRejected}, requestErr
	}
	if !acquired {
		lockCb.Release()
		return &WebLockResult{Outcome: WebLockOutcomeUnavailable}, nil
	}

	// The request promise settles after the browser frees the lock.
	released := make(chan struct{})
	var releasedCb js.Func
	releasedCb = js.FuncOf(func(js.Value, []js.Value) any {
		close(released)
		releasedCb.Release()
		return nil
	})
	jsutil.Call(promise, "then", releasedCb, releasedCb)

	// Release resolves the lock callback promise once.
	var releaseOnce atomic.Bool
	return &WebLockResult{
		Outcome: WebLockOutcomeAcquired,
		Release: func() {
			// Release at most once.
			if !releaseOnce.CompareAndSwap(false, true) {
				return
			}

			// Resolve the lock callback promise and free the callbacks.
			if resolveFunc.Type() != js.TypeFunction {
				panic("weblock release callback unavailable")
			}
			resolveFunc.Invoke()
			executorCb.Release()
			lockCb.Release()
		},
		Released: released,
	}, nil
}

// webLockMode returns the Web Locks mode name.
func webLockMode(exclusive bool) string {
	if exclusive {
		return "exclusive"
	}
	return "shared"
}
