//go:build !goscript

package auth_method_password

import (
	"bytes"
	"context"

	"github.com/aperturerobotics/util/scrub"
	"golang.org/x/crypto/scrypt"
)

// scryptKeyFn is the scrypt implementation scryptKey runs. Tests replace it
// to hold a derivation open.
var scryptKeyFn = scrypt.Key

// scryptResult is the outcome of a derivation on its own goroutine.
type scryptResult struct {
	// key is the derived key.
	key []byte
	// err is the derivation's failure.
	err error
}

// scryptKey derives a keyLen byte scrypt key from password and salt.
//
// scrypt has no cancellation point. Under a ctx that can be canceled the
// derivation runs on its own goroutine, so a canceled caller gets ctx's error
// at once. The abandoned derivation then runs to its end, a second or two and
// 128*r*n bytes at the default cost, and scrubs its key.
func scryptKey(ctx context.Context, password, salt []byte, n, r, p, keyLen int) ([]byte, error) {
	// Derive in place when nothing can cancel the wait.
	if ctx.Done() == nil {
		return scryptKeyFn(password, salt, n, r, p, keyLen)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Derive on a goroutine from copies that outlive a canceled caller. The
	// goroutine hands its key to the waiting caller or scrubs it.
	out := make(chan scryptResult)
	password, salt = bytes.Clone(password), bytes.Clone(salt)
	go func() {
		key, err := scryptKeyFn(password, salt, n, r, p, keyLen)
		scrub.Scrub(password)
		select {
		case out <- scryptResult{key: key, err: err}:
		case <-ctx.Done():
			scrub.Scrub(key)
		}
	}()

	// Wait for the key or the cancellation.
	select {
	case res := <-out:
		return res.key, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
