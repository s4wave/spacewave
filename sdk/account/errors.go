// Package s4wave_account is the client contract for a provider account as its
// owner manages it.
//
// AccountResourceService watches the account's information, auth methods,
// Sessions and entity keypairs. The service adds and removes auth methods,
// changes the password, sets the security level and revokes Sessions. The
// service unlocks, locks and signs with entity keypairs, and runs single
// sign-on and passkey registration.
package s4wave_account

import (
	"errors"

	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

// ErrEntityKeypairLocked is returned by a signature with an entity keypair
// that is not unlocked. The owner unlocks the keypair, then signs again.
var ErrEntityKeypairLocked = errors.New("entity keypair is locked")

func init() {
	// Keep the error's identity across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_ACCOUNT_KEYPAIR_LOCKED, ErrEntityKeypairLocked)
}
