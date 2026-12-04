package coord

import (
	"errors"

	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

var (
	// ErrLeaseReleased indicates a write lease has already been released.
	ErrLeaseReleased = errors.New("coord: lease released")
	// ErrStaleGeneration indicates a writer published from an old generation.
	ErrStaleGeneration = errors.New("coord: stale generation")
	// ErrScopeEmpty indicates a scope with no ObjectStoreID and no Key.
	ErrScopeEmpty = errors.New("coord: scope has no object store id and no key")
)

func init() {
	// Keep these errors' identity across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_COORD_STALE_GENERATION, ErrStaleGeneration)
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_COORD_UNSUPPORTED, ErrUnsupported)
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_COORD_LEASE_RELEASED, ErrLeaseReleased)
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_COORD_SCOPE_EMPTY, ErrScopeEmpty)
}
