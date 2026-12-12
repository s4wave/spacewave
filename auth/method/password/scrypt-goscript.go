//go:build goscript

package auth_method_password

import (
	"context"

	auth_method_password_browser "github.com/s4wave/spacewave/auth/method/password/browser"
)

// scryptKey derives a keyLen byte scrypt key from password and salt. The
// browser derivation yields to the event loop every few milliseconds, so the
// worker that runs it keeps serving RPCs, and it stops when ctx is canceled.
func scryptKey(ctx context.Context, password, salt []byte, n, r, p, keyLen int) ([]byte, error) {
	return auth_method_password_browser.Scrypt(ctx, password, salt, n, r, p, keyLen)
}
