package s4wave_quickstart_registry

import (
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// ResponseErrorCode returns the WorldErrorCode to carry in a response for err
// to a client whose request sets known as its known_error_code, or
// WORLD_ERROR_CODE_UNSPECIFIED when the error goes back as an RPC error: it
// has no class, or the client does not decode its class. A client built before
// error_code existed sets UNSPECIFIED and so decodes no code, since it would
// read a response carrying a code as a Quickstart that seeded nothing.
func ResponseErrorCode(known s4wave_world.WorldErrorCode, err error) s4wave_world.WorldErrorCode {
	code := s4wave_world.ErrorCodeOf(err)
	if known == s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED ||
		!s4wave_world.Decodes(known, code) ||
		!s4wave_world.Decodes(s4wave_world.KnownErrorCode, code) {
		return s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED
	}
	return code
}

// SeedErrorResponse returns the response a seed handler gives for a failed
// seed. A seed error with a class the registry decodes returns as the
// response's error_code and error_message, and any other returns as err, which
// reaches the registry as an RPC error with its text only.
func SeedErrorResponse(
	req *SeedQuickstartRequest,
	err error,
) (*SeedQuickstartResponse, error) {
	code := ResponseErrorCode(req.GetKnownErrorCode(), err)
	if code == s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED {
		return nil, err
	}
	return &SeedQuickstartResponse{ErrorCode: code, ErrorMessage: err.Error()}, nil
}

// ExecuteErrorResponse returns the response the registry gives for a failed
// execution, as SeedErrorResponse does for a seed handler.
func ExecuteErrorResponse(
	req *ExecuteQuickstartRequest,
	err error,
) (*ExecuteQuickstartResponse, error) {
	code := ResponseErrorCode(req.GetKnownErrorCode(), err)
	if code == s4wave_world.WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED {
		return nil, err
	}
	return &ExecuteQuickstartResponse{ErrorCode: code, ErrorMessage: err.Error()}, nil
}

// GetError restores the typed error a Seed response carries, or nil when the
// seed ran.
func (r *SeedQuickstartResponse) GetError() error {
	return errorFromCode(r.GetErrorCode(), r.GetErrorMessage())
}

// GetError restores the typed error an Execute response carries, or nil when
// the seed ran.
func (r *ExecuteQuickstartResponse) GetError() error {
	return errorFromCode(r.GetErrorCode(), r.GetErrorMessage())
}

// remoteError is a Quickstart failure restored from a response. It reads as
// the server's message and unwraps to the typed error its code stands for.
type remoteError struct {
	// message is the server's error text.
	message string
	// cause is the typed error the code stands for.
	cause error
}

// Error returns the server's error text.
func (e *remoteError) Error() string {
	return e.message
}

// Unwrap returns the typed error.
func (e *remoteError) Unwrap() error {
	return e.cause
}

// errorFromCode restores the error for a response's code and message. It
// returns nil only for WORLD_ERROR_CODE_UNSPECIFIED, so a response carrying
// a code this build does not know never reads as a seed that ran.
func errorFromCode(code s4wave_world.WorldErrorCode, message string) error {
	cause := s4wave_world.ErrorFromCode(code)
	if cause == nil || message == "" {
		return cause
	}
	return &remoteError{message: message, cause: cause}
}
