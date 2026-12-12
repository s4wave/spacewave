package resource_world

import (
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// decodesErrorCodes reports whether a client whose request declares known
// decodes starpc error_codes on World RPC responses.
func decodesErrorCodes(known s4wave_world.WorldErrorCode) bool {
	return s4wave_world.Decodes(known, s4wave_world.KnownErrorCode)
}

// undecodedRefusal returns nil when a client whose request declares known as
// its known_error_code decodes code and errorCodes, and otherwise returns the
// error represented by them, which the resource RPC returns as the call's
// error. A client built before that code existed thus fails the call instead
// of reading a refusal as success.
func undecodedRefusal(
	known s4wave_world.WorldErrorCode,
	code s4wave_world.WorldErrorCode,
	errorMessage string,
	errorCodes []srpc.ErrorCode,
) error {
	// Return an error-codes failure as an RPC error when the client does not decode it.
	if len(errorCodes) > 0 {
		if decodesErrorCodes(known) {
			return nil
		}
		remote := srpc.NewRemoteError(errorMessage, errorCodes...)
		if errors.Is(remote, world.ErrDurabilityUnknown) {
			return world.ErrDurabilityUnknown
		}
		return remote
	}

	// Return a WorldErrorCode refusal as an RPC error when the client does not decode it.
	if s4wave_world.Decodes(known, code) {
		return nil
	}
	return s4wave_world.ErrorFromCode(code)
}

// writeErrorCodes returns the server error message and starpc error codes a
// write's error stands for when a client whose request declares known decodes
// them: ErrDurabilityUnknown when the World may hold the write, ErrReplayWaits
// when the World wrote nothing because its replay is not caught up, and
// ErrSuperseded (or ErrStaleGeneration) when the transaction ended without
// writing so the client runs its change again in a fresh transaction.
// Otherwise writeErrorCodes returns err as the RPC error so an older client
// fails the call instead of reading the refusal as success.
//
// An unknown outcome matches first, whatever else the outcome's error wraps,
// and carries only ErrDurabilityUnknown's code (or the bare sentinel to an old
// client), so no wrapped refusal suggests the client may send the write again.
func writeErrorCodes(known s4wave_world.WorldErrorCode, err error) (string, []srpc.ErrorCode, error) {
	if err == nil {
		return "", nil, nil
	}

	// Match an unknown outcome before any refusal it wraps.
	if errors.Is(err, world.ErrDurabilityUnknown) {
		if !decodesErrorCodes(known) {
			return "", nil, world.ErrDurabilityUnknown
		}
		return err.Error(), srpc.ErrorCodesOf(world.ErrDurabilityUnknown), nil
	}

	// Match a replay wait or supersession when the client decodes error_codes.
	if (errors.Is(err, sobject.ErrReplayWaits) || world.IsSuperseded(err)) && decodesErrorCodes(known) {
		return err.Error(), srpc.ErrorCodesOf(err), nil
	}
	return "", nil, err
}

// hasDurabilityUnknown reports whether codes carries world.ErrDurabilityUnknown.
func hasDurabilityUnknown(codes []srpc.ErrorCode) bool {
	return len(codes) > 0 && errors.Is(srpc.NewRemoteError("", codes...), world.ErrDurabilityUnknown)
}
