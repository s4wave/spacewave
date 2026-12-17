package s4wave_world

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// ErrorCodeOf returns the WorldErrorCode that classifies err, as ErrorFromCode
// restores it, or WORLD_ERROR_CODE_UNSPECIFIED when err has no class. A
// caller that carries the code across an RPC sends the error text beside it.
//
// An unknown durability outcome has no code, whatever else it wraps: a code
// reads as a refusal that wrote nothing, so a client could send the write
// again. The classes are the typed errors a plugin or the World returns
// itself: a plugin that timed out, that could not be reached or that has no
// build for this device, an operation no handler resolved, an absent object
// and a refused commit.
func ErrorCodeOf(err error) WorldErrorCode {
	// Give an unknown outcome no code before any refusal it wraps.
	if err == nil || errors.Is(err, world.ErrDurabilityUnknown) {
		return WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED
	}

	// Return the code of an error restored from the wire, so a relay forwards it.
	var unknown *UnknownErrorCodeError
	if errors.As(err, &unknown) {
		return unknown.Code
	}
	var refusal *CommitRefusal
	if errors.As(err, &refusal) {
		return refusal.Code
	}

	// Classify a plugin that did not answer.
	var unavailable *world.PluginUnavailableError
	if errors.As(err, &unavailable) {
		return WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_UNAVAILABLE
	}
	var missing *world.PluginExecutableMissingError
	if errors.As(err, &missing) {
		return WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_EXECUTABLE_MISSING
	}
	var timeout *world.PluginOpTimeoutError
	if errors.As(err, &timeout) {
		return WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT
	}
	var spent *world.WriteBudgetSpentError
	if errors.As(err, &spent) {
		return WorldErrorCode_WORLD_ERROR_CODE_PLUGIN_OP_TIMEOUT
	}

	// Classify the World's own refusals.
	if errors.Is(err, world.ErrUnhandledOp) {
		return WorldErrorCode_WORLD_ERROR_CODE_UNHANDLED_OP
	}
	if errors.Is(err, ErrTypedObjectGrantRetired) {
		return WorldErrorCode_WORLD_ERROR_CODE_TYPED_OBJECT_GRANT_RETIRED
	}
	if errors.Is(err, world.ErrObjectNotFound) {
		return WorldErrorCode_WORLD_ERROR_CODE_OBJECT_NOT_FOUND
	}
	for _, c := range commitRefusals {
		if errors.Is(err, c.sentinel) {
			return c.code
		}
	}
	return WorldErrorCode_WORLD_ERROR_CODE_UNSPECIFIED
}
