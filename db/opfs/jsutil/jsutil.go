//go:build js

// Package jsutil provides JavaScript call helpers for OPFS code.
package jsutil

import "syscall/js"

// Call calls target[method](...args).
func Call(target js.Value, method string, args ...any) js.Value {
	return target.Call(method, args...)
}

// New constructs ctor with args.
func New(ctor js.Value, args ...any) js.Value {
	return ctor.New(args...)
}

// NewObject constructs a JavaScript Object.
func NewObject() js.Value {
	return New(js.Global().Get("Object"))
}

// NewPromise constructs a JavaScript Promise.
func NewPromise(executor js.Func) js.Value {
	return New(js.Global().Get("Promise"), executor)
}

// NewUint8Array constructs a JavaScript Uint8Array.
func NewUint8Array(args ...any) js.Value {
	return New(js.Global().Get("Uint8Array"), args...)
}

// AwaitPromise attaches promise resolve/reject callbacks.
func AwaitPromise(promise js.Value, thenCb, catchCb js.Func) {
	Call(promise, "then", thenCb, catchCb)
}

// Available returns true if fn is a callable JavaScript value.
func Available(fn js.Value) bool {
	return !fn.IsUndefined() && !fn.IsNull() && fn.Type() == js.TypeFunction
}
