package opfs

import "github.com/pkg/errors"

// DOMError represents a JavaScript DOMException or error from OPFS operations.
type DOMError struct {
	// Name is the DOMException name, such as NotFoundError.
	Name string
	// Message is the text of the exception.
	Message string
}

// Error implements the error interface.
func (e *DOMError) Error() string {
	return e.Message
}

// IsNotFound reports whether err is the DOMException OPFS raises for an entry
// that does not exist.
func IsNotFound(err error) bool {
	var domErr *DOMError
	return errors.As(err, &domErr) && domErr.Name == "NotFoundError"
}
