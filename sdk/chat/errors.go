package spacewave_chat

import (
	"errors"

	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

// ErrSendConflict is returned by a send that reuses an accepted message's
// transaction with a different message. The accepted message stands: the
// caller sends its message again under a new transaction.
var ErrSendConflict = errors.New("chat send transaction conflicts with its accepted message")

func init() {
	// Keep the error's identity across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_CHAT_SEND_CONFLICT, ErrSendConflict)
}
