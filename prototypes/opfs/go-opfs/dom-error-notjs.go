//go:build !js || !wasm

package opfs

// DOMError represents a JavaScript DOMException.
type DOMError struct {
	// Message holds the DOMException error message.
	Message string
}

// Error implements the error interface.
func (e *DOMError) Error() string { return e.Message }
