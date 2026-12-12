//go:build !goscript

package auth_method_password

import (
	"bytes"
	"context"
	"testing"
	"testing/synctest"

	"gotest.tools/v3/assert"
)

// TestScryptKeyCanceledMidFlight checks that canceling the context returns
// the caller at once while scrypt still runs, and that the abandoned
// derivation scrubs its inputs and its key when it ends.
func TestScryptKeyCanceledMidFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hold the derivation open and capture what it was given.
		release := make(chan struct{})
		started := make(chan struct{})
		derived := bytes.Repeat([]byte{0xa5}, 32)
		var gotPassword []byte
		prev := scryptKeyFn
		defer func() { scryptKeyFn = prev }()
		scryptKeyFn = func(password, salt []byte, n, r, p, keyLen int) ([]byte, error) {
			// Report the start, then derive only when released.
			gotPassword = password
			close(started)
			<-release
			return derived, nil
		}

		// Ask for a key and cancel once scrypt is running.
		ctx, cancel := context.WithCancel(t.Context())
		password := []byte("correct horse")
		errCh := make(chan error, 1)
		go func() {
			_, err := scryptKey(ctx, password, []byte("salt"), 1<<20, 8, 1, 32)
			errCh <- err
		}()
		<-started
		cancel()

		// The caller returns the cancellation while scrypt is still held.
		synctest.Wait()
		select {
		case err := <-errCh:
			assert.ErrorIs(t, err, context.Canceled)
		default:
			t.Fatal("scryptKey waited for the derivation after its context was canceled")
		}

		// The derivation worked on a copy, so the caller's password is intact.
		assert.Assert(t, &gotPassword[0] != &password[0])
		assert.DeepEqual(t, password, []byte("correct horse"))

		// Once scrypt ends, its goroutine scrubs the copy and the key and exits.
		close(release)
		synctest.Wait()
		assert.DeepEqual(t, gotPassword, make([]byte, len(password)))
		assert.DeepEqual(t, derived, make([]byte, 32))
	})
}

// TestScryptKeyDeliversUnderLiveContext checks that a derivation under a
// cancelable context hands its key and its error to the caller.
func TestScryptKeyDeliversUnderLiveContext(t *testing.T) {
	// Replace scrypt with a derivation that fails on demand.
	prev := scryptKeyFn
	defer func() { scryptKeyFn = prev }()
	failure := context.DeadlineExceeded
	var fail bool
	scryptKeyFn = func(password, salt []byte, n, r, p, keyLen int) ([]byte, error) {
		if fail {
			return nil, failure
		}
		return bytes.Repeat([]byte{0x5a}, keyLen), nil
	}

	// A finished derivation returns its key unscrubbed.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	key, err := scryptKey(ctx, []byte("p"), []byte("s"), 16, 1, 1, 8)
	assert.NilError(t, err)
	assert.DeepEqual(t, key, bytes.Repeat([]byte{0x5a}, 8))

	// A failed derivation returns its error.
	fail = true
	_, err = scryptKey(ctx, []byte("p"), []byte("s"), 16, 1, 1, 8)
	assert.ErrorIs(t, err, failure)
}
