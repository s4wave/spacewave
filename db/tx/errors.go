package tx

import (
	"errors"

	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

var (
	// ErrDiscarded is returned if the transaction was already discarded or committed.
	ErrDiscarded = errors.New("transaction has already been discarded or committed")
	// ErrNotWrite is returned if the transaction is read only.
	ErrNotWrite = errors.New("transaction is read-only")
)

func init() {
	// Keep these errors' identity across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_TX_DISCARDED, ErrDiscarded)
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_TX_NOT_WRITE, ErrNotWrite)
}
