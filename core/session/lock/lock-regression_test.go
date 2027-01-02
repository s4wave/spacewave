package session_lock

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// TestReadLockModeRejectsPartialPINFiles verifies that PIN ciphertext or
// symmetric key files without lock-params report ErrDamagedLock instead of
// falling back to AUTO_UNLOCK or returning nil error.
func TestReadLockModeRejectsPartialPINFiles(t *testing.T) {
	cases := []struct {
		name  string
		write map[string][]byte
	}{
		{
			name:  "locked_without_params",
			write: map[string][]byte{string(SuffixLocked): []byte("cipher")},
		},
		{
			name:  "lock_key_without_params",
			write: map[string][]byte{string(SuffixLockKey): []byte("symkey")},
		},
		{
			name: "locked_and_key_without_params",
			write: map[string][]byte{
				string(SuffixLocked):  []byte("cipher"),
				string(SuffixLockKey): []byte("symkey"),
			},
		},
		{
			name:  "params_without_ciphertext",
			write: map[string][]byte{string(SuffixLockParams): []byte{8, 18}},
		},
		{
			name: "auto_pk_and_pin_params_conflict",
			write: map[string][]byte{
				string(SuffixPK):         []byte("auto"),
				string(SuffixLocked):     []byte("cipher"),
				string(SuffixLockKey):    []byte("symkey"),
				string(SuffixLockParams): []byte{8, 18},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Populate the partial or conflicting lock keys in one transaction.
			ctx := t.Context()
			store := store_kvtx_inmem.NewStore()
			if err := kvtx.RunTransaction(ctx, true, func(ctx context.Context) (kvtx.Tx, error) {
				return store.NewTransaction(ctx, true)
			}, func(ctx context.Context, tx kvtx.Tx) error {
				for suffix, val := range tc.write {
					if err := tx.Set(ctx, MakeKey("sess", []byte(suffix)), val); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			// Verify ReadLockMode rejects every partial or conflicting state.
			if _, err := ReadLockMode(ctx, store, "sess"); !errors.Is(err, ErrDamagedLock) {
				t.Fatalf("ReadLockMode err = %v, want ErrDamagedLock", err)
			}

			// Verify ReadPINLockFiles also reports ErrDamagedLock for partial PIN sets.
			if _, _, _, err := ReadPINLockFiles(ctx, store, "sess"); !errors.Is(err, ErrDamagedLock) && tc.name != "auto_pk_and_pin_params_conflict" {
				t.Fatalf("ReadPINLockFiles err = %v, want ErrDamagedLock", err)
			}
		})
	}
}

// TestUnlockPINRejectsNilAndOversizedScryptN verifies UnlockPIN validates
// LockConfig instead of panicking on nil or overflowing 1<<ScryptN.
func TestUnlockPINRejectsNilAndOversizedScryptN(t *testing.T) {
	// Reject a nil LockConfig without panicking.
	if _, err := UnlockPIN([]byte("a"), []byte("b"), nil, []byte("1234")); err == nil {
		t.Fatal("UnlockPIN accepted nil LockConfig")
	}

	// Reject an empty salt without invoking scrypt.
	if _, err := UnlockPIN([]byte("a"), []byte("b"), &LockConfig{ScryptN: 14}, []byte("1234")); err == nil {
		t.Fatal("UnlockPIN accepted empty salt")
	}

	// Reject an oversized ScryptN without integer overflow or OOM.
	if _, err := UnlockPIN([]byte("a"), []byte("b"), &LockConfig{ScryptN: 31, Salt: []byte("0123456789abcdef")}, []byte("1234")); err == nil {
		t.Fatal("UnlockPIN accepted ScryptN=31")
	}
}
