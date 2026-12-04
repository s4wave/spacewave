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
