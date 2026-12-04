// Package bifrost_rpc_errcode allocates the codes that carry Spacewave errors
// across an RPC call. See ErrorCode.
package bifrost_rpc_errcode

import "github.com/aperturerobotics/starpc/srpc"

// Register makes sentinel cross RPC calls as code. Call it from the init of
// the package that defines sentinel.
func Register(code ErrorCode, sentinel error) {
	srpc.RegisterErrorCode(srpc.ErrorCode(code), sentinel)
}
