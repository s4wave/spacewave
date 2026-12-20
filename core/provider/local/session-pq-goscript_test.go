//go:build goscript

package provider_local

import (
	"os"
)

// init selects legacy Ed25519 session keys for this package's GoScript tests.
// Almost every test here mounts a session, and the interpreter derives an
// ML-DSA-65 signing key and an X-Wing KEM key for each one at about forty
// times the native cost, which pushes the tests past their own deadlines and
// the package past the GoScript shard budget. The native run keeps the
// post-quantum default, and TestLocalSessionPQKeysDefaultOn clears the
// variable to assert that default here too.
func init() {
	if err := os.Setenv("SPACEWAVE_PQ_DEFAULT_KEYS", "0"); err != nil {
		panic(err)
	}
}
