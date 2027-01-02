//go:build js && wasm

package opfs

import (
	"github.com/hack-pad/safejs"
)

// awaitPromise blocks until a JS Promise resolves or rejects.
func awaitPromise(promise safejs.Value) (safejs.Value, error) {
	// Report the resolved value.
	resCh := make(chan safejs.Value, 1)
	errCh := make(chan error, 1)
	onResolve, err := safejs.FuncOf(func(_ safejs.Value, args []safejs.Value) any {
		if len(args) > 0 {
			resCh <- args[0]
		} else {
			resCh <- safejs.Undefined()
		}
		return nil
	})
	if err != nil {
		return safejs.Undefined(), err
	}
	defer onResolve.Release()

	// Report a rejection with the name of its exception.
	onReject, err := safejs.FuncOf(func(_ safejs.Value, args []safejs.Value) any {
		errCh <- rejectionError(args)
		return nil
	})
	if err != nil {
		return safejs.Undefined(), err
	}
	defer onReject.Release()

	// Attach both callbacks and wait for one of them.
	_, err = promise.Call("then", onResolve, onReject)
	if err != nil {
		return safejs.Undefined(), err
	}
	select {
	case val := <-resCh:
		return val, nil
	case err := <-errCh:
		return safejs.Undefined(), err
	}
}

// rejectionError converts the arguments of a rejected promise to an error.
func rejectionError(args []safejs.Value) error {
	// Read the exception's text.
	if len(args) == 0 {
		return &DOMError{Message: "promise rejected"}
	}
	text, err := args[0].Call("toString")
	if err != nil {
		return err
	}
	message, err := text.String()
	if err != nil {
		return err
	}

	// Keep the exception's name, which tells a missing entry from a failure. A
	// rejection with another kind of value has none.
	domErr := &DOMError{Message: message}
	if name, err := args[0].Get("name"); err == nil {
		domErr.Name, _ = name.String()
	}
	return domErr
}

// callAsync calls an asynchronous method of v and waits for its result.
func callAsync(v safejs.Value, method string, args ...any) (safejs.Value, error) {
	promise, err := v.Call(method, args...)
	if err != nil {
		return safejs.Undefined(), err
	}
	return awaitPromise(promise)
}
