package world_types

import (
	"errors"

	bifrost_rpc_errcode "github.com/s4wave/spacewave/net/rpc/errcode"
)

var (
	// ErrObjectUntyped is returned when an object a caller requires to have a
	// type is missing or has no type.
	ErrObjectUntyped = errors.New("expected object to exist w/ a valid type")
	// ErrTypeIDEmpty is returned if the given type ID was empty.
	ErrTypeIDEmpty = errors.New("type ID empty")
	// ErrUnknownObjectType indicates the object type was not known.
	ErrUnknownObjectType = errors.New("unknown object type")
)

func init() {
	// Keep these errors' identity across RPC calls.
	bifrost_rpc_errcode.Register(bifrost_rpc_errcode.ErrorCode_ERROR_CODE_WORLD_OBJECT_UNTYPED, ErrObjectUntyped)
}
