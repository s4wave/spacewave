//go:build js

// Package auth_method_password_browser derives scrypt keys in a browser
// without holding the thread that serves the caller's other work.
//
// GoScript replaces this package with its TypeScript implementation in the
// repository's gs directory, which runs scrypt.ts there. scrypt.ts computes on typed arrays in slices of a few milliseconds and yields to the
// event loop between them, so a plugin worker keeps answering RPCs while a
// password key derives. These declarations give callers the package's API to
// compile against. Compiled by Go, Scrypt reports errUnsupported.
package auth_method_password_browser

import (
	"context"

	"github.com/pkg/errors"
)

// errUnsupported is the error of Scrypt outside GoScript.
var errUnsupported = errors.New("the browser scrypt runs only when compiled with GoScript")

// Scrypt derives a keyLen byte key from password and salt with the scrypt KDF
// of RFC 7914, byte for byte the key golang.org/x/crypto/scrypt.Key derives
// from the same arguments. A canceled ctx stops the derivation within one
// slice, frees its 128*r*n bytes, and returns ctx's error.
func Scrypt(ctx context.Context, password, salt []byte, n, r, p, keyLen int) ([]byte, error) {
	return nil, errUnsupported
}
