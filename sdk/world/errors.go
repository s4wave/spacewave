package s4wave_world

import (
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

var (
	// ErrTypedObjectGrantRetired identifies acquisition prevented by retirement of
	// its exact granting World mount, independent of local Resource controls.
	ErrTypedObjectGrantRetired = errors.New("typed object granting World mount retired")
	// ErrRemotePluginUnavailable is the cause a PluginUnavailableError restored
	// from a World RPC code carries, since the wire does not carry the cause.
	ErrRemotePluginUnavailable = errors.New("remote plugin unavailable")
)

// GetError restores the typed rejection or sentinel from a World operation response.
func (r *ApplyWorldOpResponse) GetError() error {
	return operationError(r.GetErrorCode(), r.GetErrorMessage(), r.GetErrorCodes(), r.GetRejectionCode(), r.GetRejectionMessage())
}

// GetError restores the typed rejection or sentinel from an object operation response.
func (r *ApplyObjectOpResponse) GetError() error {
	return operationError(r.GetErrorCode(), r.GetErrorMessage(), r.GetErrorCodes(), r.GetRejectionCode(), r.GetRejectionMessage())
}

// GetError restores the typed rejection or sentinel from a World batch response.
func (r *ExecuteWorldBatchResponse) GetError() error {
	return operationError(r.GetErrorCode(), r.GetErrorMessage(), r.GetErrorCodes(), r.GetRejectionCode(), r.GetRejectionMessage())
}

// operationError preserves application codes and starpc error identities across
// the Resource RPC boundary.
func operationError(
	code WorldErrorCode,
	errorMessage string,
	errorCodes []srpc.ErrorCode,
	rejectionCode string,
	message string,
) error {
	if rejectionCode != "" {
		return &world.OperationRejection{Code: rejectionCode, Message: message}
	}
	if err := ErrorFromCodes(errorMessage, errorCodes); err != nil {
		return err
	}
	return ErrorFromCode(code)
}

// ErrorFromCodes restores a remote error carrying starpc error codes and its
// server message, or returns nil when codes is empty.
func ErrorFromCodes(message string, codes []srpc.ErrorCode) error {
	if len(codes) == 0 {
		return nil
	}
	return srpc.NewRemoteError(message, codes...)
}

// ErrorFromCode restores the typed error a World RPC code stands for. It
// returns nil only for WORLD_ERROR_CODE_UNSPECIFIED, so a refused or failed
// operation never reads as success: every other code, including one this
// build does not know, returns an error.
//
// The wire carries only the code, so the plugin errors come back with their
// identifying fields empty. Callers classify them by type.
func ErrorFromCode(code WorldErrorCode) error {
	switch code {
	case WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED:
		return nil
	case WorldErrorCode_WORLD_ERROR_CODE_UNHANDLED_OP:
		return errors.Wrap(world.ErrUnhandledOp, "remote world operation unhandled")
	case WorldErrorCode_WORLD_ERROR_CODE_TYPED_OBJECT_GRANT_RETIRED:
		return ErrTypedObjectGrantRetired
	case WorldErrorCode_WORLD_ERROR_CODE_OBJECT_NOT_FOUND:
		return world.ErrObjectNotFound
	case WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT:
		return &world.PluginOpTimeoutError{}
	case WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_UNAVAILABLE:
		// The code means nothing was written, not that the plugin was never
		// sent the operation, so the restored error says it was sent: a
		// server passing it on then reports it as writing nothing only when
		// its own transaction is atomic.
		return &world.PluginUnavailableError{Sent: true, Err: ErrRemotePluginUnavailable}
	case WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_EXECUTABLE_MISSING:
		return &world.PluginExecutableMissingError{}
	}
	for _, c := range commitRefusals {
		if c.code == code {
			return &CommitRefusal{Code: code, sentinel: c.sentinel}
		}
	}
	return &UnknownErrorCodeError{Code: code}
}
